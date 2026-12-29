package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// entryFiles are the entries under dir, relative to the registry.
func entryFiles(t *testing.T, root string, dir ...string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(append(append([]string{root, "agents"}, dir...), "*.json")...))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, path := range paths {
		ids = append(ids, strings.TrimSuffix(filepath.Base(path), ".json"))
	}
	return ids
}

func requireEntries(t *testing.T, root string, active, archived []string) {
	t.Helper()
	if got := entryFiles(t, root); !slices.Equal(got, active) {
		t.Errorf("active entries = %v, want %v", got, active)
	}
	if got := entryFiles(t, root, "gone"); !slices.Equal(got, archived) {
		t.Errorf("archived entries = %v, want %v", got, archived)
	}
}

func archiveGone(t *testing.T, s *Store, keepID string) {
	t.Helper()
	if err := s.ArchiveGone(keepID); err != nil {
		t.Fatal(err)
	}
}

func ids(agents []Agent) []string {
	var ids []string
	for _, a := range agents {
		ids = append(ids, a.ID)
	}
	return ids
}

func TestArchiveGoneMovesGoneEntries(t *testing.T) {
	s, root := open(t)
	register(t, s, "gone-1", deadPID)
	register(t, s, "live-1", os.Getpid())
	register(t, s, "own-1", deadPID)
	before, err := os.ReadFile(filepath.Join(root, "agents", "gone-1.json"))
	if err != nil {
		t.Fatal(err)
	}

	archiveGone(t, s, "own-1")

	requireEntries(t, root, []string{"live-1", "own-1"}, []string{"gone-1"})
	after, err := os.ReadFile(filepath.Join(root, "agents", "gone", "gone-1.json"))
	if err != nil || string(after) != string(before) {
		t.Errorf("archived entry = %q, %v; want the same file %q", after, err, before)
	}
	requireMode(t, filepath.Join(root, "agents", "gone"), DirMode)
	a, err := s.Lookup("gone-1")
	if err != nil || a.ID != "gone-1" || a.Endpoint != "/tmp/gone-1.sock" {
		t.Errorf("Lookup(archived) = %+v, %v", a, err)
	}
	active, _, err := s.List(nil)
	if err != nil || !slices.Equal(ids(active), []string{"live-1", "own-1"}) {
		t.Errorf("List = %v, %v; want the active agents", ids(active), err)
	}
	all, _, err := s.List(Every)
	if err != nil || !slices.Equal(ids(all), []string{"gone-1", "live-1", "own-1"}) {
		t.Errorf("List(Every) = %v, %v; want the archived one too", ids(all), err)
	}
}

func TestArchiveRetiredEntryAndResume(t *testing.T) {
	s, root := open(t)
	register(t, s, "sub-1", os.Getpid())
	if err := s.RetireOthers(os.Getpid(), "fake", "sub-2"); err != nil {
		t.Fatal(err)
	}

	archiveGone(t, s, "")
	requireEntries(t, root, nil, []string{"sub-1"})
	if a, err := s.Lookup("sub-1"); err != nil || !a.Retired {
		t.Errorf("Lookup(archived retired) = %+v, %v", a, err)
	}

	register(t, s, "sub-1", os.Getpid())
	requireEntries(t, root, []string{"sub-1"}, nil)
	if a, err := s.Lookup("sub-1"); err != nil || !a.Live() {
		t.Errorf("Lookup(resumed) = %+v, %v; want live", a, err)
	}
}

func TestSetStateMakesAnArchivedEntryActive(t *testing.T) {
	s, root := open(t)
	register(t, s, "sub-1", deadPID)
	archiveGone(t, s, "")

	if err := s.SetState("sub-1", AgentIdle); err != nil {
		t.Fatal(err)
	}

	requireEntries(t, root, []string{"sub-1"}, nil)
}

func TestArchiveLeavesADamagedEntry(t *testing.T) {
	s, root := open(t)
	register(t, s, "gone-1", deadPID)
	if err := os.WriteFile(filepath.Join(root, "agents", "bad-1.json"), []byte("{"), FileMode); err != nil {
		t.Fatal(err)
	}

	archiveGone(t, s, "")

	requireEntries(t, root, []string{"bad-1"}, []string{"gone-1"})
	for _, archived := range []func(string) bool{nil, Every} {
		_, damaged, err := s.List(archived)
		if err != nil || len(damaged) != 1 || !strings.HasPrefix(damaged[0].Error(), "agents/bad-1.json:") {
			t.Errorf("damaged = %v, %v; want bad-1 reported", damaged, err)
		}
	}
}

