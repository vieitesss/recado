// Package tui shows the live agents of this Machine and of the configured ones
// in a terminal view or a JSON Lines stream.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/envelope"
)

// Source reads one listing for the view. withGone also lists registered agents
// whose session has ended.
type Source func(withGone bool) (list []agents.Agent, damaged []error, err error)

// LaunchRecord is the launch fact the rows and detail view show for a Subagent.
type LaunchRecord struct {
	Host       string
	Name       string
	Stage      string
	Axis       string
	Item       string
	Caller     string
	CWD        string
	Report     string
	LaunchTime time.Time
}

// RecordSource reads this Machine's launch records.
type RecordSource func() ([]LaunchRecord, error)

// HeldSource counts the messages waiting on this Machine for other ones, by
// their names here.
type HeldSource func() (map[string]int, error)

// Jump shows the agent at address in the owner's Rex app, as recado focus does.
type Jump func(address string) error

// CopyResult says how a copy reaches the clipboard: OSC52 asks the view to send
// it through Bubble Tea's clipboard command, while Wait, when non-nil, reports
// a failure of a native clipboard command after it started.
type CopyResult struct {
	OSC52 bool
	Wait  func() error
}

// Copy starts copying text to the system clipboard.
type Copy func(text string) (CopyResult, error)

// Upstream returns the upstream address of the agent with id on this Machine.
type Upstream func(id string) (string, error)

// Read lists the local agents, gone ones only when withGone is set, without
// running rex, which the view never shows.
func Read(lister agents.Lister, withGone bool) ([]agents.Agent, []error, error) {
	lister.Rex = func(...string) ([]byte, error) { return nil, errors.New("rex not used by the view") }
	return lister.List(context.Background(), "", withGone)
}

// LocalSource makes a Source that reads the local listing through lister.
func LocalSource(lister agents.Lister) Source {
	return func(withGone bool) ([]agents.Agent, []error, error) { return Read(lister, withGone) }
}

// Remote is another Machine the view reads.
type Remote struct {
	Machine string
	Source  Source
}

// RemoteSource makes a Source that asks machineName's recado, giving up after
// remoteTimeout or when ctx ends. selfID is this installation's id, which that
// Machine knows this one by.
func RemoteSource(ctx context.Context, lister agents.Lister, machineName, selfID string) Source {
	return func(withGone bool) ([]agents.Agent, []error, error) {
		ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
		defer cancel()
		list, damaged, err := lister.List(ctx, machineName, withGone)
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				err = fmt.Errorf("no answer in %s", remoteTimeout)
			}
			return nil, nil, err
		}
		for i := range list {
			list[i].LaunchedBy = creatorFromHere(list[i].LaunchedBy, machineName, selfID)
			if last := list[i].LastMessage; last != nil {
				last.From = creatorFromHere(last.From, machineName, selfID)
			}
		}
		return list, damaged, nil
	}
}

// creatorFromHere rewrites a creator address recorded on machineName as this
// Machine writes it. One it cannot translate, such as an agent on a third
// Machine, becomes unknownCreator: the agent is still a Subagent.
func creatorFromHere(launchedBy, machineName, selfID string) string {
	if launchedBy == "" {
		return ""
	}
	a, err := addr.Parse(launchedBy)
	switch {
	case err != nil:
		return unknownCreator
	case a.IsLocal():
		return addr.Address{Machine: machineName, Agent: a.Agent}.String()
	case a.Upstream && selfID != "" && a.Machine == selfID:
		return addr.Local(a.Agent).String()
	}
	return unknownCreator
}

// unknownCreator is no valid address, so it never matches a listed agent.
const unknownCreator = "?"

const (
	refreshInterval = 2 * time.Second
	remoteInterval  = 10 * time.Second
	retryInterval   = time.Minute // while a remote Machine fails
	remoteTimeout   = 10 * time.Second

	keysLine       = "↑↓ move  Enter jump  d detail  y copy  Y upstream  r refresh  q/esc/ctrl+c quit"
	detailKeysLine = "Enter jump  y copy  Y upstream  esc back  q/ctrl+c quit"
)

