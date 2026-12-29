package main

import (
	"context"
	"errors"
	"os"
	"sync"

	"github.com/spf13/cobra"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/clipboard"
	"github.com/vieitesss/recado/internal/launch/state"
	"github.com/vieitesss/recado/internal/store"
	"github.com/vieitesss/recado/internal/tui"
)

func (a *app) newTuiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: "Watch the live agents on every machine",
		Long: `Watch the live agents on this machine and on every configured one, in a
terminal view. It changes nothing except what the Rex app shows and the
clipboard.

Agents are grouped by machine. Those waiting on the owner come first, with
Subagents nested under the agent that launched them, marked @MACHINE when
they run on another one. A Subagent whose launch record is still open stays
visible as gone once its machine lists it as no longer live, or as unknown
while its machine hasn't answered. A machine's heading counts the messages
held for it here. When a machine can't be reached, its heading says so and
its last known agents stay, dimmed. Machines added while
the view is open show the next time it starts. Up/down and j/k select, Enter
jumps to the selected agent in the Rex app (the agent shown in detail),
d opens the selected agent's detail and esc goes back to the list, r
refreshes, y copies the selected agent's address (the agent shown in
detail), Y copies its upstream address (only for this machine's agents),
and q or ctrl+c quits from either; esc on the list quits. The view needs a
terminal on stdin and stdout.`,
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			in, inOK := cmd.InOrStdin().(*os.File)
			out, outOK := cmd.OutOrStdout().(*os.File)
			if !inOK || !outOK || !tui.IsTerminal(in) || !tui.IsTerminal(out) {
				return errors.New("tui needs a terminal on stdin and stdout")
			}
			local, records, remotes, err := a.tuiSources(cmd.Context())
			if err != nil {
				return err
			}
			tuiCtx, cancel := context.WithCancel(cmd.Context())
			defer cancel()
			var running jumpRun
			m := tui.New(local, records, running.track(tuiCtx, a.tuiJump(tuiCtx)), remotes...).
				WithClipboard(a.tuiCopy(), a.tuiUpstream()).
				WithHeld(a.tuiHeld())
			err = tui.RunWith(in, out, m)
			cancel()
			running.stop()
			return err
		}),
	}
}

// tuiSources is the local listing, launch records and configured Machines both
// the TUI and the watch stream read.
func (a *app) tuiSources(ctx context.Context) (tui.Source, tui.RecordSource, []tui.Remote, error) {
	lister := agents.Lister{Root: a.Root, Machines: a.Machines}
	remotes, err := a.tuiRemotes(ctx, lister)
	if err != nil {
		return nil, nil, nil, err
	}
	return tui.LocalSource(lister), tuiRecords, remotes, nil
}

// tuiHeld counts the messages held for each Peer, by the id it is pinned under
// now. A Peer whose queue can't be listed is left out.
func (a *app) tuiHeld() tui.HeldSource {
	return func() (map[string]int, error) {
		registry, err := a.machineRegistry()
		if err != nil {
			return nil, err
		}
		peers, err := registry.ListPeers()
		if err != nil || len(peers) == 0 {
			return nil, err
		}
		root, err := a.storeRoot()
		if err != nil {
			return nil, err
		}
		st := store.At(root)
		counts := make(map[string]int, len(peers))
		for _, p := range peers {
			if n, err := st.CountHeld(p.ID); err == nil {
				counts[p.Name] = n
			}
		}
		return counts, nil
	}
}

// tuiCopy copies text with the system clipboard, or asks the view to send
// OSC 52 through Bubble Tea when it is reached over SSH or no native clipboard
// tool is available.
func (a *app) tuiCopy() tui.Copy {
	return func(text string) (tui.CopyResult, error) {
		delivery, err := clipboard.System{}.Copy(text)
		if err != nil {
			return tui.CopyResult{}, err
		}
		return tui.CopyResult{OSC52: delivery.OSC52, Wait: delivery.Wait}, nil
	}
}

// tuiUpstream returns the upstream address agent id has on this installation,
// creating the installation id when it does not exist yet.
func (a *app) tuiUpstream() tui.Upstream {
	return func(id string) (string, error) {
		up, err := a.caller().Upstream(addr.Local(id))
		if err != nil {
			return "", err
		}
		return up.String(), nil
	}
}

// tuiRecords reads this Machine's launch records for the view's rows and detail pane.
// Missing records read as none; reading never creates the directory.
func tuiRecords() ([]tui.LaunchRecord, error) {
	recs, err := state.Open().List()
	if err != nil {
		return nil, err
	}
	out := make([]tui.LaunchRecord, len(recs))
	for i, rec := range recs {
		out[i] = tui.LaunchRecord{
			Host: rec.Host, Name: rec.Name,
			Stage: rec.Stage, Axis: rec.Axis, Item: rec.Item,
			Caller: rec.Caller, CWD: rec.CWD, Report: rec.Report, LaunchTime: rec.LaunchTime,
		}
	}
	return out, nil
}

// jumpRun tracks jumps in flight so leaving the TUI can stop them before the
// command exits.
type jumpRun struct {
	mu      sync.Mutex
	stopped bool
	wg      sync.WaitGroup
}

func (r *jumpRun) track(ctx context.Context, jump tui.Jump) tui.Jump {
	return func(address string) error {
		r.mu.Lock()
		if r.stopped {
			r.mu.Unlock()
			return ctx.Err()
		}
		r.wg.Add(1)
		r.mu.Unlock()
		defer r.wg.Done()
		return jump(address)
	}
}

func (r *jumpRun) stop() {
	r.mu.Lock()
	r.stopped = true
	r.mu.Unlock()
	r.wg.Wait()
}

// tuiJump runs the same lookup and Rex jump as recado focus for the TUI.
func (a *app) tuiJump(ctx context.Context) tui.Jump {
	return func(address string) error {
		to, err := addr.Parse(address)
		if err != nil {
			return err
		}
		_, err = a.focusAgent(ctx, to)
		return err
	}
}

// tuiRemotes is every configured Machine, for the view to read through lister.
func (a *app) tuiRemotes(ctx context.Context, lister agents.Lister) ([]tui.Remote, error) {
	registry, err := a.machineRegistry()
	if err != nil {
		return nil, err
	}
	machines, err := registry.List()
	if err != nil || len(machines) == 0 {
		return nil, err
	}
	// Without an id no agent there can name one here as its creator, so the view
	// loses nothing but that nesting. Reading it never creates the id.
	self, _ := registry.SelfIDIfSet()
	lister.Machines = registry
	remotes := make([]tui.Remote, 0, len(machines))
	for _, m := range machines {
		remotes = append(remotes, tui.Remote{Machine: m.Name, Source: tui.RemoteSource(ctx, lister, m.Name, self)})
	}
	return remotes, nil
}
