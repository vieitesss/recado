package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

// AgentState is what an agent's harness last reported: busy while a turn
// runs, idle between them. An absent state means it never reported one.
type AgentState string

const (
	AgentBusy AgentState = "busy"
	AgentIdle AgentState = "idle"
)

// Valid reports whether s is a state a harness reports.
func (s AgentState) Valid() bool { return s == AgentBusy || s == AgentIdle }

// Agent is one registry entry: agents/<id>.json. The id is the file name, so
// it is never duplicated inside the file.
type Agent struct {
	ID         string     `json:"-"`
	Harness    string     `json:"harness"`
	Endpoint   string     `json:"endpoint"`
	Token      string     `json:"token,omitempty"` // a session credential, never printed
	PID        int        `json:"pid"`
	ProcStart  string     `json:"proc_start,omitempty"` // the OS's identifier of that process's start
	Pane       string     `json:"pane,omitempty"`
	RexSession string     `json:"rex_session,omitempty"` // Rex session id, resolved to a label when listed
	RexBlock   string     `json:"rex_block,omitempty"`
	CWD        string     `json:"cwd,omitempty"`
	Name       string     `json:"name,omitempty"` // readable name: the repository or directory base
	Display    string     `json:"-"`              // Name plus a telling id suffix, filled by List
	Started    time.Time  `json:"started"`
	State      AgentState `json:"state,omitempty"`
	StateTS    string     `json:"state_ts,omitempty"`
	Retired    bool       `json:"retired,omitempty"` // a later id took this process's session over
}

// Live reports whether the agent's session is still there: its process runs and
// an id it registered later did not supersede it. A retired id keeps its
// mailbox, so messages still wait for it and arrive if it resumes.
func (a Agent) Live() bool {
	if a.Retired || a.PID <= 0 {
		return false
	}
	if err := syscall.Kill(a.PID, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return !a.pidReused()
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
	if a.ProcStart != "" {
		current := processStartID(a.PID)
		return current != "" && current != a.ProcStart
	}
	// An entry without the identifier: the process it was registered for had
	// started by then.
	if a.Started.IsZero() {
		return false
	}
	started, ok := processStartTime(a.PID)
	return ok && started.After(a.Started.Add(startTolerance))
}

// Register writes the entry of a session that runs in process a.PID now,
// creating or replacing it atomically. It records that process's start, so
// changing an entry read from the registry goes through Rewrite instead.
func (s *Store) Register(a Agent) error {
	a.ProcStart = processStartID(a.PID)
	return s.Rewrite(a)
}

// Rewrite replaces an entry with a changed copy of what was read from it,
// atomically. The process is not looked at again: the pid may be another's by
// now, and the entry would adopt it.
func (s *Store) Rewrite(a Agent) error {
	if !addr.ValidID(a.ID) {
		return fmt.Errorf("bad agent id %q", a.ID)
	}
	dir := filepath.Join(s.root, "agents")
	if err := ensureDir(dir); err != nil {
		return err
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, "."+a.ID+".*")
	if err != nil {
		return err
	}
	defer func() {
		if tmp != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, a.ID+".json")); err != nil {
		return err
	}
	tmp = nil
	return nil
}

// RetireOthers marks every entry of pid and harnessName other than keepID
// retired, rewriting each atomically. It is for a harness that
// runs one session per process: a session start with a new id supersedes the
// ids that process registered before, so no idle push or relay sender reaches
// the old ones. Entries of another pid or harness are untouched, and an entry
// already retired is left alone.
func (s *Store) RetireOthers(pid int, harnessName, keepID string) error {
	if pid <= 0 {
		return nil
	}
	agents, _, err := s.List()
	if err != nil {
		return err
	}
	for _, a := range agents {
		if a.ID == keepID || a.PID != pid || a.Harness != harnessName || a.Retired {
			continue
		}
		a.Retired = true
		if err := s.Rewrite(a); err != nil {
			return err
		}
	}
	return nil
}

// DamagedError reports a registry entry that is there but cannot be read or
// parsed. It concerns that one agent only.
type DamagedError struct{ Err error }

func (e *DamagedError) Error() string { return e.Err.Error() }

func (e *DamagedError) Unwrap() error { return e.Err }

// Lookup returns the registry entry for id.
func (s *Store) Lookup(id string) (Agent, error) {
	if !addr.ValidID(id) {
		return Agent{}, fmt.Errorf("%w: %q", ErrUnknownAgent, id)
	}
	path := filepath.Join(s.root, "agents", id+".json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Agent{}, fmt.Errorf("%w: %s", ErrUnknownAgent, id)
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
	var a Agent
	if err := json.Unmarshal(data, &a); err != nil {
		return Agent{}, &DamagedError{fmt.Errorf("agents/%s.json: %w", id, err)}
	}
	a.ID = id
	return a, nil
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

// List returns every registered agent, sorted by id, live or gone. An agent
// whose entry is damaged is left out and its *DamagedError is in damaged.
func (s *Store) List() (agents []Agent, damaged []error, err error) {
	entries, err := os.ReadDir(filepath.Join(s.root, "agents"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	agents = make([]Agent, 0, len(entries))
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !addr.ValidID(name) {
			continue
		}
		a, err := s.Lookup(name)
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

// SetState records whether the agent's harness is busy or idle, atomically.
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
