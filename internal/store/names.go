package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/vieitesss/recado/internal/addr"
)

// ErrAmbiguousName means a recipient matches more than one agent.
var ErrAmbiguousName = errors.New("ambiguous agent name")

// DeriveName is the readable name of an agent that registered in cwd: the base
// name of the git work-tree root containing cwd, else the base name of cwd
// itself, lowered and turned into an agent id. "" means no usable name.
func DeriveName(cwd string) string {
	if cwd == "" {
		return ""
	}
	dir := cwd
	if root := workTree(cwd); root != "" {
		dir = root
	}
	return sanitise(filepath.Base(dir))
}

func workTree(cwd string) string {
	for dir := filepath.Clean(cwd); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if parent := filepath.Dir(dir); parent == dir {
			return ""
		}
	}
}

func sanitise(base string) string {
	var b strings.Builder
	dash := true
	for _, r := range strings.ToLower(base) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
			dash = r == '-'
			continue
		}
		if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	s := strings.TrimLeft(b.String(), "-._")
	s = strings.TrimRight(s, "-")
	if !addr.ValidID(s) {
		return ""
	}
	return s
}

func nameAgents(agents []Agent) {
	display := make(map[string]string, len(agents))
	groups := map[string][]Agent{}
	for _, a := range agents {
		display[a.ID] = a.Name
		if a.Live() && a.Name != "" {
			groups[a.Name] = append(groups[a.Name], a)
		}
	}
	for _, group := range groups {
		if len(group) < 2 {
			continue
		}
		for _, a := range group {
			display[a.ID] = a.Name + "-" + tellingSuffix(a.ID, group)
		}
	}
	for i := range agents {
		agents[i].Display = display[agents[i].ID]
	}
}

func tellingSuffix(id string, peers []Agent) string {
	for n := 2; n < len(id); n++ {
		suffix := id[len(id)-n:]
		unique := true
		for _, p := range peers {
			if p.ID != id && strings.HasSuffix(p.ID, suffix) {
				unique = false
				break
			}
		}
		if unique {
			return suffix
		}
	}
	return id
}

// ResolveRecipient maps query to the agent a message goes to. An exact
// registered id wins, live or gone. Otherwise query names a live agent by the
// name it displays or its base name: one match resolves to its id, several are
// ambiguous. If no name matches and query is at least 4 characters long, a
// unique id prefix or suffix resolves to that agent, preferring live over gone.
func (s *Store) ResolveRecipient(query string) (Agent, error) {
	a, err := s.Lookup(query)
	if err == nil {
		return a, nil
	}
	if !errors.Is(err, ErrUnknownAgent) {
		return Agent{}, err
	}
	// Only the active agents can be live, and only a live one has a name.
	agents, _, err := s.List(nil)
	if err != nil {
		return Agent{}, err
	}
	var matches []Agent
	for _, a := range agents {
		if a.Live() && a.Name != "" && (a.Name == query || a.Display == query) {
			matches = append(matches, a)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return Agent{}, ambiguousError(query, "live", matches)
	}
	if len(query) >= 4 {
		matching := func(id string) bool { return strings.HasPrefix(id, query) || strings.HasSuffix(id, query) }
		agents, _, err := s.List(matching)
		if err != nil {
			return Agent{}, err
		}
		var live, gone []Agent
		for _, a := range agents {
			if matching(a.ID) {
				if a.Live() {
					live = append(live, a)
				} else {
					gone = append(gone, a)
				}
			}
		}
		if len(live) == 1 {
			return live[0], nil
		}
		if len(live) > 1 {
			return Agent{}, ambiguousError(query, "live", live)
		}
		if len(gone) == 1 {
			return gone[0], nil
		}
		if len(gone) > 1 {
			return Agent{}, ambiguousError(query, "gone", gone)
		}
	}
	return Agent{}, fmt.Errorf("%w: %s", ErrUnknownAgent, query)
}

// ResolveMailbox maps query to the mailbox id to read. An exact registered id
// wins, live or gone. Otherwise own marks the caller's own address, whose
// mailbox is always readable; an exact mailbox id wins over a name resolving to
// another agent; and a name resolving to one agent uses its id. An ambiguous
// name stays an error, unknown ids are readable only when their mailbox exists,
// and other resolution or stat errors are returned.
func (s *Store) ResolveMailbox(query string, own bool) (string, error) {
	ag, err := s.ResolveRecipient(query)
	if err == nil && ag.ID == query {
		return ag.ID, nil
	}
	if err != nil && !errors.Is(err, ErrUnknownAgent) && !errors.Is(err, ErrAmbiguousName) {
		return "", err
	}
	if err != nil && own {
		return query, nil
	}
	found, statErr := s.HasMailbox(query)
	if found && statErr == nil {
		return query, nil
	}
	if err == nil {
		return ag.ID, nil
	}
	if errors.Is(err, ErrAmbiguousName) {
		return "", err
	}
	if errors.Is(statErr, syscall.ENAMETOOLONG) {
		return "", err
	}
	if statErr != nil {
		return "", statErr
	}
	return "", err
}

func ambiguousError(query, session string, matches []Agent) error {
	lines := make([]string, len(matches))
	for i, a := range matches {
		lines[i] = fmt.Sprintf("  %s %s %s", a.Display, a.ID, a.CWD)
	}
	return fmt.Errorf("%w %q: %d %s agents match:\n%s", ErrAmbiguousName, query, len(matches), session, strings.Join(lines, "\n"))
}
