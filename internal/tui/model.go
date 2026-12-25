// Package tui shows the live agents of this Machine in a read-only terminal
// view.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/vieitesss/recado/internal/agents"
)

// Source reads one listing for the view.
type Source func() (list []agents.Agent, damaged []error, err error)

// Read lists the live local agents without running rex, which the view never
// shows.
func Read(lister agents.Lister) ([]agents.Agent, []error, error) {
	lister.Rex = func(...string) ([]byte, error) { return nil, errors.New("rex not used by the view") }
	return lister.List("", false)
}

// LocalSource makes a Source that reads the local listing through lister.
func LocalSource(lister agents.Lister) Source {
	return func() ([]agents.Agent, []error, error) { return Read(lister) }
}

const (
	refreshInterval = 2 * time.Second
	keysLine        = "↑↓/jk move  r refresh  q/esc/ctrl+c quit"
)

type loadMsg struct {
	list    []agents.Agent
	damaged []error
	err     error
}

type tickMsg struct{ gen uint64 }

// Model is the Bubble Tea model of the agent view.
type Model struct {
	source Source
	now    func() time.Time
	home   string

	width, height int
	loaded        bool
	refreshing    bool
	tickGen       uint64
	cancelTick    context.CancelFunc
	agents        []agents.Agent
	damaged       []error
	rows          []Row
	err           error
	selected      int
	offset        int
}

// New makes a model that reads through source.
func New(source Source) *Model {
	home, _ := os.UserHomeDir()
	return &Model{source: source, now: time.Now, home: home}
}

// Run starts the view on in and out.
func Run(source Source, in io.Reader, out io.Writer) error {
	p := tea.NewProgram(New(source), tea.WithInput(in), tea.WithOutput(out))
	_, err := p.Run()
	return err
}

func (m *Model) Init() tea.Cmd { return m.load() }

func (m *Model) load() tea.Cmd {
	m.refreshing = true
	source := m.source
	return func() tea.Msg {
		list, damaged, err := source()
		return loadMsg{list: list, damaged: damaged, err: err}
	}
}

func (m *Model) scheduleTick() tea.Cmd {
	m.stopTick()
	m.tickGen++
	gen := m.tickGen
	ctx, cancel := context.WithCancel(context.Background())
	m.cancelTick = cancel
	return func() tea.Msg {
		timer := time.NewTimer(refreshInterval)
		defer timer.Stop()
		select {
		case <-timer.C:
			if ctx.Err() != nil {
				return nil
			}
			return tickMsg{gen: gen}
		case <-ctx.Done():
			return nil
		}
	}
}

func (m *Model) stopTick() {
	if m.cancelTick != nil {
		m.cancelTick()
		m.cancelTick = nil
	}
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clamp()
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "up", "k":
			m.move(-1)
		case "down", "j":
			m.move(1)
		case "r":
			if !m.refreshing {
				return m, m.load()
			}
		}
	case tickMsg:
		if msg.gen != m.tickGen {
			return m, nil
		}
		if !m.refreshing {
			return m, m.load()
		}
	case loadMsg:
		m.refreshing = false
		if msg.err != nil {
			m.err = msg.err
		} else {
			m.err = nil
			m.loaded = true
			m.agents = msg.list
			m.damaged = msg.damaged
			previous := m.selectedID()
			m.rows = BuildRows(m.agents, m.now(), m.home)
			m.restoreSelection(previous)
		}
		m.clamp()
		return m, m.scheduleTick()
	}
	return m, nil
}

func (m *Model) selectedID() string {
	if m.selected >= 0 && m.selected < len(m.rows) {
		return m.rows[m.selected].ID
	}
	return ""
}

func (m *Model) restoreSelection(id string) {
	if id == "" {
		return
	}
	for i, r := range m.rows {
		if r.ID == id {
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

func (m *Model) notes() []string {
	notes := []string{}
	if m.err != nil {
		notes = append(notes, "error: "+printable(m.err.Error()))
	}
	if note := damageNote(m.damaged); note != "" {
		notes = append(notes, note)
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
	header, blank, local, notes bool
	rows                        int
}

func (m *Model) layout() frame {
	height := m.viewHeight()
	noteCount := len(m.notes())
	f := frame{header: true, blank: true, local: true, notes: true}
	minRows := 1
	if height < 2 {
		minRows = 0
	}
	fixed := func() int {
		n := 1 // key line
		if f.header {
			n++
		}
		if f.blank {
			n++
		}
		if f.local {
			n++
		}
		if f.notes {
			n += noteCount
		}
		return n
	}
	for _, drop := range []*bool{&f.blank, &f.notes, &f.local, &f.header} {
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

func (m *Model) clamp() {
	if len(m.rows) == 0 {
		m.selected, m.offset = 0, 0
		return
	}
	if m.selected < 0 {
		m.selected = 0
	}
	if m.selected >= len(m.rows) {
		m.selected = len(m.rows) - 1
	}
	h := m.visibleHeight()
	if h < 1 {
		m.offset = 0
		return
	}
	if m.selected < m.offset {
		m.offset = m.selected
	}
	if m.selected >= m.offset+h {
		m.offset = m.selected - h + 1
	}
	maxOffset := len(m.rows) - h
	if maxOffset < 0 {
		maxOffset = 0
	}
	if m.offset > maxOffset {
		m.offset = maxOffset
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func (m *Model) View() tea.View {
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
	if f.local {
		lines = append(lines, "local")
	}

	listStart := len(lines)
	if f.rows > 0 {
		if len(m.rows) == 0 {
			if m.loaded {
				lines = append(lines, clip("  no live agents", width))
			} else {
				lines = append(lines, "")
			}
		} else {
			rowLines := RenderRows(m.rows, width)
			end := min(m.offset+f.rows, len(rowLines))
			for i := m.offset; i < end; i++ {
				lines = append(lines, styleRow(rowLines[i], m.rows[i], i == m.selected))
			}
		}
		for len(lines)-listStart < f.rows {
			lines = append(lines, "")
		}
	}
	if f.notes {
		for _, note := range notes {
			lines = append(lines, clip(note, width))
		}
	}
	lines = append(lines, clip(keysLine, width))

	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	return v
}

func styleRow(line string, row Row, selected bool) string {
	s := lipgloss.NewStyle()
	if row.Waiting {
		s = s.Foreground(lipgloss.Yellow).Bold(true)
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
