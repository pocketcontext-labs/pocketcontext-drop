// Package computeguard admits budgeted Firecracker processes before exec. A
// separate systemd unit watches the exact VMM lifetime, even across restarts
// of Drop, its agent, and NibRunner. The guest cannot reach the grant ledger.
package computeguard

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/offlinebudget"
	"golang.org/x/sys/unix"
)

func stateDir() string {
	dir := os.Getenv("DROP_AGENT_STATE_DIR")
	if dir == "" {
		dir = "/var/lib/drop-agent"
	}
	return dir
}

func openStore() (*offlinebudget.Store, error) {
	return offlinebudget.OpenComputeGuard(stateDir(), os.Getenv("DROP_COMPUTE_GUARD_EPOCH"))
}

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
		f := offlinebudget.ProvisionedEpoch
		if args[0] == "init" {
			f = offlinebudget.Provision
		}
		epoch, err := f(stateDir())
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(os.Stdout, epoch)
		return err
	case "check":
		if len(args) != 1 {
			break
		}
		s, err := openStore()
		if err != nil {
			return err
		}
		return s.Close()
	case "exec":
		if len(args) < 4 || !filepath.IsAbs(args[3]) {
			break
		}
		return admit(args[1], args[2], args[3:])
	case "watch", "stop":
		if len(args) < 3 {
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
		if args[0] == "stop" && len(args) == 3 {
			return terminate(fd)
		}
		if args[0] == "watch" && len(args) == 5 {
			return watch(fd, args[3], args[4])
		}
	}
	return errors.New("invalid compute guard arguments")
}

func processStart(pid int) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	// comm is parenthesized and can itself contain spaces or parentheses.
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

func admit(app, deployment string, command []string) error {
	s, err := openStore()
	if err != nil {
		return err
	}
	enrolled, err := s.ComputeEnrolled(app, deployment)
	closeErr := s.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if enrolled {
		binary, err := os.Executable()
		if err != nil {
			return err
		}
		if strings.ContainsAny(binary, " \t\n\r%$\\\"'") {
			return errors.New("unsupported compute guard executable path")
		}
		pid := os.Getpid()
		start, err := processStart(pid)
		if err != nil {
			return err
		}
		id := strconv.Itoa(pid)
		unit := "drop-compute-" + id + "-" + start
		args := []string{"--quiet", "--collect", "--unit=" + unit, "--property=Type=notify",
			"--property=NotifyAccess=main", "--property=TimeoutStartSec=10s", "--property=TimeoutStopSec=1s",
			"--property=WatchdogSec=2s", "--property=WatchdogSignal=SIGKILL", "--property=KillSignal=SIGKILL",
			"--property=ExecStopPost=" + binary + " agent compute-guard stop " + id + " " + start,
			"--setenv=DROP_AGENT_STATE_DIR=" + os.Getenv("DROP_AGENT_STATE_DIR"), "--setenv=DROP_COMPUTE_GUARD_EPOCH=" + os.Getenv("DROP_COMPUTE_GUARD_EPOCH"),
			"--", binary, "agent", "compute-guard", "watch", id, start, app, deployment}
		runner := exec.Command("/usr/bin/systemd-run", args...)
		runner.Stderr = os.Stderr
		if err := runner.Run(); err != nil {
			return fmt.Errorf("compute guard refused launch: %w", err)
		}
	}
	return unix.Exec(command[0], command, os.Environ())
}

func notify(message string) error {
	addr := os.Getenv("NOTIFY_SOCKET")
	if addr == "" {
		return errors.New("missing systemd notification socket")
	}
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: addr, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Write([]byte(message))
	return err
}

// The manager's independent watchdog is bounded by the already paid slice.
// ExecStopPost runs even if the watcher itself is killed or stops responding.
func heartbeat(until time.Time, ready bool) error {
	us := min(int64(2_000_000), time.Until(until).Microseconds())
	if us <= 0 {
		return errors.New("compute slice expired")
	}
	message := fmt.Sprintf("WATCHDOG_USEC=%d\nWATCHDOG=1", us)
	if ready {
		message = "READY=1\n" + message
	}
	return notify(message)
}

// A failed renewal still lets the VMM finish its previous prepaid slice.
// StopPost also signals it when the watchdog itself is killed or stalls.
func watch(fd int, app, deployment string) error {
	defer terminate(fd)
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	until, err := s.PrepayCompute(app, deployment, time.Now())
	if err != nil {
		return err
	}
	if err := heartbeat(until, true); err != nil {
		return err
	}
	exhausted := false
	for {
		left := time.Until(until)
		if left <= 0 {
			return nil
		}
		if !exhausted && left <= time.Second {
			next, err := s.PrepayCompute(app, deployment, until)
			if !time.Now().Before(until) {
				return errors.New("renewal exceeded prepaid runtime")
			}
			if err != nil {
				exhausted = true
			} else {
				until = next
			}
		}
		ms := max(1, min(250, time.Until(until).Milliseconds()))
		wait, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(ms))
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if wait > 0 {
			return nil
		}
		if err := heartbeat(until, false); err != nil {
			return err
		}
	}
}