type loadMsg struct {
	machine  int
	withGone bool
	list     []agents.Agent
	damaged  []error
	err      error
	held     map[string]int // on reads of this Machine
}

type recordsMsg struct {
	records []LaunchRecord
	err     error
}

type jumpDoneMsg struct {
	err error
}

type copyDoneMsg struct {
	gen uint64
	err error
}

type tickMsg struct {
	machine int
	gen     uint64
}

// machineView is the last listing of one Machine and its refresh timer. Each
// Machine is read on its own, so a slow one never delays the others.
type machineView struct {
	name        string
	source      Source
	localEvery  time.Duration
	remoteEvery time.Duration
	retryEvery  time.Duration
	loaded      bool // has been read at least once
	refreshing  bool
	tickGen     uint64
	agents      []agents.Agent
	retained    []agents.Agent // live rows kept while a withGone read decides
	shown       []agents.Agent // agents plus the gone and unknown rows from records
	damaged     []error
	records     []LaunchRecord
	recordsErr  error
	err         error     // of the last read
	readAt      time.Time // of the last good read
	held        int       // messages held here for this Machine
}

func (v *machineView) local() bool { return addr.IsLocalMachine(v.name) }

// interval is the wait before the next read.
func (v *machineView) interval() time.Duration {
	switch {
	case v.local():
		return v.localEvery
	case v.err != nil:
		return v.retryEvery
	}
	return v.remoteEvery
}

// heading is the line above the Machine's agents.
func (v *machineView) heading(now time.Time) string {
	if v.local() {
		return v.name
	}
	name := v.name
	if v.held > 0 {
		name = fmt.Sprintf("%s   %d held", name, v.held)
	}
	switch {
	case v.err != nil && v.loaded:
		return fmt.Sprintf("%s   unreachable, as of %s ago: %s", name, formatAge(now, v.readAt, true), printable(v.err.Error()))
	case v.err != nil:
		return fmt.Sprintf("%s   unreachable: %s", name, printable(v.err.Error()))
	case !v.loaded:
		return name + "   connecting"
	}
	return name
}

// Model is the Bubble Tea model of the agent view.
type Model struct {
	now            func() time.Time
	home           string
	records        RecordSource
	recordsReading bool
	tick           func(time.Duration, func(time.Time) tea.Msg) tea.Cmd
	jump           Jump
	jumpRunning    bool
	copy           Copy
	upstream       Upstream
	held           HeldSource
	copyGen        uint64
	notice         string

	width, height int
	machines      []*machineView // this Machine first
	rows          []Row
	selected      int // in rows
	offset        int // in body

	detail        bool
	detailAddress string // the agent the detail view shows
	selfID        string // this installation's id, when already known
	selfIDSource  func() (string, error)
}

// WithSelfID sets this installation's id for the watch stream's upstream
// field. It does not create the id.
func (m *Model) WithSelfID(id string) *Model {
	m.selfID = id
	m.selfIDSource = nil
	return m
}

// WithSelfIDSource reads this installation's id for each snapshot. It never
// creates the id, and a failed or empty read keeps the last id it knew.
func (m *Model) WithSelfIDSource(read func() (string, error)) *Model {
	m.selfIDSource = read
	return m
}

// currentSelfID refreshes this installation's id when its source is set.
func (m *Model) currentSelfID() string {
	if m.selfIDSource != nil {
		if id, err := m.selfIDSource(); err == nil && id != "" {
			m.selfID = id
		}
	}
	return m.selfID
}

// WithClipboard sets how the view copies addresses and finds upstream ones.
func (m *Model) WithClipboard(copy Copy, upstream Upstream) *Model {
	m.copy = copy
	m.upstream = upstream
	return m
}

// WithHeld sets how the view counts held messages. It reads them with each
// listing of this Machine.
func (m *Model) WithHeld(read HeldSource) *Model {
	m.held = read
	return m
}

