package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/vieitesss/recado/internal/agents"
)

type lineSink struct {
	ch chan string
}

func newLineSink() *lineSink { return &lineSink{ch: make(chan string, 256)} }

func (s *lineSink) Write(p []byte) (int, error) {
	s.ch <- string(p)
	return len(p), nil
}

type gatedWriter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once

	mu    sync.Mutex
	lines []string
}

func newGatedWriter() *gatedWriter {
	return &gatedWriter{started: make(chan struct{}), release: make(chan struct{})}
}

func (w *gatedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.lines = append(w.lines, string(p))
	w.mu.Unlock()
	w.once.Do(func() {
		close(w.started)
		<-w.release
	})
	return len(p), nil
}

func (w *gatedWriter) written() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.lines...)
}

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type watchRun struct {
	t      *testing.T
	out    *lineSink
	errOut *lockedBuffer
	cancel context.CancelFunc
	done   chan error
	once   sync.Once
	err    error
}

func startWatch(t *testing.T, m *Model, in io.Reader, opts WatchOptions) *watchRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &watchRun{
		t: t, out: newLineSink(), errOut: &lockedBuffer{},
		cancel: cancel, done: make(chan error, 1),
	}
	go func() { r.done <- Watch(ctx, m, in, r.out, r.errOut, opts) }()
	t.Cleanup(func() {
		if err := r.stop(); err != nil {
			t.Errorf("Watch: %v", err)
		}
	})
	return r
}

func (r *watchRun) stop() error {
	r.once.Do(func() {
		r.cancel()
		select {
		case r.err = <-r.done:
		case <-time.After(3 * time.Second):
			r.err = errors.New("Watch did not stop")
		}
	})
	return r.err
}

