package tui

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

const (
	watchRemoteInterval = time.Minute
	watchHeartbeat      = time.Minute
)

// WatchOptions tunes a Watch stream. Zero fields use the product defaults;
// tests shorten them.
type WatchOptions struct {
	LocalInterval  time.Duration
	RemoteInterval time.Duration
	RetryInterval  time.Duration
	Heartbeat      time.Duration
	// Stop cancels the context the sources read with, so no read or ssh child
	// outlives the stream.
	Stop context.CancelFunc
}

func (o WatchOptions) withDefaults() WatchOptions {
	if o.LocalInterval <= 0 {
		o.LocalInterval = refreshInterval
	}
	if o.RemoteInterval <= 0 {
		o.RemoteInterval = watchRemoteInterval
	}
	if o.RetryInterval <= 0 {
		o.RetryInterval = retryInterval
	}
	if o.Heartbeat <= 0 {
		o.Heartbeat = watchHeartbeat
	}
	return o
}

type snapshot struct {
	V        int               `json:"v"`
	Waiting  int               `json:"waiting"`
	Asking   int               `json:"asking"`
	Machines []snapshotMachine `json:"machines"`
}

type snapshotMachine struct {
	Name   string          `json:"name"`
	Status string          `json:"status"`
	Error  string          `json:"error,omitempty"`
	AsOf   string          `json:"as_of,omitempty"`
	Agents []snapshotAgent `json:"agents"`
}

type snapshotAgent struct {
	ID       string `json:"id"`
	Address  string `json:"address"`
	Upstream string `json:"upstream,omitempty"`
	Name     string `json:"name,omitempty"`
	Depth    int    `json:"depth"`
	State    string `json:"state,omitempty"`
	Waiting  bool   `json:"waiting,omitempty"`
	Subagent bool   `json:"subagent,omitempty"`
	Machine  string `json:"machine,omitempty"`
	Dir      string `json:"dir,omitempty"`
	Harness  string `json:"harness,omitempty"`
	Model    string `json:"model,omitempty"`
	Since    string `json:"since,omitempty"`
}

// snapshot is the JSON object Watch prints for the model's current rows.
func (m *Model) snapshot() snapshot {
	s := snapshot{V: 1, Machines: make([]snapshotMachine, 0, len(m.machines))}
	s.Waiting = WaitingCount(m.rows)
	for _, r := range m.rows {
		if r.Waiting && r.RawState == "asking" {
			s.Asking++
		}
	}
	selfID := m.currentSelfID()
	for i, v := range m.machines {
		sm := snapshotMachine{Name: v.name, Agents: make([]snapshotAgent, 0)}
		switch {
		case v.err != nil:
			sm.Status = "unreachable"
			sm.Error = printable(v.err.Error())
		case !v.loaded:
			sm.Status = "connecting"
		default:
			sm.Status = "ok"
		}
		if !v.readAt.IsZero() {
			sm.AsOf = envelope.FormatTime(v.readAt)
		}
		for _, r := range m.rows {
			if r.Group == i {
				sa := agentSnapshot(r)
				if selfID != "" && ownMachine(v.name, r) == addr.LocalMachine {
					sa.Upstream = addr.Address{Machine: selfID, Agent: r.ID, Upstream: true}.String()
				}
				sm.Agents = append(sm.Agents, sa)
			}
		}
		s.Machines = append(s.Machines, sm)
	}
	return s
}

// ownMachine is the Machine an agent runs on: its group's unless nesting puts
// it under another Machine.
func ownMachine(group string, r Row) string {
	if r.Machine != "" {
		return r.Machine
	}
	return group
}

func agentSnapshot(r Row) snapshotAgent {
	a := snapshotAgent{
		ID: r.ID, Address: r.Address, Depth: r.Depth, State: r.RawState,
		Waiting: r.Waiting, Subagent: r.Subagent, Machine: r.Machine,
	}
	if r.Dir != "-" {
		a.Dir = r.Dir
	}
	if r.RawState != "unknown" {
		a.Name = r.Name
		a.Harness = r.RawHarness
		a.Model = r.RawModel
		a.Since = r.Since
	}
	return a
}

func sameSnapshot(a, b snapshot) bool {
	if a.V != b.V || a.Waiting != b.Waiting || a.Asking != b.Asking || len(a.Machines) != len(b.Machines) {
		return false
	}
	for i := range a.Machines {
		am, bm := a.Machines[i], b.Machines[i]
		am.AsOf, bm.AsOf = "", ""
		if !reflect.DeepEqual(am, bm) {
			return false
		}
	}
	return true
}