// New makes a model that reads this Machine through local and its launch
// records through records, that jumps through jump, and reads each of remotes.
// records and jump may be nil.
func New(local Source, records RecordSource, jump Jump, remotes ...Remote) *Model {
	home, _ := os.UserHomeDir()
	m := &Model{now: time.Now, home: home, records: records, jump: jump}
	m.machines = append(m.machines, &machineView{
		name: addr.LocalMachine, source: local,
		localEvery: refreshInterval, remoteEvery: remoteInterval, retryEvery: retryInterval,
	})
	for _, r := range remotes {
		m.machines = append(m.machines, &machineView{
			name: r.Machine, source: r.Source,
			localEvery: refreshInterval, remoteEvery: remoteInterval, retryEvery: retryInterval,
		})
	}
	return m
}

// Run starts the view on in and out.
func Run(in io.Reader, out io.Writer, local Source, records RecordSource, jump Jump, remotes ...Remote) error {
	return RunWith(in, out, New(local, records, jump, remotes...))
}

// RunWith starts an already built model on in and out.
func RunWith(in io.Reader, out io.Writer, m *Model) error {
	p := tea.NewProgram(m, tea.WithInput(in), tea.WithOutput(out))
	_, err := p.Run()
	return err
}

func (m *Model) Init() tea.Cmd { return m.loadAll() }

// loadAll reads every Machine that is not being read already.
func (m *Model) loadAll() tea.Cmd {
	var cmds []tea.Cmd
	for i, v := range m.machines {
		if !v.refreshing {
			cmds = append(cmds, m.load(i))
		}
	}
	return tea.Batch(cmds...)
}

func (m *Model) load(machine int) tea.Cmd {
	v := m.machines[machine]
	v.refreshing = true
	source := v.source
	withGone := m.needsGone(v)
	var held HeldSource
	if v.local() {
		held = m.held
	}
	return func() tea.Msg {
		list, damaged, err := source(withGone)
		msg := loadMsg{machine: machine, withGone: withGone, list: list, damaged: damaged, err: err}
		if held != nil {
			// Counts that can't be read are left out of the headings.
			if counts, err := held(); err == nil {
				msg.held = counts
			}
		}
		return msg
	}
}

// missingLive returns the live rows v had before list that list no longer has
// and whose launch record is still open.
func (m *Model) missingLive(v *machineView, list []agents.Agent) []agents.Agent {
	present := make(map[string]bool, len(list))
	for _, a := range list {
		present[a.Address] = true
	}
	seen := make(map[string]bool, len(v.agents)+len(v.retained))
	var missing []agents.Agent
	for _, a := range append(append([]agents.Agent(nil), v.agents...), v.retained...) {
		if !a.Live || present[a.Address] || seen[a.Address] {
			continue
		}
		if _, ok := m.launchRecordFor(a); !ok {
			continue
		}
		seen[a.Address] = true
		missing = append(missing, a)
	}
	return missing
}

// needsGone says whether a refresh should ask v's Machine for gone agents too:
// only when an open record on it has no live agent in its latest listing.
func (m *Model) needsGone(v *machineView) bool {
	if len(m.machines) == 0 {
		return false
	}
	live := make(map[string]bool, len(v.agents))
	for _, a := range v.agents {
		if a.Live {
			live[a.Address] = true
		}
	}
	for _, rec := range m.machines[0].records {
		if recordMachine(rec) == v.name && !live[recordAddress(rec)] {
			return true
		}
	}
	return false
}

func (m *Model) loadRecords() tea.Cmd {
	if m.records == nil || m.recordsReading {
		return nil
	}
	m.recordsReading = true
	records := m.records
	return func() tea.Msg {
		recs, err := records()
		return recordsMsg{records: recs, err: err}
	}
}

func (m *Model) scheduleTick(machine int) tea.Cmd {
	return m.scheduleTickAfter(machine, m.machines[machine].interval())
}