func (r *watchRun) waitFor(timeout time.Duration, what string, pred func(snapshot) bool) (snapshot, map[string]any) {
	r.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			r.t.Fatalf("timed out waiting for %s", what)
		}
		timer := time.NewTimer(remaining)
		select {
		case line := <-r.out.ch:
			timer.Stop()
			s, raw := decodeSnapshotLine(r.t, line)
			if pred(s) {
				return s, raw
			}
		case <-timer.C:
			r.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func decodeSnapshotLine(t *testing.T, line string) (snapshot, map[string]any) {
	t.Helper()
	var s snapshot
	if err := json.Unmarshal([]byte(line), &s); err != nil {
		t.Fatalf("snapshot line %q: %v", line, err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		t.Fatalf("snapshot line %q: %v", line, err)
	}
	return s, raw
}

func (r *watchRun) expectNoLine(d time.Duration) {
	r.t.Helper()
	select {
	case line := <-r.out.ch:
		r.t.Fatalf("unexpected snapshot line %q", line)
	case <-time.After(d):
	}
}

func waitUntil(t *testing.T, deadline time.Duration, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(deadline)
	for {
		if cond() {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func watchModel(local Source, records RecordSource, remotes ...Remote) *Model {
	m := New(local, records, nil, remotes...)
	m.home = "/home/me"
	return m
}

func findSnapshotAgent(t *testing.T, s snapshot, id string) snapshotAgent {
	t.Helper()
	for _, m := range s.Machines {
		for _, a := range m.Agents {
			if a.ID == id {
				return a
			}
		}
	}
	t.Fatalf("agent %q not found in %+v", id, s)
	return snapshotAgent{}
}

func rawAgent(t *testing.T, raw map[string]any, id string) map[string]any {
	t.Helper()
	for _, m := range raw["machines"].([]any) {
		for _, a := range m.(map[string]any)["agents"].([]any) {
			am := a.(map[string]any)
			if am["id"] == id {
				return am
			}
		}
	}
	t.Fatalf("raw agent %q not found in %+v", id, raw)
	return nil
}

func TestWatchSnapshotFieldsAndAsking(t *testing.T) {
	const home = "/home/me"
	mgr := agents.Agent{
		ID: "mgr", Address: "recado://local/mgr", Name: "manager",
		Harness: "claude", Model: "anthropic/claude-opus-5-6",
		PID: 10, Live: true, State: "idle", CWD: home + "/work",
		Started: "2026-08-01T09:00:00.000Z", StateTS: "2026-08-01T10:00:00.000Z",
	}
	sub := agents.Agent{
		ID: "sub", Address: "recado://local/sub", Name: "worker",
		Harness: "pi", Model: "openai/gpt-5",
		PID: 11, Live: true, State: "busy", CWD: home + "/sub",
		LaunchedBy: "recado://local/mgr",
		Started:    "2026-08-01T09:01:00.000Z", StateTS: "2026-08-01T10:05:00.000Z",
	}
	ask := agents.Agent{
		ID: "ask", Address: "recado://local/ask", Name: "asker",
		Harness: "codex", Model: "codex-5",
		PID: 12, Live: true, State: "asking", CWD: home + "/ask",
		Started: "2026-08-01T09:02:00.000Z", StateTS: "2026-08-01T10:06:00.000Z",
	}
	m := watchModel(fixedSource([]agents.Agent{mgr, sub, ask}, nil), nil)

	r := startWatch(t, m, strings.NewReader(""), WatchOptions{
		LocalInterval: 5 * time.Second, Heartbeat: 5 * time.Second,
	})
	first, _ := r.waitFor(time.Second, "initial snapshot", func(s snapshot) bool { return s.V == 1 })
	if first.Machines[0].Status != "connecting" || first.Machines[0].AsOf != "" {
		t.Errorf("initial machine = %+v, want connecting without as_of", first.Machines[0])
	}
	s, raw := r.waitFor(2*time.Second, "local snapshot", func(s snapshot) bool {
		return s.Machines[0].Status == "ok" && len(s.Machines[0].Agents) == 3
	})
	got := s.Machines[0]
	if got.Name != "local" || got.Error != "" || got.AsOf == "" {
		t.Errorf("machine = %+v, want local, ok, no error, with as_of", got)
	}
	if s.Waiting != 1 || s.Asking != 1 {
		t.Errorf("counts = waiting %d asking %d, want 1 and 1", s.Waiting, s.Asking)
	}

	manager := findSnapshotAgent(t, s, "mgr")
	wantManager := snapshotAgent{
		ID: "mgr", Address: "recado://local/mgr", Name: "manager", Depth: 0,
		State: "idle", Dir: "~/work", Harness: "claude", Model: "anthropic/claude-opus-5-6",
		Since: "2026-08-01T10:00:00.000Z",
	}
	if manager != wantManager {
		t.Errorf("manager = %+v, want %+v", manager, wantManager)
	}
	worker := findSnapshotAgent(t, s, "sub")
	if worker.Depth != 1 || worker.State != "busy" || worker.Dir != "~/sub" ||
		worker.Harness != "pi" || worker.Model != "openai/gpt-5" ||
		worker.Since != "2026-08-01T10:05:00.000Z" || worker.Waiting {
		t.Errorf("worker = %+v, want nested busy subagent", worker)
	}
	asker := findSnapshotAgent(t, s, "ask")
	if asker.State != "asking" || !asker.Waiting || asker.Depth != 0 ||
		asker.Since != "2026-08-01T10:06:00.000Z" {
		t.Errorf("asker = %+v, want asking waiting at top", asker)
	}
	rawManager := rawAgent(t, raw, "mgr")
	for _, key := range []string{"waiting", "subagent", "machine"} {
		if _, ok := rawManager[key]; ok {
			t.Errorf("non-waiting top agent has %s: %v", key, rawManager)
		}
	}
	if rawAgent(t, raw, "ask")["waiting"] != true {
		t.Errorf("asking agent raw = %v, want waiting true", rawAgent(t, raw, "ask"))
	}
}

func TestWatchSnapshotUpstreamOnlyForAgentsOfThisMachine(t *testing.T) {
	mgr := liveAgent("mgr", "/home/me/work", "idle", 1)
	awayChild := agentOn("pi", "away-child", "/srv/away", "busy", 1)
	awayChild.LaunchedBy = "recado://local/mgr"
	remoteBoss := agentOn("pi", "boss", "/srv/boss", "idle", 1)
	localChild := liveAgent("local-child", "/home/me/child", "busy", 1)
	localChild.LaunchedBy = "recado://pi/boss"
	gone := fullGoneAgent("gone-local", "/home/me/gone")
	localRec := goneRecord("local", "gone-local", "/home/me/gone")
	m := watchModel(fixedSource([]agents.Agent{mgr, localChild, gone}, nil), func() ([]LaunchRecord, error) {
		return []LaunchRecord{localRec}, nil
	}, Remote{Machine: "pi", Source: fixedSource([]agents.Agent{remoteBoss, awayChild}, nil)})
	m.WithSelfID("inst-1")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	m.machines[0].records = []LaunchRecord{localRec}
	deliver(m, 0, []agents.Agent{mgr, localChild, gone}, nil)
	deliver(m, 1, []agents.Agent{remoteBoss, awayChild}, nil)
	s := m.snapshot()
	local := findSnapshotAgent(t, s, "mgr")
	if local.Upstream != "recado+upstream://inst-1/mgr" {
		t.Errorf("local manager upstream = %q, want recado+upstream://inst-1/mgr", local.Upstream)
	}
	if got := findSnapshotAgent(t, s, "away-child"); got.Upstream != "" {
		t.Errorf("agent on pi has upstream %q, want none", got.Upstream)
	}
	if got := findSnapshotAgent(t, s, "boss"); got.Upstream != "" {
		t.Errorf("agent on pi group has upstream %q, want none", got.Upstream)
	}
	if got := findSnapshotAgent(t, s, "local-child"); got.Upstream != "recado+upstream://inst-1/local-child" {
		t.Errorf("local agent nested under pi has upstream %q, want its local upstream", got.Upstream)
	}
	if got := findSnapshotAgent(t, s, "gone-local"); got.Upstream != "recado+upstream://inst-1/gone-local" {
		t.Errorf("gone local agent has upstream %q, want its local upstream", got.Upstream)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := rawAgent(t, decoded, "away-child")["upstream"]; ok {
		t.Errorf("remote agent JSON has upstream: %v", rawAgent(t, decoded, "away-child"))
	}
	if got := rawAgent(t, decoded, "mgr")["upstream"]; got != "recado+upstream://inst-1/mgr" {
		t.Errorf("local agent JSON upstream = %v, want its upstream address", got)
	}
}

func TestWatchSnapshotLeavesUpstreamOutWithoutInstallationID(t *testing.T) {
	m := watchModel(fixedSource([]agents.Agent{liveAgent("one", "/home/me/one", "idle", 1)}, nil), nil)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 10})
	deliver(m, 0, []agents.Agent{liveAgent("one", "/home/me/one", "idle", 1)}, nil)
	if got := findSnapshotAgent(t, m.snapshot(), "one"); got.Upstream != "" {
		t.Errorf("upstream = %q without an installation id, want none", got.Upstream)
	}
}

func TestWatchSnapshotRefreshesSelfIDAndKeepsItOnFailedRead(t *testing.T) {
	one := liveAgent("one", "/home/me/one", "idle", 1)
	m := watchModel(fixedSource([]agents.Agent{one}, nil), nil)
	current, fail := "", false
	m.WithSelfIDSource(func() (string, error) {
		if fail {
			return "", errors.New("machines.toml: permission denied")
		}
		return current, nil
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 10})
	deliver(m, 0, []agents.Agent{one}, nil)
	if got := findSnapshotAgent(t, m.snapshot(), "one").Upstream; got != "" {
		t.Fatalf("upstream without an id = %q, want none", got)
	}
	current = "inst-1"
	if got := findSnapshotAgent(t, m.snapshot(), "one").Upstream; got != "recado+upstream://inst-1/one" {
		t.Fatalf("upstream after id appears = %q, want recado+upstream://inst-1/one", got)
	}
	fail = true
	if got := findSnapshotAgent(t, m.snapshot(), "one").Upstream; got != "recado+upstream://inst-1/one" {
		t.Errorf("upstream after failed read = %q, want last known recado+upstream://inst-1/one", got)
	}
	fail, current = false, ""
	if got := findSnapshotAgent(t, m.snapshot(), "one").Upstream; got != "recado+upstream://inst-1/one" {
		t.Errorf("upstream after empty read = %q, want last known recado+upstream://inst-1/one", got)
	}
}

func TestWatchStartSnapshotIsPrintedBeforeLaterUpdates(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)
	m := watchModel(fixedSource([]agents.Agent{
		liveAgent("one", "/home/me/one", "busy", 1),
	}, nil), nil)
	r := startWatch(t, m, strings.NewReader(""), WatchOptions{
		LocalInterval: time.Second, Heartbeat: 5 * time.Second,
	})
	first, _ := r.waitFor(time.Second, "initial snapshot", func(s snapshot) bool { return s.V == 1 })
	if first.Machines[0].Status != "connecting" {
		t.Fatalf("first snapshot machine status = %q, want connecting", first.Machines[0].Status)
	}
	second, _ := r.waitFor(time.Second, "loaded snapshot", func(s snapshot) bool { return s.Machines[0].Status == "ok" })
	if len(second.Machines[0].Agents) != 1 || second.Machines[0].Agents[0].ID != "one" {
		t.Fatalf("loaded snapshot machine = %+v, want agent one", second.Machines[0])
	}
}

func TestWatchPrintsEveryChangedSnapshotWithOneCPU(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)
	var calls atomic.Int32
	source := func(bool) ([]agents.Agent, []error, error) {
		n := int(calls.Add(1))
		if n > 5 {
			n = 5
		}
		return []agents.Agent{liveAgent(fmt.Sprintf("a%d", n), "/home/me/a", "busy", 1)}, nil, nil
	}
	m := watchModel(source, nil)
	r := startWatch(t, m, strings.NewReader(""), WatchOptions{
		LocalInterval: 10 * time.Millisecond, Heartbeat: time.Hour,
	})
	first, _ := r.waitFor(time.Second, "initial snapshot", func(s snapshot) bool { return s.V == 1 })
	if first.Machines[0].Status != "connecting" {
		t.Fatalf("first snapshot machine status = %q, want connecting", first.Machines[0].Status)
	}
	for i := 1; i <= 5; i++ {
		want := fmt.Sprintf("a%d", i)
		s, _ := r.waitFor(2*time.Second, "snapshot for "+want, func(s snapshot) bool {
			return s.Machines[0].Status == "ok"
		})
		if len(s.Machines[0].Agents) != 1 || s.Machines[0].Agents[0].ID != want {
			t.Fatalf("snapshot %d machine = %+v, want agent %s", i, s.Machines[0], want)
		}
	}
}

func TestWatchGoneAgentHasNoSinceAndFollowsLiveSiblings(t *testing.T) {
	parent := agents.Agent{
		ID: "parent", Address: "recado://local/parent", Name: "parent",
		Harness: "claude", PID: 1, Live: true, State: "busy", CWD: "/home/me/p",
		StateTS: "2026-08-01T10:00:00.000Z",
	}
	liveChild := agents.Agent{
		ID: "live", Address: "recado://local/live", Name: "live",
		Harness: "pi", Model: "openai/gpt-5", PID: 2, Live: true, State: "busy",
		CWD: "/home/me/z-live", LaunchedBy: "recado://local/parent",
		StateTS: "2026-08-01T10:01:00.000Z",
	}
	gone := agents.Agent{
		ID: "gone", Address: "recado://local/gone", Name: "gone",
		Harness: "claude", Model: "claude-x", PID: 3, Live: false,
		State: "busy", StateTS: "", CWD: "/home/me/a-gone",
		LaunchedBy: "recado://local/parent",
		Started:    "2026-08-01T09:00:00.000Z",
	}
	var askedGone atomic.Bool
	source := func(withGone bool) ([]agents.Agent, []error, error) {
		if withGone {
			askedGone.Store(true)
			return []agents.Agent{parent, liveChild, gone}, nil, nil
		}
		return []agents.Agent{parent, liveChild}, nil, nil
	}
	records := func() ([]LaunchRecord, error) {
		rec := goneRecord("local", "gone", "/home/me/a-gone")
		rec.Caller = "recado://local/parent"
		return []LaunchRecord{rec}, nil
	}
	m := watchModel(source, records)
	r := startWatch(t, m, strings.NewReader(""), WatchOptions{
		LocalInterval: 10 * time.Millisecond, Heartbeat: 5 * time.Second,
	})
	s, raw := r.waitFor(2*time.Second, "gone row", func(s snapshot) bool {
		for _, a := range s.Machines[0].Agents {
			if a.ID == "gone" {
				return true
			}
		}
		return false
	})
	if !askedGone.Load() {
		t.Error("source was never asked for gone agents")
	}
	if len(s.Machines[0].Agents) != 3 {
		t.Fatalf("agents = %+v, want parent, live and gone", s.Machines[0].Agents)
	}
	ids := []string{s.Machines[0].Agents[0].ID, s.Machines[0].Agents[1].ID, s.Machines[0].Agents[2].ID}
	wantOrder := []string{"parent", "live", "gone"}
	for i := range wantOrder {
		if ids[i] != wantOrder[i] {
			t.Errorf("order = %v, want %v", ids, wantOrder)
			break
		}
	}
	g := findSnapshotAgent(t, s, "gone")
	if g.State != "gone" || g.Depth != 1 || g.Dir != "~/a-gone" ||
		g.Name != "gone" || g.Harness != "claude" || g.Model != "claude-x" || g.Since != "" || g.Waiting {
		t.Errorf("gone agent = %+v", g)
	}
	rawGone := rawAgent(t, raw, "gone")
	for _, key := range []string{"since", "waiting"} {
		if _, ok := rawGone[key]; ok {
			t.Errorf("gone agent has %s: %v", key, rawGone)
		}
	}
}

func TestWatchUnknownAgentWhileMachineConnectsThenUnreachable(t *testing.T) {
	mgr := agents.Agent{
		ID: "mgr", Address: "recado://local/mgr", Name: "manager",
		Harness: "claude", PID: 1, Live: true, State: "idle", CWD: "/home/me/work",
		StateTS: "2026-08-01T10:00:00.000Z",
	}
	record1 := LaunchRecord{Host: "pi", Name: "ghost", Caller: "recado://local/mgr", CWD: "/srv/ghost"}
	record2 := LaunchRecord{Host: "pi", Name: "lost", Caller: "recado://local/nobody", CWD: "/srv/lost"}
	records := func() ([]LaunchRecord, error) { return []LaunchRecord{record1, record2}, nil }
	release := make(chan struct{})
	piSource := func(bool) ([]agents.Agent, []error, error) {
		<-release
		return nil, nil, errors.New("no answer\nin 10s")
	}
	m := watchModel(fixedSource([]agents.Agent{mgr}, nil), records,
		Remote{Machine: "pi", Source: piSource})
	r := startWatch(t, m, strings.NewReader(""), WatchOptions{
		LocalInterval: 5 * time.Second, RemoteInterval: 5 * time.Second, Heartbeat: 5 * time.Second,
	})
	s, raw := r.waitFor(2*time.Second, "unknown rows while connecting", func(s snapshot) bool {
		if len(s.Machines) != 2 || s.Machines[1].Status != "connecting" {
			return false
		}
		for _, a := range s.Machines[1].Agents {
			if a.ID == "lost" {
				return true
			}
		}
		return false
	})
	pi := s.Machines[1]
	if pi.Name != "pi" || pi.AsOf != "" || pi.Error != "" || pi.Status != "connecting" || len(pi.Agents) != 1 {
		t.Errorf("connecting machine = %+v, want only lost unknown and no as_of", pi)
	}
	lost := pi.Agents[0]
	if lost.ID != "lost" || lost.Address != "recado://pi/lost" || lost.Depth != 0 ||
		lost.State != "unknown" || !lost.Subagent || lost.Dir != "/srv/lost" ||
		lost.Name != "" || lost.Harness != "" || lost.Model != "" || lost.Since != "" || lost.Waiting || lost.Machine != "" {
		t.Errorf("lost = %+v, want orphan unknown", lost)
	}
	rawLost := rawAgent(t, raw, "lost")
	wantLostKeys := map[string]bool{"id": true, "address": true, "depth": true, "state": true, "dir": true, "subagent": true}
	if len(rawLost) != len(wantLostKeys) {
		t.Errorf("raw lost keys = %v, want only %v", rawLost, wantLostKeys)
	}
	for k := range rawLost {
		if !wantLostKeys[k] {
			t.Errorf("unknown agent has field %q", k)
		}
	}

	ghost := findSnapshotAgent(t, s, "ghost")
	if ghost.Address != "recado://pi/ghost" || ghost.Depth != 1 || ghost.Machine != "pi" ||
		ghost.State != "unknown" || ghost.Dir != "/srv/ghost" || ghost.Subagent ||
		ghost.Name != "" || ghost.Harness != "" || ghost.Model != "" || ghost.Since != "" || ghost.Waiting {
		t.Errorf("ghost = %+v, want unknown nested under local manager with machine pi", ghost)
	}
	if rawGhost := rawAgent(t, raw, "ghost"); len(rawGhost) != 6 {
		t.Errorf("raw ghost = %v, want only id, address, depth, state, dir and machine", rawGhost)
	}

	close(release)
	u, _ := r.waitFor(2*time.Second, "unreachable machine", func(s snapshot) bool {
		return s.Machines[1].Status == "unreachable"
	})
	pi = u.Machines[1]
	if pi.Error != "no answer in 10s" || pi.AsOf != "" || len(pi.Agents) != 1 || pi.Agents[0].ID != "lost" {
		t.Errorf("unreachable machine = %+v, want error, no as_of and its unknown row", pi)
	}
}

func TestWatchUnreachableKeepsLastAgentsAndAsOf(t *testing.T) {
	far := agents.Agent{
		ID: "far", Address: "recado://pi/far", Name: "far",
		Harness: "opencode", Model: "provider/model", PID: 9, Live: true, State: "idle",
		CWD: "/srv/far", StateTS: "2026-08-01T10:00:00.000Z",
	}
	var calls atomic.Int32
	piSource := func(bool) ([]agents.Agent, []error, error) {
		if calls.Add(1) == 1 {
			return []agents.Agent{far}, nil, nil
		}
		return nil, nil, errors.New("no route")
	}
	m := watchModel(fixedSource(nil, nil), nil, Remote{Machine: "pi", Source: piSource})
	r := startWatch(t, m, strings.NewReader(""), WatchOptions{
		LocalInterval: 5 * time.Second, RemoteInterval: 10 * time.Millisecond,
		RetryInterval: 10 * time.Millisecond, Heartbeat: 5 * time.Second,
	})
	ok, _ := r.waitFor(2*time.Second, "pi ok", func(s snapshot) bool { return s.Machines[1].Status == "ok" })
	pi := ok.Machines[1]
	if pi.AsOf == "" || len(pi.Agents) != 1 || pi.Agents[0].ID != "far" || pi.Agents[0].Dir != "/srv/far" {
		t.Fatalf("ok machine = %+v, want far with as_of and absolute dir", pi)
	}
	if pi.Agents[0].Harness != "opencode" || pi.Agents[0].Model != "provider/model" {
		t.Errorf("far = %+v, want raw harness and model", pi.Agents[0])
	}
	bad, _ := r.waitFor(2*time.Second, "pi unreachable", func(s snapshot) bool {
		return s.Machines[1].Status == "unreachable"
	})
	pi = bad.Machines[1]
	if pi.Error != "no route" || pi.AsOf != ok.Machines[1].AsOf ||
		len(pi.Agents) != 1 || pi.Agents[0].ID != "far" {
		t.Errorf("unreachable machine = %+v, want last agents and as_of %q", pi, ok.Machines[1].AsOf)
	}
}

func TestWatchPrintsNothingForSameSnapshotButHeartbeats(t *testing.T) {
	var reads atomic.Int32
	source := func(bool) ([]agents.Agent, []error, error) {
		reads.Add(1)
		a := liveAgent("one", "/home/me/one", "busy", 2)
		return []agents.Agent{a}, nil, nil
	}
	m := watchModel(source, nil)
	r := startWatch(t, m, strings.NewReader(""), WatchOptions{
		LocalInterval: 10 * time.Millisecond, Heartbeat: 250 * time.Millisecond,
	})
	r.waitFor(time.Second, "local snapshot", func(s snapshot) bool { return s.Machines[0].Status == "ok" })
	r.expectNoLine(60 * time.Millisecond)
	if reads.Load() < 2 {
		t.Fatalf("local reads = %d, want the same snapshot read more than once", reads.Load())
	}
	hb, _ := r.waitFor(time.Second, "heartbeat snapshot", func(s snapshot) bool {
		return s.Machines[0].Status == "ok" && len(s.Machines[0].Agents) == 1
	})
	if hb.Machines[0].AsOf == "" {
		t.Error("heartbeat snapshot has no as_of")
	}
}

func TestWatchInvalidStdinWarnsAndEOFKeepsRunning(t *testing.T) {
	var reads atomic.Int32
	source := func(bool) ([]agents.Agent, []error, error) {
		reads.Add(1)
		return []agents.Agent{liveAgent("one", "/home/me/one", "busy", 1)}, nil, nil
	}
	m := watchModel(source, nil)
	r := startWatch(t, m, strings.NewReader("bogus line\nremote nope\n"), WatchOptions{
		LocalInterval: 10 * time.Millisecond, Heartbeat: 5 * time.Second,
	})
	waitUntil(t, 2*time.Second, "stdin warnings", func() bool {
		return strings.Count(r.errOut.String(), "warning:") == 2
	})
	warnings := r.errOut.String()
	for _, want := range []string{"bogus line", "remote nope", "want \"remote SECONDS\""} {
		if !strings.Contains(warnings, want) {
			t.Errorf("stderr = %q, want it to name %q", warnings, want)
		}
	}
	waitUntil(t, 2*time.Second, "reads after EOF", func() bool { return reads.Load() >= 2 })
	if err := r.stop(); err != nil {
		t.Errorf("Watch after stdin EOF: %v", err)
	}
	if got := strings.Count(r.errOut.String(), "warning:"); got != 2 {
		t.Errorf("warnings = %d, want 2; stderr = %q", got, r.errOut.String())
	}
}

func TestWatchRemoteStdinLineReadsAtOnceWhenOld(t *testing.T) {
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := now
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		clock = clock.Add(d)
		clockMu.Unlock()
	}
	pi := agents.Agent{
		ID: "far", Address: "recado://pi/far", Name: "far",
		Harness: "pi", PID: 1, Live: true, State: "busy", CWD: "/srv/far",
		StateTS: "2026-08-01T10:00:00.000Z",
	}
	reads := make(chan int, 16)
	var calls atomic.Int32
	piSource := func(bool) ([]agents.Agent, []error, error) {
		n := int(calls.Add(1))
		reads <- n
		return []agents.Agent{pi}, nil, nil
	}
	pr, pw := io.Pipe()
	defer pw.Close()
	m := watchModel(fixedSource(nil, nil), nil, Remote{Machine: "pi", Source: piSource})
	m.now = getNow
	r := startWatch(t, m, pr, WatchOptions{
		LocalInterval: 5 * time.Second, RemoteInterval: 5 * time.Second, Heartbeat: 5 * time.Second,
	})
	select {
	case n := <-reads:
		if n != 1 {
			t.Fatalf("first remote read = %d, want 1", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first remote read")
	}
	r.waitFor(2*time.Second, "pi ok", func(s snapshot) bool { return s.Machines[1].Status == "ok" })

	advance(10 * time.Second)
	if _, err := io.WriteString(pw, "remote 1\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-reads:
		if n != 2 {
			t.Fatalf("immediate remote read = %d, want 2", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("remote 1 did not read the machine whose last read was older than 1s")
	}
	// Its next read now follows the new 1s interval, not the old 5s one.
	select {
	case n := <-reads:
		if n != 3 {
			t.Fatalf("next remote read = %d, want 3", n)
		}
	case <-time.After(2500 * time.Millisecond):
		t.Fatal("remote 1 did not shorten the next read interval to 1s")
	}
	if err := r.stop(); err != nil {
		t.Errorf("Watch: %v", err)
	}
}

func TestWatchStopsPromptlyWhileWriteIsBlocked(t *testing.T) {
	out := newGatedWriter()
	releaseOnce := sync.Once{}
	release := func() { releaseOnce.Do(func() { close(out.release) }) }
	t.Cleanup(release)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	stopped := make(chan struct{})
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(stopped) }) }
	m := watchModel(fixedSource([]agents.Agent{liveAgent("one", "/home/me/one", "busy", 1)}, nil), nil)
	done := make(chan error, 1)
	go func() {
		done <- Watch(ctx, m, strings.NewReader(""), out, io.Discard, WatchOptions{
			LocalInterval: time.Hour, RemoteInterval: time.Hour, RetryInterval: time.Hour, Heartbeat: time.Hour, Stop: stop,
		})
	}()
	select {
	case <-out.started:
	case <-time.After(2 * time.Second):
		t.Fatal("Watch never wrote its first snapshot")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Watch: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Watch did not return while a write was blocked")
	}
	select {
	case <-stopped:
	default:
		t.Error("Watch returned without stopping its sources")
	}
}

func TestWatchKeepsOnlyLatestSnapshotWhileWriteIsBlocked(t *testing.T) {
	var calls atomic.Int32
	source := func(bool) ([]agents.Agent, []error, error) {
		n := int(calls.Add(1))
		if n > 4 {
			n = 4
		}
		return []agents.Agent{liveAgent(fmt.Sprintf("a%d", n), "/home/me/a", "busy", 1)}, nil, nil
	}
	out := newGatedWriter()
	releaseOnce := sync.Once{}
	release := func() { releaseOnce.Do(func() { close(out.release) }) }
	t.Cleanup(release)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m := watchModel(source, nil)
	done := make(chan error, 1)
	go func() {
		done <- Watch(ctx, m, strings.NewReader(""), out, io.Discard, WatchOptions{
			LocalInterval: 5 * time.Millisecond, Heartbeat: time.Hour,
		})
	}()
	select {
	case <-out.started:
	case <-time.After(2 * time.Second):
		t.Fatal("Watch never wrote its first snapshot")
	}
	waitUntil(t, 2*time.Second, "leaves to change while the write is blocked", func() bool {
		return calls.Load() >= 5
	})
	release()
	waitUntil(t, 2*time.Second, "latest snapshot after the blocked write", func() bool {
		return len(out.written()) >= 2
	})
	lines := out.written()
	if len(lines) != 2 {
		t.Fatalf("wrote %d snapshots while blocked, want the first and the latest only: %q", len(lines), lines)
	}
	s, _ := decodeSnapshotLine(t, lines[1])
	if len(s.Machines) != 1 || len(s.Machines[0].Agents) != 1 || s.Machines[0].Agents[0].ID != "a4" {
		t.Fatalf("snapshot after blocked write = %+v, want latest agent a4", s)
	}
	select {
	case <-done:
		t.Fatal("Watch stopped on its own")
	default:
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Watch: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not stop")
	}
}

func TestSetRemoteIntervalWaitsForFreshMachineThenReadsWhenStale(t *testing.T) {
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	m := watchModel(fixedSource(nil, nil), nil, Remote{Machine: "pi", Source: fixedSource(nil, nil)})
	m.now = func() time.Time { return now }
	v := m.machines[1]
	v.loaded = true
	v.readAt = now.Add(-2 * time.Second)
	var delays []time.Duration
	m.tick = func(d time.Duration, _ func(time.Time) tea.Msg) tea.Cmd {
		delays = append(delays, d)
		return func() tea.Msg { return nil }
	}
	cmds := m.setRemoteInterval(10 * time.Second)
	if len(cmds) != 1 || len(delays) != 1 || delays[0] != 8*time.Second {
		t.Fatalf("fresh machine: cmds=%d delays=%v, want one tick in 8s and no immediate read", len(cmds), delays)
	}

	delays = nil
	v.readAt = now.Add(-10 * time.Second)
	cmds = m.setRemoteInterval(10 * time.Second)
	if len(cmds) != 1 || len(delays) != 0 {
		t.Fatalf("stale machine: cmds=%d delays=%v, want an immediate read and no new tick", len(cmds), delays)
	}
	if msg := cmds[0](); !isLoadMsg(msg) {
		t.Fatalf("stale machine command returned %T, want loadMsg", msg)
	}
}

func isLoadMsg(msg tea.Msg) bool {
	_, ok := msg.(loadMsg)
	return ok
}

func TestWatchFailingMachineKeepsRetryInterval(t *testing.T) {
	reads := make(chan int, 8)
	var calls atomic.Int32
	piSource := func(bool) ([]agents.Agent, []error, error) {
		n := int(calls.Add(1))
		reads <- n
		if n == 1 {
			return nil, nil, errors.New("no route")
		}
		return nil, nil, nil
	}
	m := watchModel(fixedSource(nil, nil), nil, Remote{Machine: "pi", Source: piSource})
	startWatch(t, m, strings.NewReader(""), WatchOptions{
		LocalInterval: 5 * time.Second, RemoteInterval: 10 * time.Millisecond,
		RetryInterval: 150 * time.Millisecond, Heartbeat: 5 * time.Second,
	})
	select {
	case <-reads:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for first remote read")
	}
	select {
	case n := <-reads:
		t.Fatalf("remote retry read %d happened before the retry interval", n)
	case <-time.After(60 * time.Millisecond):
	}
	select {
	case n := <-reads:
		if n != 2 {
			t.Fatalf("retry read = %d, want 2", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("failing machine was not retried after the retry interval")
	}
}

func TestWatchDamagedRegistryWarnsOnceEach(t *testing.T) {
	var calls atomic.Int32
	source := func(bool) ([]agents.Agent, []error, error) {
		calls.Add(1)
		return nil, []error{errors.New("agents/bad.json: broken"), errors.New("agents/worse.json: broken")}, nil
	}
	m := watchModel(source, nil)
	r := startWatch(t, m, strings.NewReader(""), WatchOptions{
		LocalInterval: 10 * time.Millisecond, Heartbeat: 5 * time.Second,
	})
	waitUntil(t, 2*time.Second, "damage warnings", func() bool {
		return strings.Contains(r.errOut.String(), "bad.json") && strings.Contains(r.errOut.String(), "worse.json")
	})
	waitUntil(t, 2*time.Second, "several local reads", func() bool { return calls.Load() >= 3 })
	if err := r.stop(); err != nil {
		t.Errorf("Watch: %v", err)
	}
	got := r.errOut.String()
	for _, name := range []string{"agents/bad.json: broken", "agents/worse.json: broken"} {
		if n := strings.Count(got, name); n != 1 {
			t.Errorf("stderr names %q %d times, want once:\n%s", name, n, got)
		}
	}
}

func TestWatchDefaultsAndTuiKeepsItsRemoteInterval(t *testing.T) {
	opts := WatchOptions{}.withDefaults()
	if opts.LocalInterval != refreshInterval || opts.RemoteInterval != time.Minute ||
		opts.RetryInterval != retryInterval || opts.Heartbeat != time.Minute {
		t.Errorf("watch defaults = %+v, want local 2s, remote 1m, retry 1m, heartbeat 1m", opts)
	}
	m := testModel(fixedSource(nil, nil), Remote{Machine: "pi", Source: fixedSource(nil, nil)})
	if got := m.machines[1].interval(); got != 10*time.Second {
		t.Errorf("tui remote interval = %s, want 10s", got)
	}
}

func TestWatchWriteErrorIsQuiet(t *testing.T) {
	m := watchModel(fixedSource(nil, nil), nil)
	out := &failingWriter{}
	errOut := &lockedBuffer{}
	if err := Watch(context.Background(), m, strings.NewReader(""), out, errOut, WatchOptions{}); err != nil {
		t.Errorf("Watch with closed stdout = %v, want nil", err)
	}
	if errOut.String() != "" {
		t.Errorf("stderr = %q, want quiet", errOut.String())
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestWatchTreeMatchesTuiModel(t *testing.T) {
	local := []agents.Agent{
		{
			ID: "mgr", Address: "recado://local/mgr", Name: "mgr",
			Harness: "claude", PID: 1, Live: true, State: "idle", CWD: "/home/me/work",
			StateTS: "2026-08-01T10:00:00.000Z",
		},
		{
			ID: "busy-a", Address: "recado://local/busy-a", Name: "busy-a",
			Harness: "claude", PID: 2, Live: true, State: "busy", CWD: "/home/me/a",
			StateTS: "2026-08-01T10:01:00.000Z",
		},
		{
			ID: "ask", Address: "recado://local/ask", Name: "ask",
			Harness: "claude", PID: 3, Live: true, State: "asking", CWD: "/home/me/ask",
			StateTS: "2026-08-01T10:02:00.000Z",
		},
		{
			ID: "orphan", Address: "recado://local/orphan", Name: "orphan",
			Harness: "pi", PID: 4, Live: true, State: "busy", CWD: "/home/me/orphan",
			LaunchedBy: "recado://local/nobody", StateTS: "2026-08-01T10:03:00.000Z",
		},
	}
	remote := []agents.Agent{
		{
			ID: "cross", Address: "recado://pi/cross", Name: "cross",
			Harness: "claude", PID: 5, Live: true, State: "busy", CWD: "/srv/cross",
			LaunchedBy: "recado://local/mgr", StateTS: "2026-08-01T10:04:00.000Z",
		},
		{
			ID: "pi-idle", Address: "recado://pi/pi-idle", Name: "pi-idle",
			Harness: "pi", PID: 6, Live: true, State: "idle", CWD: "/srv/pi-idle",
			StateTS: "2026-08-01T10:05:00.000Z",
		},
	}
	localSource := fixedSource(local, nil)
	piSource := fixedSource(remote, nil)

	tuiModel := testModel(localSource, Remote{Machine: "pi", Source: piSource})
	var drive func(tea.Cmd)
	drive = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				drive(c)
			}
			return
		}
		if msg == nil {
			return
		}
		_, next := tuiModel.Update(msg)
		drive(next)
	}
	tuiModel.tick = func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }
	tuiModel.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	drive(tuiModel.Init())

	streamModel := watchModel(localSource, nil, Remote{Machine: "pi", Source: piSource})
	streamModel.now = func() time.Time { return testNow }
	r := startWatch(t, streamModel, strings.NewReader(""), WatchOptions{
		LocalInterval: 5 * time.Second, RemoteInterval: 5 * time.Second, Heartbeat: 5 * time.Second,
	})
	snap, _ := r.waitFor(2*time.Second, "both machines read", func(s snapshot) bool {
		return len(s.Machines) == 2 && s.Machines[0].Status == "ok" && s.Machines[1].Status == "ok"
	})
	var streamRows []snapshotAgent
	for _, m := range snap.Machines {
		streamRows = append(streamRows, m.Agents...)
	}
	if len(streamRows) != len(tuiModel.rows) {
		t.Fatalf("stream has %d rows, tui has %d\nstream=%+v\ntui=%+v", len(streamRows), len(tuiModel.rows), streamRows, tuiModel.rows)
	}
	cross := findSnapshotAgent(t, snap, "cross")
	if cross.Machine != "pi" || cross.Dir != "/srv/cross" || cross.Depth != 1 {
		t.Errorf("cross-machine subagent = %+v, want under local manager, on pi, absolute dir", cross)
	}
	orphan := findSnapshotAgent(t, snap, "orphan")
	if !orphan.Subagent || orphan.Depth != 0 {
		t.Errorf("orphan subagent = %+v, want top-level subagent", orphan)
	}
	for i, sr := range streamRows {
		tr := tuiModel.rows[i]
		if sr.ID != tr.ID || sr.Depth != tr.Depth || sr.Waiting != tr.Waiting {
			t.Errorf("row %d: stream=(%s depth %d waiting %v) tui=(%s depth %d waiting %v)",
				i, sr.ID, sr.Depth, sr.Waiting, tr.ID, tr.Depth, tr.Waiting)
		}
	}
}

func TestParseRemoteLine(t *testing.T) {
	for _, tc := range []struct {
		line string
		want time.Duration
		ok   bool
	}{
		{"remote 10", 10 * time.Second, true},
		{"remote 60", time.Minute, true},
		{"  remote   5  ", 5 * time.Second, true},
		{"remote 0", 0, false},
		{"remote -1", 0, false},
		{"remote nope", 0, false},
		{"remote", 0, false},
		{"local 10", 0, false},
		{"remote 1 2", 0, false},
		{"", 0, false},
	} {
		got, ok := parseRemoteLine(tc.line)
		if ok != tc.ok || got != tc.want {
			t.Errorf("parseRemoteLine(%q) = %s, %v; want %s, %v", tc.line, got, ok, tc.want, tc.ok)
		}
	}
}
