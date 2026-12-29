package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/atomicfile"
	"github.com/vieitesss/recado/internal/envelope"
)

// AgentState is what an agent's harness last reported: busy while a turn
// runs, asking while it waits at a prompt only its owner can answer, idle
// between turns. An absent state means it never reported one.
type AgentState string

const (
	AgentBusy   AgentState = "busy"
	AgentAsking AgentState = "asking"
	AgentIdle   AgentState = "idle"
)

// Valid reports whether s is a state a harness reports.
func (s AgentState) Valid() bool { return s == AgentBusy || s == AgentAsking || s == AgentIdle }

// Agent is one registry entry: agents/<id>.json, or agents/gone/<id>.json once
// archived. The id is the file name, so it is never duplicated inside the file.
type Agent struct {
	ID           string     `json:"-"`
	Harness      string     `json:"harness"`
	Endpoint     string     `json:"endpoint"`
	Token        string     `json:"token,omitempty"` // a session credential, never printed
	PID          int        `json:"pid"`
	ProcStart    string     `json:"proc_start,omitempty"`    // the OS's identifier of that process's start
	PIDNamespace string     `json:"pid_namespace,omitempty"` // the Linux PID namespace that pid belongs to
	Pane         string     `json:"pane,omitempty"`
	RexSession   string     `json:"rex_session,omitempty"` // Rex session id, resolved to a label when listed
	RexBlock     string     `json:"rex_block,omitempty"`
	CWD          string     `json:"cwd,omitempty"`
	Name         string     `json:"name,omitempty"` // readable name: the repository or directory base
	Display      string     `json:"-"`              // Name plus a telling id suffix, filled by List
	LaunchedBy   string     `json:"launched_by,omitempty"`
	Model        string     `json:"model,omitempty"`
	Started      time.Time  `json:"started"`
	State        AgentState `json:"state,omitempty"`
	StateTS      string     `json:"state_ts,omitempty"`
	Retired      bool       `json:"retired,omitempty"` // a later id took this process's session over
}