func (m *Model) scheduleTickAfter(machine int, d time.Duration) tea.Cmd {
	v := m.machines[machine]
	v.tickGen++
	gen := v.tickGen
	tick := tea.Tick
	if m.tick != nil {
		tick = m.tick
	}
	return tick(d, func(time.Time) tea.Msg { return tickMsg{machine: machine, gen: gen} })
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clamp()
	case tea.KeyPressMsg:
		if m.notice != "" {
			m.notice = ""
			m.clamp()
		}
		m.copyGen++
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "esc":
			if m.detail {
				m.detail = false
				m.detailAddress = ""
				return m, nil
			}
			return m, tea.Quit
		case "enter":
			if m.jumpRunning {
				return m, nil
			}
			address, why := m.jumpTarget()
			if why != "" {
				m.setNotice(why)
				return m, nil
			}
			if address == "" || m.jump == nil {
				return m, nil
			}
			m.jumpRunning = true
			jump := m.jump
			return m, func() tea.Msg { return jumpDoneMsg{err: jump(address)} }
		case "y":
			return m.copyKey(false)
		case "Y", "shift+y":
			return m.copyKey(true)
		case "d":
			if !m.detail {
				if address := m.selectedAddress(); address != "" {
					m.detail = true
					m.detailAddress = address
				}
			}
		case "up", "k":
			if !m.detail {
				m.move(-1)
			}
		case "down", "j":
			if !m.detail {
				m.move(1)
			}
		case "r":
			return m, m.loadAll()
		}
	case jumpDoneMsg:
		m.jumpRunning = false
		if msg.err != nil {
			m.setNotice(printable(msg.err.Error()))
		}
		return m, nil
	case copyDoneMsg:
		if msg.err != nil && msg.gen == m.copyGen {
			m.setNotice(printable(msg.err.Error()))
		}
		return m, nil
	case tickMsg:
		if v := m.machines[msg.machine]; msg.gen == v.tickGen && !v.refreshing {
			return m, m.load(msg.machine)
		}
	case loadMsg:
		v := m.machines[msg.machine]
		v.refreshing = false
		v.err = msg.err
		if v.local() {
			for _, mv := range m.machines[1:] {
				mv.held = msg.held[mv.name]
			}
		}
		followUp := false
		if msg.err == nil {
			if msg.withGone {
				v.retained = nil
			} else {
				v.retained = m.missingLive(v, msg.list)
				followUp = len(v.retained) > 0
			}
			v.loaded = true
			v.readAt = m.now()
			v.agents = msg.list
			v.damaged = msg.damaged
		}
		m.rebuild()
		var recordsCmd tea.Cmd
		if msg.machine == 0 && msg.err == nil {
			recordsCmd = m.loadRecords()
		}
		if followUp {
			return m, tea.Batch(m.load(msg.machine), recordsCmd)
		}
		return m, tea.Batch(m.scheduleTick(msg.machine), recordsCmd)
	case recordsMsg:
		m.recordsReading = false
		v := m.machines[0]
		v.records = msg.records
		v.recordsErr = msg.err
		for _, mv := range m.machines {
			kept := mv.retained[:0]
			for _, a := range mv.retained {
				if _, ok := m.launchRecordFor(a); ok {
					kept = append(kept, a)
				}
			}
			mv.retained = kept
		}
		m.rebuild()
		return m, nil
	}
	return m, nil
}

// rebuild works out the rows from the last listings, keeping the selected agent.
func (m *Model) rebuild() {
	groups := make([]Group, len(m.machines))
	for i, v := range m.machines {
		v.shown = m.displayAgents(v)
		groups[i] = Group{Machine: v.name, Agents: v.shown, Stale: v.err != nil && !v.local()}
	}
	previous := m.selectedAddress()
	m.rows = BuildRows(groups, m.now(), m.home)
	m.restoreSelection(previous)
	m.clamp()
}

