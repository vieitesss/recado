package main

import (
	"context"
	"encoding/json"
	osexec "os/exec"
	"sync"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

// rexTimeout bounds each rex call a listing makes, so a wedged rex cannot hang
// recado. rexWaitDelay bounds how long the call then waits for a rex that left
// a child holding its stdout, which the timeout alone would not stop.
const (
	rexTimeout   = 3 * time.Second
	rexWaitDelay = 100 * time.Millisecond
)

// rexSession is a Rex session as a listing shows it.
type rexSession struct {
	ID    string `json:"session_id"`
	Label string `json:"label"`
}

// rexSessions resolves the Rex session of each entry in a listing, keyed by
// agent id. Labels are resolved when listing, not when the entry was written,
// because a session can be renamed.
//
// An entry with a recorded session is labelled through one `rex ls`. A live
// entry that recorded only its block, because it started before recado looked
// the session up or the lookup failed, is resolved from the block. A gone
// entry's block is closed, so it is not asked about. Any failure is silent: the
// session or its label is simply unknown.
func (a *app) rexSessions(list []store.Agent) map[string]rexSession {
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
		if labels := a.rexLabels(); labels != nil {
			for _, ag := range recorded {
				out[ag.ID] = rexSession{ID: ag.RexSession, Label: labels[ag.RexSession]}
			}
		}
	}
	byBlock := a.rexBlockSessions(blocks)
	for _, ag := range blocks {
		if s, ok := byBlock[ag.RexBlock]; ok {
			out[ag.ID] = s
		}
	}
	return out
}

// rexLabels maps every Rex session id to its label, from `rex ls --json`.
func (a *app) rexLabels() map[string]string {
	data, err := a.runRex("ls", "--json")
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

// rexBlockSessions maps each distinct block of list to the session containing
// it, asking Rex about all of them at once.
func (a *app) rexBlockSessions(list []store.Agent) map[string]rexSession {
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
			if s, ok := a.rexBlockSession(ag.RexBlock); ok {
				mu.Lock()
				out[ag.RexBlock] = s
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return out
}

// rexBlockSession is the Rex session containing block, through
// `rex session inspect`, which accepts a block wherever a session goes.
func (a *app) rexBlockSession(block string) (rexSession, bool) {
	data, err := a.runRex("session", "inspect", block, "--json")
	if err != nil {
		return rexSession{}, false
	}
	var s rexSession
	if json.Unmarshal(data, &s) != nil || s.ID == "" {
		return rexSession{}, false
	}
	return s, true
}

// runRex runs rex with args, or the test stub.
func (a *app) runRex(args ...string) ([]byte, error) {
	if a.rex != nil {
		return a.rex(args...)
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