// Live reports whether the agent's session is still there: its process runs and
// an id it registered later did not supersede it. A retired id keeps its
// mailbox, so messages still wait for it and arrive if it resumes.
func (a Agent) Live() bool {
	if a.Retired || a.PID <= 0 || !a.samePIDNamespace() {
		return false
	}
	if err := syscall.Kill(a.PID, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	proc := observeProcess(a.PID)
	if proc.zombie {
		return false
	}
	return !a.pidReusedFrom(proc)
}

func (a Agent) samePIDNamespace() bool {
	return a.PIDNamespace == "" || a.PIDNamespace == pidNamespace()
}

// KnownGone reports whether the entry is known to be gone: its PID belongs to
// this PID namespace (or names none) and that process is not live. An entry of
// another PID namespace cannot be told from here, so it is not known gone.
func (a Agent) KnownGone() bool {
	return a.samePIDNamespace() && !a.Live()
}

// startTolerance is how far apart two wall-clock readings of the same moment
// may be.
const startTolerance = 5 * time.Second

// ReplacedBy reports that the process pid is not the one this entry names:
// another pid, or the same one held by a later process. A pid of 0 or less
// says nothing.
func (a Agent) ReplacedBy(pid int) bool {
	return pid > 0 && (pid != a.PID || a.pidReused())
}

// pidReused reports whether the process now holding a.PID is not the one the
// entry was registered for. It says no whenever the OS will not tell when that
// process started.
func (a Agent) pidReused() bool {
	return a.pidReusedFrom(observeProcess(a.PID))
}

// pidReusedFrom is pidReused from an observation already made of a.PID.
func (a Agent) pidReusedFrom(proc processObservation) bool {
	if a.ProcStart != "" {
		current := proc.startID()
		return current != "" && current != a.ProcStart
	}
	// An entry without the identifier: the process it was registered for had
	// started by then.
	if a.Started.IsZero() {
		return false
	}
	started, ok := proc.startTime()
	return ok && started.After(a.Started.Add(startTolerance))
}

// Register writes the entry of a session that runs in process a.PID now,
// creating or replacing it atomically. It records that process's start, so
// changing an entry read from the registry goes through Rewrite instead.
func (s *Store) Register(a Agent) error {
	a.ProcStart = ProcessStartID(a.PID)
	a.PIDNamespace = pidNamespace()
	return s.Rewrite(a)
}

// Rewrite replaces an entry with a changed copy of what was read from it,
// atomically, and makes it active again if it was archived. The process is not
// looked at again: the pid may be another's by now, and the entry would adopt
// it.
func (s *Store) Rewrite(a Agent) error {
	if !addr.ValidID(a.ID) {
		return fmt.Errorf("bad agent id %q", a.ID)
	}
	dir := filepath.Join(s.root, activeDir)
	if err := ensureDir(dir); err != nil {
		return err
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	// The slow part, the sync, stays outside the lock.
	pending, err := atomicfile.PrepareWithSync(s.entryPath(activeDir, a.ID), data, FileMode, s.fsync)
	if err != nil {
		return err
	}
	defer pending.Discard()
	release, err := s.lockRegistry(syscall.LOCK_SH)
	if err != nil {
		return err
	}
	defer release()
	if err := pending.Commit(); err != nil {
		return err
	}
	// The active copy wins, so stopping here leaves only a stale file behind.
	if err := os.Remove(s.entryPath(archiveDir, a.ID)); err != nil && !errors.Is(err, os.ErrNotExist) && !s.noArchive(err) {
		return err
	}
	return nil
}

// UpdateAgent rewrites id's registry entry with the change, under id's
// delivery lock. change receives a copy of the entry and reports whether that
// copy is to be written. UpdateAgent first calls change on the entry as it is
// without the lock; when change returns false it returns without locking or
// writing. Otherwise it takes the delivery lock, looks the entry up again and
// calls change on that fresh copy, so a decision made before the lock is never
// written; only the fresh copy is rewritten.
//
// An unknown or damaged entry is returned as Lookup's error and change is not
// called.
func (s *Store) UpdateAgent(id string, change func(*Agent) bool) error {
	a, err := s.Lookup(id)
	if err != nil {
		return err
	}
	if !change(&a) {
		return nil
	}
	release, err := s.LockDelivery(id)
	if err != nil {
		return err
	}
	defer release()
	a, err = s.Lookup(id)
	if err != nil {
		return err
	}
	if !change(&a) {
		return nil
	}
	return s.Rewrite(a)
}

// RetireOthers marks every entry of pid and harnessName other than keepID
// retired, rewriting each atomically. It is for a harness that
// runs one session per process: a session start with a new id supersedes the
// ids that process registered before, so no idle push or relay sender reaches
// the old ones. Entries of another pid or harness are untouched, and an entry
// already retired is left alone. Each entry is decided again with its delivery
// lock held, so a change made at the same time is kept; an entry that vanished
// or became damaged after the listing is skipped.
func (s *Store) RetireOthers(pid int, harnessName, keepID string) error {
	if pid <= 0 {
		return nil
	}
	agents, _, err := s.List(nil)
	if err != nil {
		return err
	}
	belongs := func(a Agent) bool {
		return a.ID != keepID && a.PID == pid && a.Harness == harnessName && !a.Retired && a.samePIDNamespace()
	}
	for _, a := range agents {
		if !belongs(a) {
			continue
		}
		err := s.UpdateAgent(a.ID, func(fresh *Agent) bool {
			if !belongs(*fresh) {
				return false
			}
			fresh.Retired = true
			return true
		})
		if err != nil {
			var damaged *DamagedError
			if !errors.Is(err, ErrUnknownAgent) && !errors.As(err, &damaged) {
				return err
			}
		}
	}
	return nil
}

// DamagedError reports a registry entry that is there but cannot be read or
// parsed. It concerns that one agent only.
type DamagedError struct{ Err error }

func (e *DamagedError) Error() string { return e.Err.Error() }

func (e *DamagedError) Unwrap() error { return e.Err }

// maxAgentIDLen keeps id.json within the 255-byte file name limit of common
// file systems. An id that cannot name its entry file is unknown.
const maxAgentIDLen = 250

// Lookup returns the registry entry for id, active or archived.
func (s *Store) Lookup(id string) (Agent, error) {
	if !addr.ValidID(id) || len(id) > maxAgentIDLen {
		return Agent{}, fmt.Errorf("%w: %q", ErrUnknownAgent, id)
	}
	a, err := s.readEither(id, activeDir, archiveDir)
	if !errors.Is(err, os.ErrNotExist) {
		return a, err
	}
	// The entry may have moved between the two reads. With archiving held off it
	// can only become active, and it is written there before the archived copy
	// goes, so this order cannot miss it.
	release, err := s.lockRegistry(syscall.LOCK_SH)
	if err == nil {
		defer release()
		a, err = s.readEither(id, archiveDir, activeDir)
	}
	if errors.Is(err, os.ErrNotExist) {
		return Agent{}, fmt.Errorf("%w: %s", ErrUnknownAgent, id)
	}
	return a, err
}

// Unarchived reports whether id has an entry outside the archive, damaged or
// not. An agent without one is unknown or archived.
func (s *Store) Unarchived(id string) (bool, error) {
	_, err := s.readEntry(activeDir, id)
	var damaged *DamagedError
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case errors.As(err, &damaged):
		return true, nil
	}
	return err == nil, err
}

// readEither reads id's entry from first, or from second if first has none.
func (s *Store) readEither(id, first, second string) (Agent, error) {
	a, err := s.readEntry(first, id)
	if errors.Is(err, os.ErrNotExist) {
		return s.readEntry(second, id)
	}
	return a, err
}

// readEntry reads id's entry in dir. A missing file is os.ErrNotExist.
func (s *Store) readEntry(dir, id string) (Agent, error) {
	path := s.entryPath(dir, id)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Agent{}, err
	}
	if dir == archiveDir && s.noArchive(err) {
		return Agent{}, os.ErrNotExist
	}
	if s.entryRead != nil {
		s.entryRead(path)
	}
	if err != nil {
		if damagedEntry(path, err) {
			return Agent{}, &DamagedError{err}
		}
		return Agent{}, err
	}
	var entry struct {
		Agent
		Harness *string `json:"harness"`
	}
	if err := json.Unmarshal(data, &entry); err != nil {
		return Agent{}, &DamagedError{fmt.Errorf("%s/%s.json: %w", dir, id, err)}
	}
	if entry.Harness == nil || (*entry.Harness != "" && strings.TrimSpace(*entry.Harness) == "") {
		return Agent{}, &DamagedError{fmt.Errorf("%s/%s.json: names no harness", dir, id)}
	}
	a := entry.Agent
	a.Harness = *entry.Harness
	a.ID = id
	return a, nil
}

