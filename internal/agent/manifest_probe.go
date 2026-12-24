package agent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

var resolveNibrunnerd = defaultResolveNibrunnerd

func defaultResolveNibrunnerd() (string, error) {
	for _, p := range []string{"/usr/local/bin/nibrunnerd", "/usr/bin/nibrunnerd"} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return exec.LookPath("nibrunnerd")
}

func probeStagingDir() (string, error) {
	dir := filepath.Join(os.TempDir(), "drop-manifest-probe")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// ManifestProbe serves one systemd-accepted socket on a node or a co-located
// control plane. The caller supplies a readiness query or a digest, byte count
// and contents. Paths and the command are host-owned.
func ManifestProbe(input io.Reader, output io.Writer) error {
	reader := bufio.NewReaderSize(input, 128)
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return errors.New("invalid probe header")
	}
	if string(line) == "ready\n" {
		if _, err := resolveNibrunnerd(); err != nil {
			return errors.New("NibRunner unavailable")
		}
		kvm, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err != nil {
			return errors.New("KVM unavailable")
		}
		defer kvm.Close()
		if _, err := os.Stat("/etc/nibrunner/config.toml"); err != nil {
			return errors.New("NibRunner configuration unavailable")
		}
		_, err = io.WriteString(output, "ready\n")
		return err
	}
	digest, length, ok := strings.Cut(strings.TrimSuffix(string(line), "\n"), " ")
	size, err := strconv.ParseInt(length, 10, 64)
	if !ok || !awsx.ValidSHA256(digest) || err != nil || size < 1 || size > dropapi.MaxReleaseBytes {
		return errors.New("invalid size or digest")
	}
	stageDir, err := probeStagingDir()
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(stageDir, "drop-probe-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	hasher := sha256.New()
	_, copyErr := io.CopyN(io.MultiWriter(file, hasher), reader, size)
	err = file.Close()
	if copyErr != nil {
		return copyErr
	}
	if err != nil {
		return err
	}
	if hex.EncodeToString(hasher.Sum(nil)) != digest {
		return errors.New("probe payload digest mismatch")
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout+5*time.Second)
	defer cancel()
	outcome, manifest, err := nibrunnerProbe(ctx, file.Name(), digest)
	if err != nil {
		return err
	}
	if outcome == dropapi.ProbeInvalid {
		return json.NewEncoder(output).Encode(map[string]string{"outcome": outcome})
	}
	return json.NewEncoder(output).Encode(struct {
		Outcome  string          `json:"outcome"`
		Manifest json.RawMessage `json:"manifest"`
	}{outcome, manifest})
}

// probeRunner runs one isolated manifest probe of the executable at binary
// (sha256 digest): dropapi.ProbeSuccess with the manifest, or
// dropapi.ProbeInvalid; an error is a retriable infrastructure failure.
type probeRunner func(ctx context.Context, binary, digest string) (string, json.RawMessage, error)

// probeTimeout bounds one NibRunner probe.
const probeTimeout = 60 * time.Second

// nibrunnerProbe runs NibRunner's isolated, time-limited microVM for
// `--drop-manifest`: the guest gets no credentials, network or volume. Paths
// and the command are host-owned; the caller gives a verified file only.
func nibrunnerProbe(ctx context.Context, binary, digest string) (string, json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	bin, err := resolveNibrunnerd()
	if err != nil {
		return "", nil, err
	}
	cmd := exec.CommandContext(ctx, bin, "probe-manifest", "--config", "/etc/nibrunner/config.toml", "--binary", binary, "--sha256", digest)
	// nibrunnerd bounds guest stdout and returns code 3 only after the guest
	// completed an isolated probe with an invalid or absent manifest.
	raw, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 3 {
		return dropapi.ProbeInvalid, nil, nil
	}
	if err != nil {
		return "", nil, errors.New("NibRunner inspection failed")
	}
	if len(raw) > dropapi.MaxProbeManifest || !json.Valid(raw) {
		return "", nil, errors.New("invalid NibRunner response")
	}
	return dropapi.ProbeSuccess, raw, nil
}
