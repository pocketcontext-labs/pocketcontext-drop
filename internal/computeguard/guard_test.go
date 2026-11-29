package computeguard

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/offlinebudget"
	"golang.org/x/sys/unix"
)

// This exercises the actual Linux pidfd, two peer processes and a durable
// database without starting systemd, a guest or a control plane.
func TestUnfundedProcessStopsAfterItsPrepaidWindow(t *testing.T) {
	dir := t.TempDir()
	ledger, err := offlinebudget.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	g := dropapi.OfflineGrant{ID: "abcdef0123456789abcdef0123456789", Node: "abc123abc123abc", Epoch: ledger.Epoch(), App: "d-abc123abc123abc", Deployment: "d-abc123abc123abc-dep-1", Compute: 278, ComputeUnits: 1, Pricing: dropapi.CreditSettings{EuroMicrosPerCredit: 1, EURPerUSDPPM: 1, MarkupPPM: 1}}
	g.Starts = time.Now().Unix() / 86400 * 86400
	g.Ends = g.Starts + 86400
	if err = ledger.Apply(g.Node, g.App, g.Deployment, g); err != nil {
		t.Fatal(err)
	}
	if err = ledger.EnrollCompute(g.App, g.Deployment); err != nil {
		t.Fatal(err)
	}
	if err = ledger.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DROP_AGENT_STATE_DIR", dir)
	t.Setenv("DROP_COMPUTE_GUARD_EPOCH", g.Epoch)
	sock := filepath.Join(dir, "notify")
	listener, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("NOTIFY_SOCKET", sock)
	vm := exec.Command("sleep", "30")
	if err = vm.Start(); err != nil {
		t.Fatal(err)
	}
	defer vm.Process.Kill()
	pid := vm.Process.Pid
	birth, err := processStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = openProcess(pid, birth+"1"); !os.IsNotExist(err) {
		t.Fatalf("accepted a reused PID: %v", err)
	}
	fd, err := openProcess(pid, birth)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	done := make(chan error, 1)
	go func() { done <- watch(fd, g.App, g.Deployment) }()
	buf := make([]byte, 128)
	listener.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := listener.ReadFromUnix(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "READY=1") {
		t.Fatalf("first prepaid launch not admitted %v", err)
	}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("unfunded VM continued")
	}
	if err = vm.Wait(); err == nil {
		t.Fatal("VMM exited without a kill")
	}
	ledger, err = offlinebudget.OpenComputeGuard(dir, g.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	receipts, err := ledger.Receipts()
	if err != nil || len(receipts) != 1 || receipts[0].Compute != 278 {
		t.Fatal(receipts, err)
	}
}