// displayAgents turns a Machine's latest listing and the open launch records
// into the agents the view shows for it. A gone agent needs an open record; an
// unknown one is an open record on a Machine that has not answered since the
// view opened.
func (m *Model) displayAgents(v *machineView) []agents.Agent {
	if !v.loaded {
		var out []agents.Agent
		for _, rec := range m.recordsOn(v.name) {
			out = append(out, agents.Agent{
				ID:         rec.Name,
				Address:    recordAddress(rec),
				Name:       rec.Name,
				CWD:        rec.CWD,
				LaunchedBy: subagentCreator("", rec.Caller),
				State:      "unknown",
			})
		}
		return out
	}
	out := make([]agents.Agent, 0, len(v.agents)+len(v.retained))
	seen := make(map[string]bool, len(v.agents)+len(v.retained))
	for _, a := range v.agents {
		seen[a.Address] = true
		if a.Live {
			out = append(out, a)
			continue
		}
		rec, ok := m.launchRecordFor(a)
		if !ok {
			continue
		}
		gone := a
		gone.State = "gone"
		gone.StateTS = ""
		gone.LaunchedBy = subagentCreator(a.LaunchedBy, rec.Caller)
		out = append(out, gone)
	}
	for _, a := range v.retained {
		if seen[a.Address] {
			continue
		}
		if _, ok := m.launchRecordFor(a); !ok {
			continue
		}
		seen[a.Address] = true
		out = append(out, a)
	}
	return out
}

func (m *Model) recordsOn(machine string) []LaunchRecord {
	if len(m.machines) == 0 {
		return nil
	}
	var out []LaunchRecord
	for _, rec := range m.machines[0].records {
		if recordMachine(rec) == machine {
			out = append(out, rec)
		}
	}
	return out
}

func (m *Model) selectedAddress() string {
	if m.selected >= 0 && m.selected < len(m.rows) {
		return m.rows[m.selected].Address
	}
	return ""
}

func (m *Model) restoreSelection(address string) {
	if address == "" {
		return
	}
	for i, r := range m.rows {
		if r.Address == address {
			m.selected = i
			return
		}
	}
}

func (m *Model) move(delta int) {
	if len(m.rows) == 0 {
		return
	}
	m.selected += delta
	if m.selected < 0 {
		m.selected = 0
	}
	if m.selected >= len(m.rows) {
		m.selected = len(m.rows) - 1
	}
	m.clamp()
}

func (m *Model) setNotice(text string) {
	m.notice = text
	m.clamp()
}

// copyTarget is the address the current selection names, or the one the
// detail view shows.
func (m *Model) copyTarget() string {
	if m.detail {
		return m.detailAddress
	}
	return m.selectedAddress()
}

func (m *Model) upstreamAddress(id string) (string, error) {
	if m.upstream != nil {
		return m.upstream(id)
	}
	if m.selfID != "" {
		return addr.Address{Machine: m.selfID, Agent: id, Upstream: true}.String(), nil
	}
	return "", errors.New("installation id unavailable")
}

func (m *Model) copyKey(upstream bool) (tea.Model, tea.Cmd) {
	address := m.copyTarget()
	if address == "" {
		return m, nil
	}
	if upstream {
		to, err := addr.Parse(address)
		if err != nil {
			m.setNotice(printable(err.Error()))
			return m, nil
		}
		if !to.IsLocal() {
			m.setNotice("upstream addresses are only for this machine's agents")
			return m, nil
		}
		up, err := m.upstreamAddress(to.Agent)
		if err != nil {
			m.setNotice(printable(err.Error()))
			return m, nil
		}
		address = up
	}
	if m.copy == nil {
		return m, nil
	}
	m.copyGen++
	result, err := m.copy(address)
	if err != nil {
		m.setNotice(printable(err.Error()))
		return m, nil
	}
	m.setNotice("Copied " + address)
	if result.OSC52 {
		return m, tea.SetClipboard(address)
	}
	if result.Wait == nil {
		return m, nil
	}
	gen := m.copyGen
	wait := result.Wait
	return m, func() tea.Msg { return copyDoneMsg{gen: gen, err: wait()} }
}