// noArchive reports whether err, from reaching into the archive, comes from
// what sits at its path not being a directory. That holds no entries.
func (s *Store) noArchive(err error) bool {
	if !errors.Is(err, syscall.ENOTDIR) {
		return false
	}
	info, serr := os.Stat(filepath.Join(s.root, filepath.FromSlash(archiveDir)))
	return serr != nil || !info.IsDir()
}

// damagedEntry reports whether err, from reading the registry entry at path,
// will come back until that entry is repaired. An error that may pass, or one
// that comes from the registry directory, is not damage.
func damagedEntry(path string, err error) bool {
	var stat func(string) (os.FileInfo, error)
	switch {
	case errors.Is(err, syscall.EISDIR):
		return true
	case errors.Is(err, os.ErrPermission):
		stat = os.Stat
	case errors.Is(err, syscall.ELOOP):
		stat = os.Lstat
	default:
		return false
	}
	// The entry is out of reach when its directory cannot be searched or loops.
	_, serr := stat(path)
	return serr == nil
}

// Every accepts every archived entry, for List.
func Every(string) bool { return true }

// List returns the registered agents, sorted by id, live or gone: every active
// one, and the archived ones whose id archived accepts. A nil archived reads
// none. An agent whose entry is damaged is left out and its *DamagedError is in
// damaged.
func (s *Store) List(archived func(id string) bool) (agents []Agent, damaged []error, err error) {
	ids, err := s.entryIDs(archived)
	if err != nil {
		return nil, nil, err
	}
	agents = make([]Agent, 0, len(ids))
	for _, id := range ids {
		a, err := s.Lookup(id)
		var bad *DamagedError
		switch {
		case errors.As(err, &bad):
			damaged = append(damaged, bad)
		case errors.Is(err, ErrUnknownAgent): // removed since the directory was read
		case err != nil:
			return nil, nil, err
		default:
			agents = append(agents, a)
		}
	}
	sort.Slice(agents, func(i, j int) bool { return agents[i].ID < agents[j].ID })
	nameAgents(agents)
	return agents, damaged, nil
}

