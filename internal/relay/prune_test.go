package relay

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

// registerPID writes an Agent whose process is pid: os.Getpid() for a live one.
func registerPID(t *testing.T, st *store.Store, id string, pid int) {
	t.Helper()
	if err := st.Register(store.Agent{ID: id, PID: pid}); err != nil {
		t.Fatal(err)
	}
}

// deadPID is beyond any process id the kernel gives out.
const deadPID = 1 << 30

func archiveEntry(t *testing.T, st *store.Store, id string) {
	t.Helper()
	agents := filepath.Join(st.Root(), "agents")
	if err := os.MkdirAll(filepath.Join(agents, "gone"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(agents, id+".json"), filepath.Join(agents, "gone", id+".json")); err != nil {
		t.Fatal(err)
	}
}

func (rig *logRig) senders(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(rig.base + ".senders")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (rig *logRig) enroll(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := rig.relay.Enroll("rpi", id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRelayPrunesUnknownAndArchivedSendersWhenItStarts(t *testing.T) {
	rig := newLogRig(t, `rm "$root/agents/live.json"; echo '{"offset":0,"caught_up":true}'`)
	registerPID(t, rig.st, "live", os.Getpid())
	registerPID(t, rig.st, "gone", deadPID)
	registerPID(t, rig.st, "archived", deadPID)
	archiveEntry(t, rig.st, "archived")
	if err := os.WriteFile(filepath.Join(rig.st.Root(), "agents", "damaged.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	rig.enroll(t, "unknown", "gone", "archived", "damaged", "live")
	if err := rig.run(t); err != nil {
		t.Fatal(err)
	}
	if got, want := rig.senders(t), "gone\ndamaged\nlive\n"; got != want {
		t.Fatalf("senders = %q, want %q", got, want)
	}
	info, err := os.Stat(rig.base + ".senders")
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("senders file mode: %v, %v", info.Mode(), err)
	}
}

func TestRelaySkipsInvalidSenderLinesAndKeepsTheLiveSenderAfterThem(t *testing.T) {
	rig := newLogRig(t, `rm "$root/agents/live.json"; echo '{"offset":0,"caught_up":true}'`)
	registerPID(t, rig.st, "live", os.Getpid())
	senders := "\nbad/id\nnul\x00\nlive\n"
	if err := os.WriteFile(rig.base+".senders", []byte(senders), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rig.run(t); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rig.dir, "tries")); err != nil {
		t.Fatalf("the relay did not pull past the invalid lines: %v", err)
	}
	if got, want := rig.senders(t), "live\n"; got != want {
		t.Fatalf("senders = %q, want %q", got, want)
	}
	log := rig.read(t)
	for _, id := range []string{"", "bad/id", "nul\x00"} {
		msg := fmt.Sprintf("skipping invalid sender %q", id)
		if got := strings.Count(log, msg); got != 1 {
			t.Errorf("log has %d %q entries, want 1:\n%s", got, msg, log)
		}
	}
}

// The Senders that are pruned still count as having been recorded.
func TestRelayWithOnlyPrunedSendersExitsBeforeItPulls(t *testing.T) {
	rig := newLogRig(t, `echo '{"offset":0,"caught_up":true}'`)
	registerPID(t, rig.st, "archived", deadPID)
	archiveEntry(t, rig.st, "archived")
	rig.enroll(t, "unknown", "archived")
	if err := rig.run(t); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rig.dir, "tries")); !os.IsNotExist(err) {
		t.Fatalf("the relay pulled: %v", err)
	}
	if got := rig.senders(t); got != "" {
		t.Fatalf("senders = %q", got)
	}
}

// enrollIsLocking reports whether an Enroll is waiting for the senders lock,
// so it has the senders file open.
func enrollIsLocking() bool {
	stacks := make([]byte, 1<<20)
	stacks = stacks[:runtime.Stack(stacks, true)]
	for _, goroutine := range strings.Split(string(stacks), "\n\n") {
		if !strings.Contains(goroutine, ".Relay.Enroll(") {
			continue
		}
		if strings.Contains(goroutine, "syscall.Flock(") || strings.Contains(goroutine, "lockSendersWait(") {
			return true
		}
	}
	return false
}

// Pruning replaces the senders file: an Enroll that was waiting for the old
// one's lock must not write its Sender there.
func TestEnrollWaitingOnAReplacedSendersFileWritesTheNewOne(t *testing.T) {
	rig := newLogRig(t, "")
	path := rig.base + ".senders"
	old, err := store.LockFile(path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	enrolled := make(chan error, 1)
	go func() { enrolled <- rig.relay.Enroll("rpi", "late") }()
	eventually(t, 5*time.Second, "Enroll waiting for the lock", enrollIsLocking)
	if err := replaceFile(path, "kept"); err != nil {
		t.Fatal(err)
	}
	store.Unlock(old)
	if err := <-enrolled; err != nil {
		t.Fatal(err)
	}
	if got, want := rig.senders(t), "kept\nlate\n"; got != want {
		t.Fatalf("senders = %q, want %q", got, want)
	}
}

func TestPruningLosesNoSenderEnrolledMeanwhile(t *testing.T) {
	rig := newLogRig(t, "")
	const n = 100
	for i := range n {
		registerPID(t, rig.st, fmt.Sprintf("live-%d", i), os.Getpid())
	}
	log := openRelayLog(rig.base+".log", time.Now)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range n {
			if err := rig.relay.Enroll("rpi", fmt.Sprintf("live-%d", i)); err != nil {
				t.Error(err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := range n {
			// An unknown Sender, so that every start has something to prune.
			if err := rig.relay.Enroll("rpi", fmt.Sprintf("unknown-%d", i)); err != nil {
				t.Error(err)
			}
			instance := &relayInstance{relay: rig.relay, base: rig.base, log: log}
			if _, err := instance.mayExitAtStart(); err != nil {
				t.Error(err)
			}
		}
	}()
	wg.Wait()
	lines := "\n" + rig.senders(t)
	for i := range n {
		if id := fmt.Sprintf("\nlive-%d\n", i); !strings.Contains(lines, id) {
			t.Errorf("lost %q", strings.TrimSpace(id))
		}
	}
	if strings.Contains(lines, "unknown-") {
		t.Errorf("unknown Senders left: %q", lines)
	}
}

// openFIFO opens the FIFO at path to write, once a reader has it.
func openFIFO(t *testing.T, path string) *os.File {
	t.Helper()
	var f *os.File
	eventually(t, 5*time.Second, "reader of "+path, func() bool {
		var err error
		f, err = os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil && !errors.Is(err, syscall.ENXIO) {
			t.Fatal(err)
		}
		return err == nil
	})
	return f
}

// An Enroll can lock the new senders file at once, and must then find no Relay.
// The entry of the Sender "slow" is a FIFO, which holds the Relay that starts at
// each read of it: first to decide whether to exit, then to prune.
func TestRelayThatStartsToExitFreesItsLockBeforePruning(t *testing.T) {
	rig := newLogRig(t, "")
	agents := filepath.Join(rig.st.Root(), "agents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		t.Fatal(err)
	}
	entry, next := filepath.Join(agents, "slow.json"), filepath.Join(agents, "next")
	for _, path := range []string{entry, next} {
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gone, err := json.Marshal(store.Agent{ID: "slow", PID: deadPID})
	if err != nil {
		t.Fatal(err)
	}
	// The unknown Sender is what makes pruning replace the file.
	rig.enroll(t, "slow", "unknown")
	lock, err := store.LockFile(rig.base+".lock", os.O_RDWR|os.O_CREATE, syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		t.Fatal(err)
	}
	instance := &relayInstance{relay: rig.relay, base: rig.base, lock: lock, log: openRelayLog(rig.base+".log", time.Now)}
	type answer struct {
		exit bool
		err  error
	}
	started := make(chan answer, 1)
	go func() {
		exit, err := instance.mayExitAtStart()
		started <- answer{exit, err}
	}()
	answerWith := func(f *os.File) {
		if _, err := f.Write(gone); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	deciding := openFIFO(t, entry)
	if err := os.Rename(next, entry); err != nil {
		t.Fatal(err)
	}
	answerWith(deciding)
	pruning := openFIFO(t, entry)
	if got := rig.senders(t); got != "slow\nunknown\n" {
		t.Errorf("senders = %q before pruning ends", got)
	}
	if successor, err := store.LockFile(rig.base+".lock", os.O_RDWR, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("instance lock held while pruning: %v", err)
	} else {
		store.Unlock(successor)
	}
	answerWith(pruning)
	if got := <-started; got.err != nil || !got.exit {
		t.Fatalf("mayExitAtStart = %v, %v; want it to exit", got.exit, got.err)
	}
	if got := rig.senders(t); got != "slow\n" {
		t.Errorf("senders = %q, want the file replaced", got)
	}
}

// Exiting must free the instance lock, or a Sender that enrolls before the
// process ends finds a Relay and starts none.
func TestRelayExitsBeforeAPullOnlyWhenEverySenderIsGone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		senders []string
		exit    bool
	}{
		{"none recorded", nil, false},
		{"one live", []string{"gone", "live"}, false},
		{"all gone", []string{"gone"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newLogRig(t, "")
			registerPID(t, rig.st, "live", os.Getpid())
			registerPID(t, rig.st, "gone", deadPID)
			rig.enroll(t, tc.senders...)
			if err := os.MkdirAll(filepath.Dir(rig.base), 0o700); err != nil {
				t.Fatal(err)
			}
			lock, err := store.LockFile(rig.base+".lock", os.O_RDWR|os.O_CREATE, syscall.LOCK_EX|syscall.LOCK_NB)
			if err != nil {
				t.Fatal(err)
			}
			instance := &relayInstance{relay: rig.relay, base: rig.base, lock: lock, log: openRelayLog(rig.base+".log", time.Now)}
			defer instance.releaseInstanceLock()
			exit, err := instance.mayExitBeforePull()
			if err != nil || exit != tc.exit {
				t.Fatalf("mayExitBeforePull = %v, %v; want %v", exit, err, tc.exit)
			}
			successor, err := tryInstanceLock(rig.base + ".lock")
			if err != nil {
				t.Fatal(err)
			}
			if successor != nil {
				store.Unlock(successor)
			}
			if free := successor != nil; free != tc.exit {
				t.Errorf("instance lock free = %v, want %v", free, tc.exit)
			}
		})
	}
}
