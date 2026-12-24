package remote_test

import (
	"bufio"
	"context"
	"errors"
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
