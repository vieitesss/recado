package launch_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFIFOGateReleaseUnblocksReaders(t *testing.T) {
	const (
		readers = 64
		timeout = 3 * time.Second
	)
	dir := t.TempDir()
	path := filepath.Join(dir, "gate")
	// A hard link keeps the FIFO inode reachable after release removes the
	// gate path, standing in for a reader that looked the path up before the
	// release but reaches open after it.
	alias := filepath.Join(dir, "gate-inode")
	release := newFIFOGate(t, path)
	if err := os.Link(path, alias); err != nil {
		t.Fatalf("link fifo inode: %v", err)
	}

	reader := func(path string, ready chan<- struct{}, done chan<- struct{}) {
		f, err := os.Open(path)
		if err != nil {
			if ready != nil {
				ready <- struct{}{}
			}
			done <- struct{}{}
			return
		}
		if ready != nil {
			ready <- struct{}{}
		}
		var b [1]byte
		_, _ = f.Read(b[:])
		_ = f.Close()
		done <- struct{}{}
	}
	waitFor := func(done <-chan struct{}, n int, what string) {
		t.Helper()
		for range n {
			select {
			case <-done:
			case <-time.After(timeout):
				t.Fatalf("timed out after %s waiting for %s", timeout, what)
			}
		}
	}

	// Readers that already opened the gate block in read.
	beforeReady := make(chan struct{}, readers/4)
	beforeDone := make(chan struct{}, readers/4)
	for range readers / 4 {
		go reader(path, beforeReady, beforeDone)
	}
	waitFor(beforeReady, readers/4, "pre-release readers to open")

	// Readers racing release keep opening the same inode.
	start := make(chan struct{})
	raceDone := make(chan struct{}, readers)
	for range readers {
		go func() {
			<-start
			reader(alias, nil, raceDone)
		}()
	}
	close(start)
	release()

	waitFor(beforeDone, readers/4, "pre-release readers after release")
	waitFor(raceDone, readers, "racing readers after release")

	// Opening the removed path after release fails as it did before.
	if f, err := os.Open(path); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			_ = f.Close()
		}
		t.Fatalf("open path after release = %v, want not exist", err)
	}

	// Readers reaching open on the inode after release must not block either.
	afterDone := make(chan struct{}, readers)
	for range readers {
		go reader(alias, nil, afterDone)
	}
	waitFor(afterDone, readers, "post-release inode readers")
}