func TestArchivedEntryDamagedLaterIsReportedWhereItIs(t *testing.T) {
	s, root := open(t)
	register(t, s, "gone-1", deadPID)
	archiveGone(t, s, "")
	if err := os.WriteFile(filepath.Join(root, "agents", "gone", "gone-1.json"), []byte("{"), FileMode); err != nil {
		t.Fatal(err)
	}

	_, damaged, err := s.List(Every)
	if err != nil || len(damaged) != 1 || !strings.HasPrefix(damaged[0].Error(), "agents/gone/gone-1.json:") {
		t.Errorf("damaged = %v, %v; want the archived file named", damaged, err)
	}
	var bad *DamagedError
	if _, err := s.Lookup("gone-1"); !errors.As(err, &bad) {
		t.Errorf("Lookup error = %v, want a DamagedError", err)
	}
}

func TestArchiveSkipsAnEntryWhoseDeliveryLockIsTaken(t *testing.T) {
	s, root := open(t)
	register(t, s, "gone-1", deadPID)
	register(t, s, "gone-2", deadPID)
	release, err := s.LockDelivery("gone-1")
	if err != nil {
		t.Fatal(err)
	}

	archiveGone(t, s, "")
	requireEntries(t, root, []string{"gone-1"}, []string{"gone-2"})

	release()
	archiveGone(t, s, "")
	requireEntries(t, root, nil, []string{"gone-1", "gone-2"})
}

func TestActiveEntryWinsOverAnArchivedCopy(t *testing.T) {
	s, root := open(t)
	register(t, s, "sub-1", deadPID)
	archiveGone(t, s, "")
	// What a crash between writing an entry and removing its archived copy leaves.
	if err := os.WriteFile(filepath.Join(root, "agents", "sub-1.json"), []byte(`{"harness":"fake","pid":4194304,"cwd":"/newer"}`), FileMode); err != nil {
		t.Fatal(err)
	}

	if a, err := s.Lookup("sub-1"); err != nil || a.CWD != "/newer" {
		t.Errorf("Lookup = %+v, %v; want the active copy", a, err)
	}
	all, _, err := s.List(Every)
	if err != nil || len(all) != 1 || all[0].CWD != "/newer" {
		t.Errorf("List(Every) = %+v, %v; want the active copy once", all, err)
	}

	archiveGone(t, s, "")
	requireEntries(t, root, nil, []string{"sub-1"})
	if a, err := s.Lookup("sub-1"); err != nil || a.CWD != "/newer" {
		t.Errorf("Lookup after archiving = %+v, %v; want the active copy kept", a, err)
	}
}

