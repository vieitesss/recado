package agents

import (
	"context"
	"encoding/json"
	osexec "os/exec"
	"sync"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

const (
	rexTimeout   = 3 * time.Second
	rexWaitDelay = 100 * time.Millisecond
)

// Rex runs the rex command and returns what it printed. The nil Rex runs the
// one on PATH. A rex that is missing or fails leaves the Rex fields empty.
type Rex func(args ...string) ([]byte, error)

type session struct {
	ID    string `json:"session_id"`
	Label string `json:"label"`
}

func (r Rex) sessions(list []store.Agent) map[string]session {
	out := map[string]session{}
	var recorded, blocks []store.Agent
	for _, ag := range list {
		switch {
		case ag.RexSession != "":
			out[ag.ID] = session{ID: ag.RexSession}
			recorded = append(recorded, ag)
		case ag.RexBlock != "" && ag.Live():
			blocks = append(blocks, ag)
		}
	}
	if len(recorded) > 0 {
		if labels := r.labels(); labels != nil {
			for _, ag := range recorded {
				out[ag.ID] = session{ID: ag.RexSession, Label: labels[ag.RexSession]}
			}
		}
	}
	byBlock := r.blockSessions(blocks)
	for _, ag := range blocks {
		if s, ok := byBlock[ag.RexBlock]; ok {
			out[ag.ID] = s
		}
	}
	return out
}

func (r Rex) labels() map[string]string {
	data, err := r.run("ls", "--json")
	if err != nil {
		return nil
	}
	var doc struct {
		Sessions []session `json:"sessions"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	labels := make(map[string]string, len(doc.Sessions))
	for _, s := range doc.Sessions {
		if s.ID != "" && s.Label != "" {
			labels[s.ID] = s.Label
		}
	}
	return labels
}

func (r Rex) blockSessions(list []store.Agent) map[string]session {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = map[string]session{}
	)
	seen := map[string]bool{}
	for _, ag := range list {
		if seen[ag.RexBlock] {
			continue
		}
		seen[ag.RexBlock] = true
		wg.Go(func() {
			if s, ok := r.blockSession(ag.RexBlock); ok {
				mu.Lock()
				out[ag.RexBlock] = s
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return out
}

// Record fills in the Rex session of a registry entry whose environment named
// only the block. It runs rex, so only a registration pays for it.
func (r Rex) Record(ag *store.Agent) {
	if ag.RexSession != "" || ag.RexBlock == "" {
		return
	}
	if s, ok := r.blockSession(ag.RexBlock); ok {
		ag.RexSession = s.ID
	}
}

// blockSession is the Rex session containing block, through
// `rex session inspect`, which accepts a block wherever a session goes.
func (r Rex) blockSession(block string) (session, bool) {
	data, err := r.run("session", "inspect", block, "--json")
	if err != nil {
		return session{}, false
	}
	var s session
	if json.Unmarshal(data, &s) != nil || s.ID == "" {
		return session{}, false
	}
	return s, true
}

func (r Rex) run(args ...string) ([]byte, error) {
	if r != nil {
		return r(args...)
	}
	path, err := osexec.LookPath("rex")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), rexTimeout)
	defer cancel()
	cmd := osexec.CommandContext(ctx, path, args...)
	cmd.WaitDelay = rexWaitDelay
	return cmd.Output()
}
