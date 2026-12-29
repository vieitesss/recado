package agents

import (
	"context"
	"encoding/json"
	osexec "os/exec"
	"sync"
	"time"

	"github.com/vieitesss/recado/internal/rexcli"
	"github.com/vieitesss/recado/internal/store"
)

const (
	rexTimeout   = 3 * time.Second
	rexWaitDelay = 100 * time.Millisecond
)

// Rex runs the rex command and returns what it printed. The nil Rex runs the
// one on PATH; a custom one must be safe for concurrent use. When rex is missing
// or fails, the Rex label and a Rex session that would come from the block stay
// empty, while a recorded Rex session and the block stay set.
type Rex func(args ...string) ([]byte, error)

type rexSession struct {
	ID    string `json:"session_id"`
	Label string `json:"label"`
}

func (r Rex) rexSessions(ctx context.Context, list []store.Agent) map[string]rexSession {
	out := map[string]rexSession{}
	var recorded, blocks []store.Agent
	for _, ag := range list {
		switch {
		case ag.RexSession != "":
			out[ag.ID] = rexSession{ID: ag.RexSession}
			recorded = append(recorded, ag)
		case ag.RexBlock != "" && ag.Live():
			blocks = append(blocks, ag)
		}
	}
	if len(recorded) > 0 {
		if labels := r.labels(ctx); labels != nil {
			for _, ag := range recorded {
				out[ag.ID] = rexSession{ID: ag.RexSession, Label: labels[ag.RexSession]}
			}
		}
	}
	byBlock := r.blockSessions(ctx, blocks)
	for _, ag := range blocks {
		if s, ok := byBlock[ag.RexBlock]; ok {
			out[ag.ID] = s
		}
	}
	return out
}

func (r Rex) labels(ctx context.Context) map[string]string {
	data, err := r.run(ctx, "ls", "--json")
	if err != nil {
		return nil
	}
	var doc struct {
		Sessions []rexSession `json:"sessions"`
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

func (r Rex) blockSessions(ctx context.Context, list []store.Agent) map[string]rexSession {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = map[string]rexSession{}
	)
	seen := map[string]bool{}
	for _, ag := range list {
		if seen[ag.RexBlock] {
			continue
		}
		seen[ag.RexBlock] = true
		wg.Go(func() {
			if s, ok := r.blockSession(ctx, ag.RexBlock); ok {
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
func (r Rex) Record(ctx context.Context, ag *store.Agent) {
	if ag.RexSession != "" || ag.RexBlock == "" {
		return
	}
	if s, ok := r.blockSession(ctx, ag.RexBlock); ok {
		ag.RexSession = s.ID
	}
}

// blockSession is the Rex session containing block, through
// `rex session inspect`, which accepts a block wherever a session goes.
func (r Rex) blockSession(ctx context.Context, block string) (rexSession, bool) {
	data, err := r.run(ctx, "session", "inspect", block, "--json")
	if err != nil {
		return rexSession{}, false
	}
	var s rexSession
	if json.Unmarshal(data, &s) != nil || s.ID == "" {
		return rexSession{}, false
	}
	return s, true
}

func (r Rex) run(ctx context.Context, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r != nil {
		return r(args...)
	}
	path, err := osexec.LookPath("rex")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, rexTimeout)
	defer cancel()
	cmd := rexcli.Command(ctx, path, append([]string{"--autostart=false"}, args...)...)
	cmd.WaitDelay = rexWaitDelay
	return cmd.Output()
}