func (m *Model) jumpTarget() (string, string) {
	address := m.selectedAddress()
	if m.detail {
		address = m.detailAddress
	}
	if address == "" {
		return "", ""
	}
	to, err := addr.Parse(address)
	if err != nil {
		return "", printable(err.Error())
	}
	a, ok := m.shownAgent(address)
	if !ok {
		if !m.detail && !to.IsLocal() {
			return "", otherMachineMessage(to)
		}
		return "", "agent no longer listed: " + printable(address)
	}
	switch {
	case a.State == "unknown":
		return "", fmt.Sprintf("agent %s is unknown: Machine %s has not answered", agentLabel(a), printable(to.Machine))
	case a.State == "gone" || !a.Live:
		return "", fmt.Sprintf("agent %s is gone", agentLabel(a))
	case !to.IsLocal():
		return "", otherMachineMessage(to)
	case a.RexBlock == "":
		return "", fmt.Sprintf("agent %s has no recorded Rex block", agentLabel(a))
	}
	return address, ""
}

func (m *Model) shownAgent(address string) (agents.Agent, bool) {
	for _, v := range m.machines {
		for _, a := range v.shown {
			if a.Address == address {
				return a, true
			}
		}
	}
	return agents.Agent{}, false
}

func agentLabel(a agents.Agent) string {
	label := printable(a.Name)
	if label == "" {
		label = printable(a.ID)
	}
	return label
}

func otherMachineMessage(to addr.Address) string {
	return fmt.Sprintf("agent %s is on Machine %s; recado can't show agents of other Machines yet",
		printable(to.Agent), printable(to.Machine))
}

func (m *Model) notes() []string {
	notes := []string{}
	local := m.machines[0] // another Machine's failure shows in its heading
	if local.err != nil {
		notes = append(notes, "error: "+printable(local.err.Error()))
	}
	if local.recordsErr != nil {
		notes = append(notes, "launch records unreadable: "+printable(local.recordsErr.Error()))
	}
	if note := damageNote(local.damaged); note != "" {
		notes = append(notes, note)
	}
	if m.notice != "" {
		notes = append(notes, printable(m.notice))
	}
	return notes
}

func damageNote(damaged []error) string {
	switch len(damaged) {
	case 0:
		return ""
	case 1:
		return "damaged registry entry left out: " + printable(damaged[0].Error())
	default:
		return fmt.Sprintf("%d damaged registry entries left out: %s", len(damaged), printable(damaged[0].Error()))
	}
}

func (m *Model) viewWidth() int {
	if m.width <= 0 {
		return 80
	}
	return m.width
}

func (m *Model) viewHeight() int {
	if m.height <= 0 {
		return 24
	}
	return m.height
}

type frame struct {
	header, blank, heading, notes, keys bool
	rows                                int
}

func (m *Model) layout() frame {
	height := m.viewHeight()
	noteCount := len(m.notes())
	f := frame{header: true, blank: true, heading: true, notes: true, keys: true}
	minRows := 1
	if height < 2 {
		minRows = 0
	}
	fixed := func() int {
		n := 0
		if f.keys {
			n++
		}
		if f.header {
			n++
		}
		if f.blank {
			n++
		}
		if f.heading {
			n++
		}
		if f.notes {
			n += noteCount
		}
		return n
	}
	drops := []*bool{&f.blank, &f.notes, &f.heading, &f.header}
	if m.notice != "" {
		drops = []*bool{&f.blank, &f.heading, &f.header, &f.keys, &f.notes}
	}
	for _, drop := range drops {
		if fixed()+minRows <= height {
			break
		}
		*drop = false
	}
	f.rows = height - fixed()
	if f.rows < 0 {
		f.rows = 0
	}
	return f
}

func (m *Model) visibleHeight() int {
	return m.layout().rows
}

// bodyLine is one line of the scrolling part of the view: a row, or plain text.
type bodyLine struct {
	row   int // index in rows, or -1 for text
	text  string
	group int // whose heading belongs above the view when this line is its first
}

