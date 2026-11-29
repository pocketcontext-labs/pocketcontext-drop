// Package manifestprobe speaks the local Drop manifest inspection socket protocol.
package manifestprobe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func connect(ctx context.Context, socket string, timeout time.Duration) (net.Conn, func(), error) {
	conn, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, nil, err
	}
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		conn.Close()
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	return conn, func() { stop(); conn.Close() }, nil
}

// Ready asks the socket-activated helper to check its inspection prerequisites.
func Ready(ctx context.Context, socket string) bool {
	conn, closeConn, err := connect(ctx, socket, time.Second)
	if err != nil {
		return false
	}
	defer closeConn()
	if _, err := io.WriteString(conn, "ready\n"); err != nil {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(conn, 7))
	return err == nil && string(raw) == "ready\n"
}

// Inspect sends a verified digest, exact length and bytes. The worker chooses
// the paths and command. Only a completed guest probe can yield ProbeInvalid.
func Inspect(ctx context.Context, socket string, file *os.File, size int64, digest string) (string, json.RawMessage, error) {
	if !awsx.ValidSHA256(digest) || size < 1 || size > dropapi.MaxReleaseBytes {
		return "", nil, errors.New("invalid inspection input")
	}
	conn, closeConn, err := connect(ctx, socket, 90*time.Second)
	if err != nil {
		return "", nil, err
	}
	defer closeConn()
	if _, err = fmt.Fprintf(conn, "%s %d\n", digest, size); err != nil {
		return "", nil, err
	}
	if _, err = io.CopyN(conn, io.NewSectionReader(file, 0, size), size); err != nil {
		return "", nil, err
	}
	var reply struct {
		Outcome  string
		Manifest json.RawMessage
	}
	const maxReply = dropapi.MaxProbeManifest + 1024
	raw, err := io.ReadAll(io.LimitReader(conn, maxReply+1))
	if err != nil || len(raw) > maxReply || json.Unmarshal(raw, &reply) != nil {
		return "", nil, errors.New("inspection service unavailable")
	}
	switch reply.Outcome {
	case dropapi.ProbeInvalid:
		if len(reply.Manifest) == 0 {
			return reply.Outcome, nil, nil
		}
	case dropapi.ProbeSuccess:
		if len(reply.Manifest) > 0 && len(reply.Manifest) <= dropapi.MaxProbeManifest && reply.Manifest[0] == '{' {
			return reply.Outcome, reply.Manifest, nil
		}
	}
	return "", nil, errors.New("invalid inspection service response")
}
