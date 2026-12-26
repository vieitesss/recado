package remote_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/remote"
)

// An ssh ControlMaster started by a connection outlives it and keeps its stderr.
func TestClosingAStreamDoesNotWaitForAChildThatKeepsStderr(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	registry := fakeRegistry(t, `sleep 30 </dev/null >/dev/null & echo $! > '`+pidFile+`'; echo 'ssh: the reason' >&2; echo ready`)
	t.Cleanup(func() {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	var stderr strings.Builder
	stream, err := (remote.Client{Machines: registry}).OutboxStream(context.Background(), "rpi", []string{"host"}, 0, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stream.Stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("stdout = %q, %v", line, err)
	}
	closed := make(chan struct{})
	go func() {
		stream.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close waited for the child that keeps stderr open")
	}
	if got := stderr.String(); got != "ssh: the reason\n" {
		t.Fatalf("stderr = %q", got)
	}
}

func TestCancellingTheContextKillsABlockedStream(t *testing.T) {
	registry := fakeRegistry(t, `echo ready; exec sleep 30`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := (remote.Client{Machines: registry}).OutboxStream(ctx, "rpi", []string{"host"}, 0, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	stdout := bufio.NewReader(stream.Stdout)
	if line, err := stdout.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("stdout = %q, %v", line, err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := stdout.ReadString('\n')
		ended <- err
	}()
	cancel()
	select {
	case err := <-ended:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("read after cancel = %v, want EOF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling the context left the remote command running")
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d is still running", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestClosingTheStreamKillsTheCommandInEitherAttempt(t *testing.T) {
	for _, attempt := range []string{"first", "second"} {
		t.Run(attempt, func(t *testing.T) {
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "pid")
			script := fmt.Sprintf(`case " $* " in *" --attachments "*)
	case %q in
	first) echo $$ > %q; echo ready; exec sleep 30 ;;
	esac
	printf 'recado: unknown flag: --attachments\n' >&2
	exit 2
esac
echo $$ > %q
echo ready
exec sleep 30
`, attempt, pidFile, pidFile)
			stream, err := (remote.Client{Machines: fakeRegistry(t, script)}).OutboxStream(context.Background(), "rpi", []string{"host"}, 0, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if line, err := bufio.NewReader(stream.Stdout).ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("stdout = %q, %v", line, err)
			}
			pid := readPID(t, pidFile)
			closed := make(chan struct{})
			go func() {
				stream.Close()
				close(closed)
			}()
			select {
			case <-closed:
			case <-time.After(2 * time.Second):
				t.Fatal("Close waited for the running command")
			}
			waitForGone(t, pid)
		})
	}
}

func TestClosingAStreamKillsAChildThatKeepsStdoutOpen(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	registry := fakeRegistry(t, fmt.Sprintf(`sh -c 'echo $$ > %q; exec sleep 300' &
echo ready
wait
`, pidFile))
	stream, err := (remote.Client{Machines: registry}).OutboxStream(context.Background(), "rpi", []string{"host"}, 0, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stream.Stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("stdout = %q, %v", line, err)
	}
	waitForFile(t, pidFile)
	pid := readPID(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	closed := make(chan struct{})
	go func() {
		stream.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(30 * time.Second):
		t.Fatal("Close waited for the child that keeps stdout open")
	}
	waitForGone(t, pid)
}

func TestStoppingBetweenAttemptsStartsNoSecondCommand(t *testing.T) {
	for _, how := range []string{"close", "cancel"} {
		t.Run(how, func(t *testing.T) {
			dir := t.TempDir()
			started := filepath.Join(dir, "started")
			proceed := filepath.Join(dir, "proceed")
			calls := filepath.Join(dir, "calls")
			pidFile := filepath.Join(dir, "pid")
			script := fmt.Sprintf(`printf '%%s\n' "$*" >> %q
case " $* " in *" --attachments "*)
	echo $$ > %q
	touch %q
	while [ ! -f %q ]; do sleep 0.01; done
	printf 'recado: unknown flag: --attachments\n' >&2
	exit 2
esac
exec sleep 30
`, calls, pidFile, started, proceed)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stream, err := (remote.Client{Machines: fakeRegistry(t, script)}).OutboxStream(ctx, "rpi", []string{"host"}, 0, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			waitForFile(t, started)
			pid := readPID(t, pidFile)
			closed := make(chan struct{})
			if how == "close" {
				go func() {
					stream.Close()
					close(closed)
				}()
			} else {
				go func() {
					cancel()
					_, _ = io.ReadAll(stream.Stdout)
					stream.Close()
					close(closed)
				}()
			}
			if err := os.WriteFile(proceed, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			select {
			case <-closed:
			case <-time.After(2 * time.Second):
				t.Fatal("stopping waited for the first command")
			}
			waitForGone(t, pid)
			data, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if lines := strings.Split(strings.TrimSpace(string(data)), "\n"); len(lines) != 1 {
				t.Fatalf("calls = %q, want no second attempt", lines)
			}
		})
	}
}
