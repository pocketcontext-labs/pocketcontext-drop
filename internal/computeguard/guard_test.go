package computeguard

import (
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

func TestOpenProcessRejectsReusedPID(t *testing.T) {
	vm := exec.Command("sleep", "30")
	if err := vm.Start(); err != nil {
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
	if err := terminate(fd); err != nil {
		t.Fatal(err)
	}
	if err := vm.Wait(); err == nil {
		t.Fatal("process exited without SIGKILL")
	}
}
