package manifestprobe

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func TestInspectDistinguishesInvalidGuestFromBrokenHelper(t *testing.T) {
	dir, err := os.MkdirTemp("", "drop-probe-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "helper.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	file, err := os.CreateTemp(dir, "input-")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString("binary"); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("binary")))
	for _, tc := range []struct{ reply, want string }{
		{`{"outcome":"invalid"}`, dropapi.ProbeInvalid},
		{`{"outcome":"success","manifest":{"name":"test"}}`, dropapi.ProbeSuccess},
		{`{"outcome":"invalid","manifest":{"name":"test"}}`, ""},
		{`{"outcome":"success","manifest":null}`, ""},
		{`{"outcome":"success","manifest":{"value":"` + strings.Repeat("x", dropapi.MaxProbeManifest) + `"}}`, ""},
		{strings.Repeat("x", dropapi.MaxProbeManifest+1025), ""},
		{"", ""},
	} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			conn, err := listener.Accept()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			r := bufio.NewReader(conn)
			header, err := r.ReadString('\n')
			if err != nil || header != digest+" 6\n" {
				t.Error("unexpected header")
				return
			}
			b := make([]byte, 6)
			if _, err := io.ReadFull(r, b); err != nil || string(b) != "binary" {
				t.Error("unexpected payload")
				return
			}
			io.WriteString(conn, tc.reply)
		}()
		got, _, err := Inspect(context.Background(), path, file, 6, digest)
		<-done
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Fatalf("got %q error %v; want %q", got, err, tc.want)
		}
	}
}