// body is every line below the first Machine's heading, which stays fixed above
// it and changes as the body scrolls into other Machines.
func (m *Model) body() []bodyLine {
	rowLines := RenderRows(m.rows, m.viewWidth())
	var lines []bodyLine
	next := 0
	for g, v := range m.machines {
		if g > 0 {
			lines = append(lines,
				bodyLine{row: -1, group: g - 1},
				bodyLine{row: -1, text: v.heading(m.now()), group: g - 1})
		}
		first := next
		for ; next < len(m.rows) && m.rows[next].Group == g; next++ {
			lines = append(lines, bodyLine{row: next, text: rowLines[next], group: g})
		}
		if next > first || !v.loaded {
			continue
		}
		text := "  no live agents"
		for _, a := range v.agents {
			if a.Live {
				text = "  only Subagents, shown under the agents that launched them"
				break
			}
		}
		lines = append(lines, bodyLine{row: -1, text: text, group: g})
	}
	return lines
}

// clamp keeps the selection on a row and scrolls the body to show it. The first
// and last rows also bring in the text before and after them.
func (m *Model) clamp() {
	m.selected = max(0, min(m.selected, len(m.rows)-1))
	h := m.visibleHeight()
	if len(m.rows) == 0 || h < 1 {
		m.offset = 0
		return
	}
	lines := m.body()
	at := 0
	for i, l := range lines {
		if l.row == m.selected {
			at = i
			break
		}
	}
	if m.selected == len(m.rows)-1 {
		m.offset = max(m.offset, len(lines)-h)
	}
	if m.selected == 0 {
		m.offset = 0
	}
	m.offset = max(m.offset, at-h+1)
	m.offset = min(m.offset, at, max(0, len(lines)-h))
}