// Watch drives m as a JSON Lines stream: one snapshot at the start, one after
// every update that changes it apart from as_of, and one at least every
// Heartbeat. It reads lines from in to change the remote read interval and
// stops quietly when out fails or ctx ends.
func Watch(ctx context.Context, m *Model, in io.Reader, out, errOut io.Writer, opts WatchOptions) error {
	opts = opts.withDefaults()
	if errOut == nil {
		errOut = io.Discard
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := func() {
		cancel()
		if opts.Stop != nil {
			opts.Stop()
		}
	}
	for _, v := range m.machines {
		v.localEvery = opts.LocalInterval
		v.remoteEvery = opts.RemoteInterval
		v.retryEvery = opts.RetryInterval
	}
	m.tick = func(d time.Duration, fn func(time.Time) tea.Msg) tea.Cmd {
		timer := time.NewTimer(d)
		return func() tea.Msg {
			defer timer.Stop()
			select {
			case ts := <-timer.C:
				if runCtx.Err() != nil {
					return nil
				}
				return fn(ts)
			case <-runCtx.Done():
				return nil
			}
		}
	}

	var wg sync.WaitGroup
	msgs := make(chan tea.Msg)
	var runCmd func(tea.Cmd)
	runCmd = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			msg := cmd()
			if msg == nil {
				return
			}
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, c := range batch {
					runCmd(c)
				}
				return
			}
			select {
			case msgs <- msg:
			case <-runCtx.Done():
			}
		}()
	}
	finish := func() error {
		stop()
		wg.Wait()
		return nil
	}

	lines := make(chan string)
	if in != nil {
		go func() {
			r := bufio.NewReader(in)
			for {
				line, err := r.ReadString('\n')
				if line != "" || err == nil {
					line = strings.TrimSuffix(line, "\n")
					line = strings.TrimSuffix(line, "\r")
					select {
					case lines <- line:
					case <-runCtx.Done():
						return
					}
				}
				if err != nil {
					return
				}
			}
		}()
	}

	warn := func(format string, args ...any) {
		_, _ = fmt.Fprintf(errOut, format, args...)
	}
	warned := make(map[string]bool)

	var (
		writeMu    sync.Mutex
		pending    []byte
		hasPending bool
		writing    bool
		startCh    chan struct{}
		writeWake  = make(chan struct{}, 1)
		writeErrCh = make(chan struct{}, 1)
		writerDone = make(chan struct{})
	)
	// One goroutine owns out so a blocked write cannot stall the select loop.
	// When no write is under way, write waits until the writer has started one,
	// so the start snapshot leads and a later one cannot replace it before it
	// is written. Once out.Write is in progress, newer snapshots replace the
	// single pending slot and the latest follows when the write goes through.
	go func() {
		defer close(writerDone)
		for {
			select {
			case <-runCtx.Done():
				return
			case <-writeWake:
			}
			for {
				select {
				case <-runCtx.Done():
					return
				default:
				}
				writeMu.Lock()
				if !hasPending {
					writeMu.Unlock()
					break
				}
				data := pending
				pending = nil
				hasPending = false
				writing = true
				start := startCh
				startCh = nil
				if start != nil {
					close(start)
				}
				writeMu.Unlock()
				_, err := out.Write(data)
				writeMu.Lock()
				writing = false
				writeMu.Unlock()
				if err != nil {
					select {
					case writeErrCh <- struct{}{}:
					case <-runCtx.Done():
					}
					return
				}
			}
		}
	}()
	write := func(s snapshot) bool {
		data, err := json.Marshal(s)
		if err != nil {
			return false
		}
		data = append(data, '\n')
		writeMu.Lock()
		pending = data
		hasPending = true
		if writing {
			writeMu.Unlock()
			select {
			case writeWake <- struct{}{}:
			default:
			}
			return true
		}
		start := make(chan struct{})
		startCh = start
		writeMu.Unlock()
		select {
		case writeWake <- struct{}{}:
		default:
		}
		select {
		case <-start:
			return true
		case <-runCtx.Done():
			return false
		case <-writerDone:
			return false
		}
	}

	last := m.snapshot()
	if !write(last) {
		return finish()
	}
	heartbeat := time.NewTimer(opts.Heartbeat)
	defer heartbeat.Stop()
	resetHeartbeat := func() {
		if !heartbeat.Stop() {
			select {
			case <-heartbeat.C:
			default:
			}
		}
		heartbeat.Reset(opts.Heartbeat)
	}
	runCmd(m.Init())

	for {
		select {
		case <-ctx.Done():
			return finish()
		case <-writeErrCh:
			return finish()
		case line := <-lines:
			every, ok := parseRemoteLine(line)
			if !ok {
				warn("warning: ignoring stdin line %q: want \"remote SECONDS\"\n", line)
				continue
			}
			for _, cmd := range m.setRemoteInterval(every) {
				runCmd(cmd)
			}
		case msg := <-msgs:
			if lm, ok := msg.(loadMsg); ok {
				for _, damaged := range lm.damaged {
					text := damaged.Error()
					if !warned[text] {
						warned[text] = true
						warn("warning: agent not listed: %s\n", printable(text))
					}
				}
			}
			_, cmd := m.Update(msg)
			runCmd(cmd)
			cur := m.snapshot()
			if sameSnapshot(last, cur) {
				continue
			}
			if !write(cur) {
				return finish()
			}
			last = cur
			resetHeartbeat()
		case <-heartbeat.C:
			cur := m.snapshot()
			if !write(cur) {
				return finish()
			}
			last = cur
			resetHeartbeat()
		}
	}
}

func parseRemoteLine(line string) (time.Duration, bool) {
	fields := strings.Fields(line)
	if len(fields) != 2 || fields[0] != "remote" {
		return 0, false
	}
	n, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || n <= 0 || n > 1<<40 {
		return 0, false
	}
	return time.Duration(n) * time.Second, true
}

// setRemoteInterval applies a stdin remote interval to every configured
// Machine. It reads one whose last read is already older at once and moves
// the pending tick of the others to count from their last read.
func (m *Model) setRemoteInterval(every time.Duration) []tea.Cmd {
	var cmds []tea.Cmd
	now := m.now()
	for i := 1; i < len(m.machines); i++ {
		v := m.machines[i]
		v.remoteEvery = every
		switch {
		case v.refreshing:
			// Its result schedules the next tick at the new interval.
		case v.err != nil:
			// A failing Machine keeps its retry interval and timer.
		case !v.loaded:
			cmds = append(cmds, m.load(i))
		default:
			age := now.Sub(v.readAt)
			if age >= every {
				cmds = append(cmds, m.load(i))
			} else {
				cmds = append(cmds, m.scheduleTickAfter(i, every-age))
			}
		}
	}
	return cmds
}
