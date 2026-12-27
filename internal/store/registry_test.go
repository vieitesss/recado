package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
)

// deadPID is above Linux's and macOS's pid ceilings, so it is never live.
const deadPID = 1 << 22

func register(t *testing.T, s *Store, id string, pid int) Agent {
	t.Helper()
	a := Agent{
		ID:       id,
		Harness:  "fake",
		Endpoint: "/tmp/" + id + ".sock",
		PID:      pid,
		Pane:     "%1",
		CWD:      "/tmp",
		Started:  time.Now().UTC().Truncate(time.Millisecond),
	}
	if err := s.Register(a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestRegisterLookupList(t *testing.T) {
	s, root := open(t)
	want := register(t, s, "sub-1", os.Getpid())

	got, err := s.Lookup("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != want.ID || got.Harness != "fake" || got.Endpoint != want.Endpoint ||
		got.PID != want.PID || got.Pane != want.Pane || got.CWD != want.CWD || !got.Started.Equal(want.Started) {
		t.Errorf("Lookup = %+v, want %+v", got, want)
	}
	if got.State != "" || got.StateTS != "" {
		t.Errorf("state = %q/%q, want never reported", got.State, got.StateTS)
	}
	if !got.Live() {
		t.Error("agent with this process's pid reported gone")
	}

	agents, _, err := s.List(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0].ID != "sub-1" {
		t.Fatalf("List = %+v, want sub-1", agents)
	}

	requireMode(t, filepath.Join(root, "agents"), DirMode)
	requireMode(t, filepath.Join(root, "agents", "sub-1.json"), FileMode)

	if _, err := s.Lookup("nobody"); !errors.Is(err, ErrUnknownAgent) {
		t.Errorf("Lookup(unknown) error = %v, want ErrUnknownAgent", err)
	}
}

func TestRegistryFileKeepsDocumentedFields(t *testing.T) {
	s, root := open(t)
	register(t, s, "sub-1", os.Getpid())

	data, err := os.ReadFile(filepath.Join(root, "agents", "sub-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"harness", "endpoint", "pid", "pane", "cwd", "started"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("registry %s has no %q field", data, key)
		}
	}
	for _, key := range []string{"state", "rex_session", "rex_block", "launched_by", "model"} {
		if _, ok := fields[key]; ok {
			t.Errorf("registry %s has a %s field on a plain entry", data, key)
		}
	}
}

func TestRegistryKeepsLaunchedByAndModel(t *testing.T) {
	s, root := open(t)
	a := Agent{ID: "sub-1", Harness: "claude", PID: os.Getpid(), LaunchedBy: "recado://local/manager", Model: "claude-sonnet-4-5"}
	if err := s.Register(a); err != nil {
		t.Fatal(err)
	}

	got, err := s.Lookup("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.LaunchedBy != a.LaunchedBy || got.Model != a.Model {
		t.Errorf("Lookup = %+v, want launched_by %q model %q", got, a.LaunchedBy, a.Model)
	}

	data, err := os.ReadFile(filepath.Join(root, "agents", "sub-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"launched_by": `"` + a.LaunchedBy + `"`, "model": `"` + a.Model + `"`} {
		if string(fields[key]) != want {
			t.Errorf("registry %s field = %s, want %s", key, fields[key], want)
		}
	}
}

func TestRegistryKeepsRexMetadata(t *testing.T) {
	s, root := open(t)
	a := Agent{ID: "sub-1", Harness: "fake", PID: os.Getpid(), RexSession: "session:abc", RexBlock: "block-1"}
	if err := s.Register(a); err != nil {
		t.Fatal(err)
	}

	got, err := s.Lookup("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.RexSession != a.RexSession || got.RexBlock != a.RexBlock {
		t.Errorf("Lookup = %+v, want Rex session %q block %q", got, a.RexSession, a.RexBlock)
	}

	data, err := os.ReadFile(filepath.Join(root, "agents", "sub-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if got := string(fields["rex_session"]); got != `"session:abc"` {
		t.Errorf("rex_session = %s, want \"session:abc\"", got)
	}
	if got := string(fields["rex_block"]); got != `"block-1"` {
		t.Errorf("rex_block = %s, want \"block-1\"", got)
	}
}

func TestLivenessByPID(t *testing.T) {
	s, _ := open(t)
	register(t, s, "gone", deadPID)
	got, err := s.Lookup("gone")
	if err != nil {
		t.Fatal(err)
	}
	if got.Live() {
		t.Errorf("agent with pid %d reported live", deadPID)
	}
}

func TestRetireOthers(t *testing.T) {
	s, root := open(t)
	register(t, s, "old", os.Getpid())
	register(t, s, "new", os.Getpid())
	register(t, s, "elsewhere", deadPID)

	if err := s.RetireOthers(os.Getpid(), "fake", "new"); err != nil {
		t.Fatal(err)
	}

	old, err := s.Lookup("old")
	if err != nil {
		t.Fatal(err)
	}
	if !old.Retired {
		t.Error("the superseded id is not retired")
	}
	if old.Live() {
		t.Error("a retired id kept its process's liveness")
	}
	kept, err := s.Lookup("new")
	if err != nil {
		t.Fatal(err)
	}
	if kept.Retired || !kept.Live() {
		t.Errorf("the session that just started = retired %v, live %v; want live", kept.Retired, kept.Live())
	}
	other, err := s.Lookup("elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	if other.Retired {
		t.Error("retiring one process retired an entry of another")
	}

	data, err := os.ReadFile(filepath.Join(root, "agents", "old.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if got := string(fields["retired"]); got != "true" {
		t.Errorf("agents/old.json retired = %s, want true", got)
	}
}

// entryRead runs after an entry is read and before that copy is used, so the
// test places the other process's change between the listing and the rewrite.
func TestRetireOthersSkipsAnEntryTakenOverByAnotherProcess(t *testing.T) {
	s, _ := open(t)
	me := os.Getpid()
	register(t, s, "old", me)
	register(t, s, "new", me)

	moved := false
	s.entryRead = func(path string) {
		if moved || filepath.Base(path) != "old.json" {
			return
		}
		moved = true
		register(t, s, "old", deadPID)
	}

	if err := s.RetireOthers(me, "fake", "new"); err != nil {
		t.Fatal(err)
	}
	if !moved {
		t.Fatal("the entry did not move while RetireOthers was listing")
	}
	got, err := s.Lookup("old")
	if err != nil {
		t.Fatal(err)
	}
	if got.PID != deadPID || got.Retired {
		t.Errorf("entry = pid %d, retired %v; want pid %d, not retired", got.PID, got.Retired, deadPID)
	}
}

func TestRetireOthersKeepsAChangeMadeUnderTheDeliveryLock(t *testing.T) {
	s, _ := open(t)
	me := os.Getpid()
	register(t, s, "old", me)
	register(t, s, "new", me)
	old, err := s.Lookup("old")
	if err != nil {
		t.Fatal(err)
	}

	release, err := s.LockDelivery("old")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if release != nil {
			release()
		}
	}()

	// Hold the copy the listing read until the writer holding the delivery
	// lock has changed the entry.
	staleRead := make(chan struct{})
	changed := make(chan struct{})
	blocked := false
	s.entryRead = func(path string) {
		if blocked || filepath.Base(path) != "old.json" {
			return
		}
		blocked = true
		close(staleRead)
		<-changed
	}

	done := make(chan error, 1)
	go func() { done <- s.RetireOthers(me, "fake", "new") }()
	<-staleRead

	// The writer holding the delivery lock changes the entry after it was read.
	old.Pane = "%9"
	if err := s.Rewrite(old); err != nil {
		close(changed)
		t.Fatal(err)
	}
	close(changed)
	release()
	release = nil

	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got, err := s.Lookup("old")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Retired || got.Pane != "%9" {
		t.Errorf("entry = retired %v, pane %q; want retired with pane %%9", got.Retired, got.Pane)
	}
}

func TestUpdateAgentSeesAChangeMadeAfterItsUnlockedRead(t *testing.T) {
	s, _ := open(t)
	register(t, s, "worker", os.Getpid())
	worker, err := s.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	changed := false
	s.entryRead = func(path string) {
		if changed || filepath.Base(path) != "worker.json" {
			return
		}
		changed = true
		// Another writer changes the entry after UpdateAgent's unlocked read
		// and before UpdateAgent takes the delivery lock.
		worker.Pane = "%9"
		if err := s.Rewrite(worker); err != nil {
			t.Error(err)
		}
	}
	err = s.UpdateAgent("worker", func(fresh *Agent) bool {
		if fresh.Pane == "%9" {
			fresh.Endpoint = "/tmp/updated.sock"
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("the entry did not change after UpdateAgent's unlocked read")
	}
	got, err := s.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if got.Pane != "%9" || got.Endpoint != "/tmp/updated.sock" {
		t.Errorf("entry = pane %q, endpoint %q; want the concurrent pane %%9 and the update", got.Pane, got.Endpoint)
	}
}

func TestRetireOthersSkipsAnEntryRemovedOrDamagedAfterListing(t *testing.T) {
	s, root := open(t)
	me := os.Getpid()
	register(t, s, "bad", me)
	register(t, s, "gone", me)
	register(t, s, "new", me)
	register(t, s, "old", me)

	done := map[string]bool{}
	s.entryRead = func(path string) {
		base := filepath.Base(path)
		if done[base] {
			return
		}
		if base == "bad.json" {
			done[base] = true
			if err := os.WriteFile(path, []byte("{"), FileMode); err != nil {
				t.Error(err)
			}
		}
		if base == "gone.json" {
			done[base] = true
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
		}
	}

	if err := s.RetireOthers(me, "fake", "new"); err != nil {
		t.Fatalf("RetireOthers = %v, want one bad entry skipped", err)
	}
	if _, err := os.Stat(filepath.Join(root, "agents", "gone.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("removed entry was written back: %v", err)
	}
	var damaged *DamagedError
	if _, err := s.Lookup("bad"); !errors.As(err, &damaged) {
		t.Errorf("damaged entry was rewritten: %v", err)
	}
	got, err := s.Lookup("old")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Retired {
		t.Error("the intact entry was not retired after a bad one was skipped")
	}
}

func TestRegisterUnretiresAResumedID(t *testing.T) {
	s, _ := open(t)
	register(t, s, "old", os.Getpid())
	if err := s.RetireOthers(os.Getpid(), "fake", "new"); err != nil {
		t.Fatal(err)
	}

	register(t, s, "old", os.Getpid())

	got, err := s.Lookup("old")
	if err != nil {
		t.Fatal(err)
	}
	if got.Retired || !got.Live() {
		t.Errorf("a resumed id = retired %v, live %v; want live", got.Retired, got.Live())
	}
}

func TestSetState(t *testing.T) {
	s, root := open(t)
	register(t, s, "sub-1", os.Getpid())

	for _, want := range []AgentState{AgentBusy, AgentAsking, AgentIdle} {
		if err := s.SetState("sub-1", want); err != nil {
			t.Fatal(err)
		}
		got, err := s.Lookup("sub-1")
		if err != nil {
			t.Fatal(err)
		}
		if got.State != want {
			t.Errorf("state = %q, want %q", got.State, want)
		}
		if _, err := envelope.ParseTime(got.StateTS); err != nil {
			t.Errorf("state_ts = %q: %v", got.StateTS, err)
		}

		data, err := os.ReadFile(filepath.Join(root, "agents", "sub-1.json"))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if _, ok := fields["state"]; !ok {
			t.Errorf("registry %s has no state field after a turn", data)
		}
		if _, ok := fields["state_ts"]; !ok {
			t.Errorf("registry %s has no state_ts field after a turn", data)
		}
	}

	if err := s.SetState("nobody", AgentIdle); !errors.Is(err, ErrUnknownAgent) {
		t.Errorf("SetState(unknown) error = %v, want ErrUnknownAgent", err)
	}
	if err := s.SetState("sub-1", "sleepy"); err == nil {
		t.Error("SetState accepted a state no harness reports")
	}
}

func TestRegisterRejectsBadID(t *testing.T) {
	s, _ := open(t)
	if err := s.Register(Agent{ID: "../escape", Harness: "fake"}); err == nil {
		t.Fatal("Register accepted an id with path separators")
	}
}

// A read that may work later must not look like a damaged entry: a Relay would
// take a live Sender for gone.
func TestLookupTooManyOpenFilesIsNotDamage(t *testing.T) {
	s, _ := open(t)
	register(t, s, "sub-1", os.Getpid())

	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Max: limit.Max}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Lookup("sub-1")
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}

	var damaged *DamagedError
	if !errors.Is(err, syscall.EMFILE) || errors.As(err, &damaged) {
		t.Errorf("Lookup error = %#v, want too many open files and no DamagedError", err)
	}
}

func TestValidJSONWithoutHarnessIsDamaged(t *testing.T) {
	for _, record := range []string{"null", "{}", `{"harness":"   "}`, `{"harness":null}`} {
		t.Run(record, func(t *testing.T) {
			s, root := open(t)
			dir := filepath.Join(root, "agents")
			if err := os.MkdirAll(dir, DirMode); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "bad-1.json"), []byte(record), FileMode); err != nil {
				t.Fatal(err)
			}

			_, err := s.Lookup("bad-1")
			var damaged *DamagedError
			if !errors.As(err, &damaged) {
				t.Fatalf("Lookup error = %v, want a DamagedError", err)
			}
			agents, damagedList, err := s.List(nil)
			if err != nil || len(agents) != 0 || len(damagedList) != 1 {
				t.Errorf("List = %v, %v, %v; want no agents and the damaged entry", agents, damagedList, err)
			}
		})
	}
}

func TestLegacyEntryWithAnEmptyHarnessIsStillReadable(t *testing.T) {
	s, root := open(t)
	dir := filepath.Join(root, "agents")
	if err := os.MkdirAll(dir, DirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "legacy.json"), []byte(`{"harness":"","pid":1}`), FileMode); err != nil {
		t.Fatal(err)
	}

	a, err := s.Lookup("legacy")
	if err != nil {
		t.Fatalf("Lookup error = %v, want the unowned legacy entry", err)
	}
	if a.Harness != "" || a.PID != 1 {
		t.Errorf("entry = %+v, want empty harness and pid 1", a)
	}
}

// A looping registry directory concerns every agent, not the one looked up.
func TestLookupInALoopingDirectoryIsNotDamage(t *testing.T) {
	s, root := open(t)
	agents := filepath.Join(root, "agents")
	if err := os.RemoveAll(agents); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(agents, agents); err != nil {
		t.Fatal(err)
	}
	_, err := s.Lookup("sub-1")
	var damaged *DamagedError
	if !errors.Is(err, syscall.ELOOP) || errors.As(err, &damaged) {
		t.Errorf("Lookup error = %#v, want a symlink loop and no DamagedError", err)
	}
}

func TestLookupOverlongAgentIDIsUnknown(t *testing.T) {
	s, _ := open(t)
	// The registry directory exists once any agent registered.
	register(t, s, "short", os.Getpid())
	long := strings.Repeat("a", 300)
	if _, err := s.Lookup(long); !errors.Is(err, ErrUnknownAgent) {
		t.Errorf("Lookup(long id) = %v, want ErrUnknownAgent", err)
	}
	if _, err := s.ResolveRecipient(long); !errors.Is(err, ErrUnknownAgent) {
		t.Errorf("ResolveRecipient(long id) = %v, want ErrUnknownAgent", err)
	}
	// An id whose entry file name fits is still usable.
	max := strings.Repeat("b", 250)
	register(t, s, max, os.Getpid())
	if _, err := s.Lookup(max); err != nil {
		t.Errorf("Lookup(max id) = %v", err)
	}
}