// detailAgent finds the agent the detail view shows in the latest listing.
func (m *Model) detailAgent() (agents.Agent, string, bool) {
	for _, v := range m.machines {
		for _, a := range v.shown {
			if a.Address == m.detailAddress {
				return a, v.name, true
			}
		}
	}
	return agents.Agent{}, "", false
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// detailBody gives the lines of the detail view for the selected agent.
func (m *Model) detailBody() []string {
	a, machine, ok := m.detailAgent()
	if !ok {
		return []string{"agent no longer listed: " + printable(m.detailAddress)}
	}
	home := ""
	if addr.IsLocalMachine(machine) {
		home = m.home
	}
	unread := "-"
	if a.Unread != nil {
		unread = strconv.Itoa(*a.Unread)
	}
	lastFrom, lastAge, lastText := "-", "-", "-"
	if last := a.LastMessage; last != nil {
		lastFrom = dash(printable(last.From))
		if ts, err := time.Parse(time.RFC3339Nano, last.Time); err == nil {
			lastAge = formatAge(m.now(), ts, true)
		}
		lastText = dash(agents.ShortText(last.Text))
	}
	lines := []string{
		"Name: " + dash(printable(a.Name)),
		"Address: " + dash(printable(a.Address)),
		"Directory: " + dash(displayDir(a.CWD, home)),
		"Started: " + dash(printable(a.Started)),
		"Unread: " + unread,
		"Last message from: " + lastFrom,
		"Last message age: " + lastAge,
		"Last message text: " + lastText,
	}
	if rec, ok := m.launchRecordFor(a); ok {
		launched := ""
		if !rec.LaunchTime.IsZero() {
			launched = envelope.FormatTime(rec.LaunchTime)
		}
		lines = append(lines,
			"Stage: "+dash(recordStage(rec.Stage, rec.Axis)),
			"Item: "+dash(printable(rec.Item)),
			"Launched by: "+dash(printable(rec.Caller)),
			"Report: "+dash(printable(rec.Report)),
			"Launched: "+dash(printable(launched)),
		)
	}
	return lines
}

// launchRecordFor finds the launch record whose Host and Name match a's parsed
// address. Comparing parsed addresses keeps equal names on two Machines apart.
func (m *Model) launchRecordFor(a agents.Agent) (LaunchRecord, bool) {
	if len(m.machines) == 0 {
		return LaunchRecord{}, false
	}
	target, err := addr.Parse(a.Address)
	if err != nil {
		return LaunchRecord{}, false
	}
	for _, rec := range m.machines[0].records {
		host := rec.Host
		if addr.IsLocalMachine(host) {
			host = addr.LocalMachine
		}
		if (addr.Address{Machine: host, Agent: rec.Name}) == target {
			return rec, true
		}
	}
	return LaunchRecord{}, false
}

// recordMachine is the Machine a launch record names, as the view names it.
func recordMachine(rec LaunchRecord) string {
	if addr.IsLocalMachine(rec.Host) {
		return addr.LocalMachine
	}
	return rec.Host
}

// recordAddress is the address of the Subagent a launch record describes.
func recordAddress(rec LaunchRecord) string {
	return addr.Address{Machine: recordMachine(rec), Agent: rec.Name}.String()
}

// subagentCreator picks the creator address a gone or unknown row nests under:
// the registry's when it has one, the record's caller otherwise.
func subagentCreator(registry, caller string) string {
	if registry != "" {
		return registry
	}
	c := callerFromRecord(caller)
	if c == "" {
		return unknownCreator
	}
	return c
}

// callerFromRecord translates a launch record's caller as this Machine writes
// it. Records are kept here, so an upstream caller names an agent on this
// Machine.
func callerFromRecord(caller string) string {
	if caller == "" {
		return ""
	}
	a, err := addr.Parse(caller)
	if err != nil {
		return caller
	}
	if a.Upstream {
		return addr.Local(a.Agent).String()
	}
	return a.String()
}

func recordStage(stage, axis string) string {
	stage, axis = printable(stage), printable(axis)
	if stage != "" && axis != "" {
		return stage + " " + axis
	}
	return stage
}

func (m *Model) detailView() tea.View {
	width, height := m.viewWidth(), m.viewHeight()
	body := m.detailBody()
	room := height - 1
	note := ""
	if m.notice != "" && room > 0 {
		note = clip(printable(m.notice), width)
		room--
	}
	if room < 0 {
		room = 0
	}
	lines := make([]string, 0, height)
	for i := 0; i < room; i++ {
		if i < len(body) {
			lines = append(lines, clip(body[i], width))
		} else {
			lines = append(lines, "")
		}
	}
	if note != "" {
		lines = append(lines, note)
	}
	lines = append(lines, clip(detailKeysLine, width))
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	return v
}

func (m *Model) View() tea.View {
	if m.detail {
		return m.detailView()
	}
	width := m.viewWidth()
	f := m.layout()
	notes := m.notes()
	header := "nothing waiting on you"
	if n := WaitingCount(m.rows); n > 0 {
		header = fmt.Sprintf("%d waiting on you", n)
	}
	var lines []string
	if f.header {
		lines = append(lines, clip(header, width))
	}
	if f.blank {
		lines = append(lines, "")
	}
	body := m.body()
	if f.heading {
		top := 0
		if m.offset < len(body) {
			top = body[m.offset].group
		}
		lines = append(lines, clip(m.machines[top].heading(m.now()), width))
	}
	for i := m.offset; i < m.offset+f.rows; i++ {
		switch {
		case i >= len(body):
			lines = append(lines, "")
		case body[i].row >= 0:
			lines = append(lines, styleRow(body[i].text, m.rows[body[i].row], body[i].row == m.selected))
		default:
			lines = append(lines, clip(body[i].text, width))
		}
	}
	if f.notes {
		for _, note := range notes {
			lines = append(lines, clip(note, width))
		}
	}
	if f.keys {
		lines = append(lines, clip(keysLine, width))
	}

	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	return v
}

func styleRow(line string, row Row, selected bool) string {
	s := lipgloss.NewStyle()
	if row.Waiting {
		s = s.Foreground(lipgloss.Yellow).Bold(true)
	}
	if row.Stale {
		s = s.Bold(false).Faint(true)
	}
	if selected {
		s = s.Reverse(true).Bold(true)
	}
	if line == "" {
		return line
	}
	return s.Render(line)
}

// clip cuts plain text to width columns, keeping its start.
func clip(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= width {
		return s
	}
	if width == 1 {
		return "…"
	}
	var b strings.Builder
	used := 0
	for _, r := range s {
		w := lipgloss.Width(string(r))
		if used+w > width-1 {
			break
		}
		b.WriteRune(r)
		used += w
	}
	return b.String() + "…"
}
