package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

// wrapSSHWithChildren makes each outbox stream start a nested child tree and
// records the transport and two levels of descendants.
func wrapSSHWithChildren(t *testing.T, b *switchbed) (transport, child, grandchild string) {
	t.Helper()
	dir := filepath.Dir(b.state)
	sshPath := filepath.Join(dir, "ssh")
	real := sshPath + ".real"
	original, err := os.ReadFile(sshPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeExecutable(real, original, 0o700); err != nil {
		t.Fatal(err)
	}
	transport = filepath.Join(dir, "transport.pid")
	child = filepath.Join(dir, "child.pid")
	grandchild = filepath.Join(dir, "grandchild.pid")
	script := fmt.Sprintf(`#!/bin/sh
case " $* " in
*" outbox "*)
  echo $$ > %q
  sh -c "echo \$\$ > %q; sh -c 'echo \$\$ > %q; exec sleep 300' & wait" &
  ;;
esac
exec %q "$@"
`, transport, child, grandchild, real)
	if err := writeExecutable(sshPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return transport, child, grandchild
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readFilePID(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Fatalf("pid in %s = %q, %v", path, data, err)
	}
	return pid
}

func waitForPIDGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d is still running", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRelaySignalsEndRelayWithTransportTree(t *testing.T) {
	for _, tc := range []struct {
		name string
		sig  syscall.Signal
	}{
		{"SIGTERM", syscall.SIGTERM},
		{"SIGINT", syscall.SIGINT},
		{"SIGHUP", syscall.SIGHUP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newSwitchbed(t)
			transportFile, childFile, grandchildFile := wrapSSHWithChildren(t, b)
			t.Cleanup(func() {
				for _, path := range []string{transportFile, childFile, grandchildFile} {
					data, err := os.ReadFile(path)
					if err != nil {
						continue
					}
					pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
					if err != nil || pid <= 1 {
						continue
					}
					_ = syscall.Kill(pid, syscall.SIGKILL)
					_ = syscall.Kill(-pid, syscall.SIGKILL)
				}
			})
			pi := newSlowPi(t)
			b.enroll(store.Agent{ID: "manager", Harness: "pi", Endpoint: pi.socket})
			relay := b.startRelay(b.newBin)
			for _, path := range []string{transportFile, childFile, grandchildFile} {
				waitForFile(t, path)
			}
			transport := readFilePID(t, transportFile)
			child := readFilePID(t, childFile)
			grandchild := readFilePID(t, grandchildFile)
			pi.hold(b, "manager", "pushing")
			if err := syscall.Kill(relay.Process.Pid, tc.sig); err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Second)
			if err := syscall.Kill(relay.Process.Pid, 0); err != nil {
				t.Fatalf("relay ended before the delivery under way: %v", err)
			}
			for _, pid := range []int{transport, child, grandchild} {
				if err := syscall.Kill(pid, 0); err != nil {
					t.Fatalf("transport process %d ended before the delivery under way: %v", pid, err)
				}
			}
			if got := pi.pushes("pushing"); got != 0 {
				t.Fatalf("pushes = %d before the push was released", got)
			}
			close(pi.release)
			waitForPIDGone(t, relay.Process.Pid)
			if got := pi.pushes("pushing"); got != 1 {
				t.Fatalf("pushes = %d, want 1", got)
			}
			for _, pid := range []int{transport, child, grandchild} {
				waitForPIDGone(t, pid)
			}
		})
	}
}