// maxDirReads bounds how many times readDirStable reads a changing directory.
const maxDirReads = 8

// readDir is os.ReadDir; tests replace it to make a change during a read.
var readDir = os.ReadDir

// readDirStable returns the names of path's entries from every read, together.
// Rewriting an entry renames over it under the shared registry lock, so it can
// run beside a directory read; a read racing with that rename can skip the
// entry. Directory modification times can tie across a change, so one read is
// never trusted on its own: read until two consecutive reads see the same
// names and an unchanged directory, and stop after maxDirReads reads in any
// case, reporting then that the reads never settled. A name whose entry has
// gone meanwhile does no harm: callers look each one up and skip the ones that
// are gone.
func readDirStable(path string) (all []os.DirEntry, settled bool, err error) {
	seen := make(map[string]bool)
	var last []string
	lastStable := false
	for range maxDirReads {
		before, err := os.Stat(path)
		if err != nil {
			return nil, false, err
		}
		entries, err := readDir(path)
		if err != nil {
			return nil, false, err
		}
		after, err := os.Stat(path)
		if err != nil {
			return nil, false, err
		}
		stable := os.SameFile(before, after) && before.ModTime().Equal(after.ModTime())
		names := make([]string, len(entries))
		for i, e := range entries {
			name := e.Name()
			names[i] = name
			if !seen[name] {
				seen[name] = true
				all = append(all, e)
			}
		}
		if stable && lastStable && last != nil && slices.Equal(names, last) {
			return all, true, nil
		}
		last = names
		lastStable = stable
	}
	return all, false, nil
}

// entryIDs are the ids List reads, in file name order. A registry that is not
// there has none. When the lock-free reads of a directory never settle, the
// directories are read once more with every writer held off, so that entries
// being rewritten are not missed; if the lock for that cannot be had, the ids
// are the ones already seen.
func (s *Store) entryIDs(archived func(id string) bool) ([]string, error) {
	var files []string
	type reader func(path string) ([]os.DirEntry, error)
	collect := func(dir string, accept func(string) bool, read reader) error {
		entries, err := read(filepath.Join(s.root, filepath.FromSlash(dir)))
		if errors.Is(err, os.ErrNotExist) || dir == archiveDir && s.noArchive(err) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			id, ok := strings.CutSuffix(e.Name(), ".json")
			if ok && addr.ValidID(id) && accept(id) {
				files = append(files, e.Name())
			}
		}
		return nil
	}
	collectAll := func(read reader) error {
		if archived != nil {
			if err := collect(archiveDir, archived, read); err != nil {
				return err
			}
		}
		return collect(activeDir, Every, read)
	}

	unsettled := false
	lockFree := func() error {
		if archived != nil {
			// The archive first, with archiving held off: an entry on its way
			// back is still there, or already active.
			release, err := s.lockRegistry(syscall.LOCK_SH)
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			defer release()
		}
		return collectAll(func(path string) ([]os.DirEntry, error) {
			entries, settled, err := readDirStable(path)
			unsettled = unsettled || err == nil && !settled
			return entries, err
		})
	}
	if err := lockFree(); err != nil {
		return nil, err
	}
	// The shared lock is let go by now: it is never upgraded.
	if unsettled {
		if release, err := s.lockRegistryWithin(syscall.LOCK_EX, registryWait); err == nil {
			defer release()
			if err := collectAll(readDir); err != nil {
				return nil, err
			}
		}
	}
	slices.Sort(files)
	files = slices.Compact(files)
	for i := range files {
		files[i] = strings.TrimSuffix(files[i], ".json")
	}
	return files, nil
}

// SetState records whether the agent's harness is busy, asking or idle,
// atomically.
func (s *Store) SetState(id string, state AgentState) error {
	if !state.Valid() {
		return fmt.Errorf("bad agent state %q", state)
	}
	a, err := s.Lookup(id)
	if err != nil {
		return err
	}
	a.State = state
	a.StateTS = envelope.FormatTime(time.Now())
	return s.Rewrite(a)
}