func TestResolveArchivedByPrefixAndSuffix(t *testing.T) {
	s, root := open(t)
	for _, a := range []Agent{
		agent("aaaa-1111", "sb", deadPID),
		agent("aaaa-2222", "sb", deadPID),
		agent("bbbb-3333", "other", deadPID),
		agent("cccc-4444", "sb", deadPID),
		agent("cccc-5555", "sb", os.Getpid()),
	} {
		if err := s.Register(a); err != nil {
			t.Fatal(err)
		}
	}
	queries := []string{"bbbb", "3333", "aaaa", "cccc", "4444", "aaa", "other", "sb", "zzzz", "aaaa-1111"}
	resolve := func() []string {
		t.Helper()
		out := make([]string, len(queries))
		for i, q := range queries {
			a, err := s.ResolveRecipient(q)
			if err != nil {
				out[i] = q + " -> " + err.Error()
				continue
			}
			out[i] = q + " -> " + a.ID
		}
		return out
	}
	want := []string{
		"bbbb -> bbbb-3333",
		"3333 -> bbbb-3333",
		"aaaa -> ambiguous agent name \"aaaa\": 2 gone agents match:\n  sb aaaa-1111 /work/aaaa-1111\n  sb aaaa-2222 /work/aaaa-2222",
		"cccc -> cccc-5555", // live before gone
		"4444 -> cccc-4444",
		"aaa -> unknown agent: aaa",
		"other -> unknown agent: other", // a gone agent is not named
		"sb -> cccc-5555",
		"zzzz -> unknown agent: zzzz",
		"aaaa-1111 -> aaaa-1111",
	}
	if got := resolve(); !slices.Equal(got, want) {
		t.Fatalf("before archiving:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	archiveGone(t, s, "")
	requireEntries(t, root, []string{"cccc-5555"}, []string{"aaaa-1111", "aaaa-2222", "bbbb-3333", "cccc-4444"})

	if got := resolve(); !slices.Equal(got, want) {
		t.Errorf("after archiving:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestArchiveGoneTakesALimitedNumberPerCall(t *testing.T) {
	s, root := open(t)
	register(t, s, "gone-0000", deadPID)
	for i := 1; i <= archiveLimit; i++ {
		path := filepath.Join(root, "agents", fmt.Sprintf("gone-%04d.json", i))
		if err := os.WriteFile(path, []byte(`{"harness":"fake","pid":4194304}`), FileMode); err != nil {
			t.Fatal(err)
		}
	}

	archiveGone(t, s, "")
	if active, archived := len(entryFiles(t, root)), len(entryFiles(t, root, "gone")); active != 1 || archived != archiveLimit {
		t.Fatalf("after one call: %d active, %d archived; want 1 and %d", active, archived, archiveLimit)
	}
	archiveGone(t, s, "")
	if active := entryFiles(t, root); len(active) != 0 {
		t.Errorf("after two calls: still active %v", active)
	}
}

// An agent's entry goes back and forth while others look for it. The writer
// changes it without taking its delivery lock.
func TestLookupWhileAnEntryIsArchivedAndRegistered(t *testing.T) {
	s, root := open(t)
	register(t, s, "sub-1", deadPID)
	entry, err := s.Lookup("sub-1")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	run := func(step func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				if err := step(); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	run(func() error { return s.ArchiveGone("") })
	for range 2 {
		run(func() error { _, err := s.Lookup("sub-1"); return err })
	}
	run(func() error {
		all, _, err := s.List(Every)
		if err == nil && len(all) != 1 {
			err = fmt.Errorf("List(Every) = %v, want sub-1 once", ids(all))
		}
		return err
	})
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && !t.Failed(); {
		if err := s.Rewrite(entry); err != nil {
			t.Error(err)
		}
		// The entry is never lost, wherever it is now.
		if _, err := s.Lookup("sub-1"); err != nil {
			t.Error(err)
		}
	}
	close(done)
	wg.Wait()
	if n := len(entryFiles(t, root)) + len(entryFiles(t, root, "gone")); n != 1 {
		t.Errorf("%d copies of the entry, want 1", n)
	}
}

// An entry being rewritten stays in the listing while the writer replaces its
// file. Replacing the file renames over it; a directory read that races with
// that rename can skip it.
func TestListWhileAnEntryIsRewritten(t *testing.T) {
	s, _ := open(t)
	register(t, s, "sub-1", deadPID)
	entry, err := s.Lookup("sub-1")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	started := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		first := true
		for {
			select {
			case <-done:
				return
			default:
			}
			if err := s.Rewrite(entry); err != nil {
				t.Error(err)
				return
			}
			if first {
				first = false
				close(started)
			}
		}
	}()
	<-started
	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		all, _, err := s.List(Every)
		if err != nil {
			close(done)
			wg.Wait()
			t.Fatal(err)
		}
		if len(all) != 1 {
			close(done)
			wg.Wait()
			t.Fatalf("List(Every) = %v, want sub-1 once", ids(all))
		}
	}
	close(done)
	wg.Wait()
}

// A registry whose directory changes on every read still ends the listing
// within the fixed number of reads and keeps every entry. The change is made
// through the readDir hook, never by timing.
func TestListWhenTheDirectoryChangesOnEveryRead(t *testing.T) {
	s, root := open(t)
	register(t, s, "sub-1", deadPID)
	register(t, s, "sub-2", deadPID)
	active := filepath.Join(root, "agents")

	old := readDir
	var changing atomic.Bool
	changing.Store(true)
	reads := 0
	var hookErr error
	readDir = func(path string) ([]os.DirEntry, error) {
		entries, err := old(path)
		if err == nil && path == active && changing.Load() {
			reads++
			probe := filepath.Join(active, fmt.Sprintf(".probe-%d", reads))
			if werr := os.WriteFile(probe, nil, FileMode); werr != nil && hookErr == nil {
				hookErr = werr
			}
		}
		return entries, err
	}
	defer func() { readDir = old }()

	type result struct {
		agents  []Agent
		damaged []error
		err     error
	}
	done := make(chan result, 1)
	go func() {
		agents, damaged, err := s.List(Every)
		done <- result{agents, damaged, err}
	}()
	var got result
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		changing.Store(false)
		<-done
		t.Fatalf("List did not end; read the directory %d times", reads)
	}
	if hookErr != nil {
		t.Fatal(hookErr)
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	if gotIDs := ids(got.agents); !slices.Equal(gotIDs, []string{"sub-1", "sub-2"}) {
		t.Errorf("List = %v, want sub-1 and sub-2", gotIDs)
	}
	// One more read, under the lock, follows reads that never settled.
	if reads != maxDirReads+1 {
		t.Errorf("directory read %d times, want %d when every read sees a change", reads, maxDirReads+1)
	}
}

// An entry that every lock-free read misses, each one racing a change, is found
// by a read that holds the writers off. A process that holds the lock meanwhile
// does not hang the listing, which then lists what it saw.
func TestListWhenEveryLockFreeReadRacesARewrite(t *testing.T) {
	for _, tc := range []struct {
		name     string
		archived func(string) bool
		held     bool // another process holds the registry lock
		want     []string
	}{
		{name: "active", want: []string{"sub-1", "sub-2"}},
		{name: "every", archived: Every, want: []string{"sub-1", "sub-2"}},
		{name: "active, lock held", held: true, want: []string{"sub-2"}},
		{name: "every, lock held", archived: Every, held: true, want: []string{"sub-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, root := open(t)
			register(t, s, "sub-1", deadPID)
			register(t, s, "sub-2", deadPID)
			active := filepath.Join(root, "agents")
			if tc.held {
				release, err := s.lockRegistry(syscall.LOCK_SH)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}

			old := readDir
			reads := 0
			readDir = func(path string) ([]os.DirEntry, error) {
				entries, err := old(path)
				if err != nil || path != active {
					return entries, err
				}
				// Writers share the lock, so none can be at work while a
				// read holds it exclusively.
				probe, perr := s.lockRegistry(syscall.LOCK_SH | syscall.LOCK_NB)
				if errors.Is(perr, syscall.EWOULDBLOCK) {
					return entries, nil
				}
				if perr != nil {
					return nil, perr
				}
				probe()
				reads++
				if err := os.WriteFile(filepath.Join(active, fmt.Sprintf(".probe-%d", reads)), nil, FileMode); err != nil {
					return nil, err
				}
				return slices.DeleteFunc(entries, func(e os.DirEntry) bool { return e.Name() == "sub-1.json" }), nil
			}
			defer func() { readDir = old }()

			agents, _, err := s.List(tc.archived)
			if err != nil {
				t.Fatal(err)
			}
			if got := ids(agents); !slices.Equal(got, tc.want) {
				t.Errorf("List = %v, want %v", got, tc.want)
			}
		})
	}
}

// An entry missed by one read is kept from a later read that sees it.
func TestListKeepsAnEntryMissedByOneRead(t *testing.T) {
	s, root := open(t)
	register(t, s, "sub-1", deadPID)
	register(t, s, "sub-2", deadPID)
	active := filepath.Join(root, "agents")

	old := readDir
	reads := 0
	readDir = func(path string) ([]os.DirEntry, error) {
		entries, err := old(path)
		if err == nil && path == active {
			reads++
			if reads == 1 {
				entries = slices.DeleteFunc(entries, func(e os.DirEntry) bool {
					return e.Name() == "sub-2.json"
				})
			}
		}
		return entries, err
	}
	defer func() { readDir = old }()

	agents, _, err := s.List(Every)
	if err != nil {
		t.Fatal(err)
	}
	if gotIDs := ids(agents); !slices.Equal(gotIDs, []string{"sub-1", "sub-2"}) {
		t.Errorf("List = %v, want sub-1 and sub-2", gotIDs)
	}
	if reads < 2 {
		t.Errorf("directory read %d times, want at least 2", reads)
	}
}

// An entry present on an earlier read is kept even when the final read no
// longer lists it.
func TestListKeepsAnEntryMissingFromLaterReads(t *testing.T) {
	s, root := open(t)
	register(t, s, "sub-1", deadPID)
	register(t, s, "sub-2", deadPID)
	active := filepath.Join(root, "agents")

	old := readDir
	reads := 0
	readDir = func(path string) ([]os.DirEntry, error) {
		entries, err := old(path)
		if err == nil && path == active {
			reads++
			if reads >= 2 {
				entries = slices.DeleteFunc(entries, func(e os.DirEntry) bool {
					return e.Name() == "sub-2.json"
				})
			}
		}
		return entries, err
	}
	defer func() { readDir = old }()

	agents, _, err := s.List(Every)
	if err != nil {
		t.Fatal(err)
	}
	if gotIDs := ids(agents); !slices.Equal(gotIDs, []string{"sub-1", "sub-2"}) {
		t.Errorf("List = %v, want sub-1 and sub-2", gotIDs)
	}
	if reads < 3 {
		t.Errorf("directory read %d times, want at least 3", reads)
	}
}

// Two reads with equal names do not end the listing while the directory itself
// changed during them.
func TestListDoesNotStopOnEqualNamesWhileTheDirectoryChanges(t *testing.T) {
	s, root := open(t)
	register(t, s, "sub-1", deadPID)
	register(t, s, "sub-2", deadPID)
	active := filepath.Join(root, "agents")

	old := readDir
	reads := 0
	var hookErr error
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	readDir = func(path string) ([]os.DirEntry, error) {
		entries, err := old(path)
		if err == nil && path == active {
			reads++
			if reads <= 2 {
				entries = slices.DeleteFunc(entries, func(e os.DirEntry) bool {
					return e.Name() == "sub-2.json"
				})
				stamp := base.Add(time.Duration(reads) * time.Second)
				if cerr := os.Chtimes(path, stamp, stamp); cerr != nil && hookErr == nil {
					hookErr = cerr
				}
			}
		}
		return entries, err
	}
	defer func() { readDir = old }()

	agents, _, err := s.List(Every)
	if err != nil {
		t.Fatal(err)
	}
	if hookErr != nil {
		t.Fatal(hookErr)
	}
	if gotIDs := ids(agents); !slices.Equal(gotIDs, []string{"sub-1", "sub-2"}) {
		t.Errorf("List = %v, want sub-1 and sub-2", gotIDs)
	}
	if reads < 3 {
		t.Errorf("directory read %d times, want at least 3", reads)
	}
}

// An entry removed between two reads is not listed, though an earlier read
// saw its name.
func TestListSkipsAnEntryRemovedBetweenReads(t *testing.T) {
	s, root := open(t)
	register(t, s, "sub-1", deadPID)
	register(t, s, "sub-2", deadPID)
	active := filepath.Join(root, "agents")

	old := readDir
	reads := 0
	var removeErr error
	readDir = func(path string) ([]os.DirEntry, error) {
		entries, err := old(path)
		if err == nil && path == active {
			reads++
			if reads == 1 {
				removeErr = os.Remove(filepath.Join(active, "sub-2.json"))
			}
		}
		return entries, err
	}
	defer func() { readDir = old }()

	agents, _, err := s.List(Every)
	if err != nil {
		t.Fatal(err)
	}
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		t.Fatal(removeErr)
	}
	if gotIDs := ids(agents); !slices.Equal(gotIDs, []string{"sub-1"}) {
		t.Errorf("List = %v, want only sub-1", gotIDs)
	}
	if reads < 2 {
		t.Errorf("directory read %d times, want at least 2", reads)
	}
}

// stuckEntries writes n gone entries that sort before "zzzz" and cannot move.
func stuckEntries(t *testing.T, root string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "mail"), DirMode); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		id := fmt.Sprintf("stuck-%04d", i)
		// A file where the mailbox goes keeps the delivery lock from being taken.
		for path, data := range map[string]string{
			filepath.Join(root, "agents", id+".json"): `{"harness":"fake","pid":4194304}`,
			filepath.Join(root, "mail", id):           "",
		} {
			if err := os.WriteFile(path, []byte(data), FileMode); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestArchiveGoneReachesPastEntriesThatCannotMove(t *testing.T) {
	s, root := open(t)
	register(t, s, "zzzz-gone", deadPID)
	stuckEntries(t, root, archiveLimit)

	if err := s.ArchiveGone(""); err == nil {
		t.Error("ArchiveGone = nil, want why the entries cannot move")
	}

	if got := entryFiles(t, root, "gone"); !slices.Equal(got, []string{"zzzz-gone"}) {
		t.Errorf("archived = %v, want the entry after those that cannot move", got)
	}
}

func TestArchiveGoneTriesALimitedNumberPerCallAndReachesEveryEntry(t *testing.T) {
	s, root := open(t)
	register(t, s, "zzzz-gone", deadPID)
	stuckEntries(t, root, archiveAttempts+100)
	reads := 0
	OnEntryRead(s, func() { reads++ })

	// A call may start where zzzz-gone is beyond its attempts, hardly 20 times over.
	for range 20 {
		reads = 0
		if err := s.ArchiveGone(""); err == nil {
			t.Fatal("ArchiveGone = nil, want why the entries cannot move")
		}
		// A moved entry is read twice.
		if reads > archiveAttempts+1 {
			t.Fatalf("one call read %d entries, want at most %d", reads, archiveAttempts+1)
		}
		if len(entryFiles(t, root, "gone")) > 0 {
			break
		}
	}

	if got := entryFiles(t, root, "gone"); !slices.Equal(got, []string{"zzzz-gone"}) {
		t.Errorf("archived = %v, want the entry after those that cannot move", got)
	}
}

func TestArchiveGoneKeepsAnAgentThatCameBackSinceItWasRead(t *testing.T) {
	s, root := open(t)
	register(t, s, "back", deadPID)
	returned := false
	OnEntryRead(s, func() {
		if !returned {
			returned = true
			register(t, s, "back", os.Getpid())
		}
	})
	archiveGone(t, s, "")
	requireEntries(t, root, []string{"back"}, nil)
}

func TestArchiveGoneNeverWaitsForTheRegistryLock(t *testing.T) {
	s, root := open(t)
	register(t, s, "gone-1", deadPID)
	// A writer's hold, on its own open file as another process has it.
	release, err := s.lockRegistry(syscall.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.ArchiveGone("") }()
	select {
	case err = <-done:
		release()
	case <-time.After(5 * time.Second):
		release()
		<-done
		t.Fatal("ArchiveGone waited for the registry lock")
	}
	if err != nil {
		t.Fatal(err)
	}
	requireEntries(t, root, []string{"gone-1"}, nil)
}

func TestArchiveGoneGoesOnAfterAnEntryThatFailsToMove(t *testing.T) {
	s, root := open(t)
	// Alternating, so that wherever a call starts, a failure comes before an
	// entry that can move.
	for _, id := range []string{"a-stuck", "b-gone", "c-stuck", "d-gone"} {
		register(t, s, id, deadPID)
	}
	if err := os.MkdirAll(filepath.Join(root, "mail"), DirMode); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a-stuck", "c-stuck"} {
		if err := os.WriteFile(filepath.Join(root, "mail", id), nil, FileMode); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ArchiveGone(""); err == nil {
		t.Error("ArchiveGone = nil, want the failure reported")
	}
	requireEntries(t, root, []string{"a-stuck", "c-stuck"}, []string{"b-gone", "d-gone"})
}

func TestResolveByIDPartReadsOnlyTheMatchingArchivedEntries(t *testing.T) {
	s, _ := open(t)
	for _, id := range []string{"abcd-target", "other-1", "other-2", "other-3"} {
		register(t, s, id, deadPID)
	}
	archiveGone(t, s, "")
	reads := 0
	OnEntryRead(s, func() { reads++ })
	a, err := s.ResolveRecipient("abcd")
	if err != nil || a.ID != "abcd-target" {
		t.Fatalf("ResolveRecipient = %q, %v; want abcd-target", a.ID, err)
	}
	if reads != 1 {
		t.Errorf("entry reads = %d, want only the matching one", reads)
	}
}
