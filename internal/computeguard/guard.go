// Package computeguard provides a lightweight pass-through shim for
// NIBRUNNER_COMPUTE_GUARD so existing NibRunner host configurations continue
// starting Firecracker directly without per-VM systemd watchdogs or local
// SQLite ledgers. Compute billing runs centrally from NibRunner awake counters.
package computeguard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const placeholderEpoch = "00000000000000000000000000000000"

func Run(args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("compute guard requires the host service user root")
	}
	if len(args) == 0 {
		return errors.New("missing compute guard command")
	}
	switch args[0] {
	case "init", "epoch":
		if len(args) != 1 {
			break
		}
		epoch := os.Getenv("DROP_COMPUTE_GUARD_EPOCH")
		if epoch == "" {
			epoch = placeholderEpoch
		}
		_, err := fmt.Fprintln(os.Stdout, epoch)
		return err
	case "check":
		if len(args) != 1 {
			break
		}
		return nil
	case "exec":
		if len(args) < 4 || !filepath.IsAbs(args[3]) {
			break
		}
		return unix.Exec(args[3], args[3:], os.Environ())
	case "stop":
		if len(args) != 3 {
			break
		}
		pid, err := strconv.Atoi(args[1])
		if err != nil || pid <= 1 {
			return errors.New("invalid VMM pid")
		}
		fd, err := openProcess(pid, args[2])
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH) {
			return nil
		}
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		return terminate(fd)
	}
	return errors.New("invalid compute guard arguments")
}

func processStart(pid int) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	end := strings.LastIndexByte(string(b), ')')
	if end < 0 {
		return "", errors.New("invalid process stat")
	}
	fields := strings.Fields(string(b[end+1:]))
	if len(fields) <= 19 {
		return "", errors.New("process start time unavailable")
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return "", err
	}
	return fields[19], nil
}

func openProcess(pid int, start string) (int, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return -1, err
	}
	birth, err := processStart(pid)
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	if birth != start {
		unix.Close(fd)
		return -1, os.ErrNotExist
	}
	return fd, nil
}

func terminate(fd int) error {
	err := unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	return err
}
