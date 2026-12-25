package tui

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
	"unicode"

	"charm.land/lipgloss/v2"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/agents"
)

// Row is one line of the agent list, with every value ready to show.
type Row struct {
	ID       string
	Depth    int
	State    string
	Dir      string
	Harness  string
	Model    string
	Age      string
	Waiting  bool
	Subagent bool // a top-level Subagent whose creator is not listed
}

// WaitingCount is how many rows wait on the owner.
func WaitingCount(rows []Row) int {
	n := 0
	for _, r := range rows {
		if r.Waiting {
			n++
		}
	}
	return n
}

// BuildRows turns a listing of live agents into display rows at now. home is
// written as ~ in directories. Waiting is worked out here and never stored.
func BuildRows(list []agents.Agent, now time.Time, home string) []Row {
	n := len(list)
	if n == 0 {
		return nil
	}
	byID := make(map[string]int, n)
	for i, a := range list {
		if _, seen := byID[a.ID]; !seen {
			byID[a.ID] = i
		}
	}
	parent := make([]int, n)
	for i := range parent {
		parent[i] = -1
	}
	subagent := make([]bool, n)
	for i, a := range list {
		subagent[i] = a.LaunchedBy != ""
		pid, ok := creatorID(a.LaunchedBy)
		if !ok || pid == a.ID {
			continue
		}
		if p, ok := byID[pid]; ok {
			parent[i] = p
		}
	}
	// A ring of creators has no top: every member sits at the top level.
	for i := range list {
		path := []int{}
		at := map[int]int{}
		for cur := i; cur != -1; cur = parent[cur] {
			if pos, seen := at[cur]; seen {
				for _, x := range path[pos:] {
					parent[x] = -1
				}
				break
			}
			at[cur] = len(path)
			path = append(path, cur)
		}
	}
	children := make([][]int, n)
	roots := []int{}
	for i := range list {
		if parent[i] == -1 {
			roots = append(roots, i)
		} else {
			children[parent[i]] = append(children[parent[i]], i)
		}
	}

	dirs := make([]string, n)
	harnesses := make([]string, n)
	models := make([]string, n)
	ages := make([]string, n)
	times := make([]time.Time, n)
	knownTime := make([]bool, n)
	waiting := make([]bool, n)
	for i, a := range list {
		dirs[i] = displayDir(a.CWD, home)
		harnesses[i] = displayHarness(a.Harness)
		models[i] = displayModel(a.Model)
		times[i], knownTime[i] = stateTime(a)
		ages[i] = formatAge(now, times[i], knownTime[i])
	}

	busyBelow := make([]int, n)
	for i := range busyBelow {
		busyBelow[i] = -1
	}
	var hasBusyDescendant func(int) bool
	hasBusyDescendant = func(i int) bool {
		if busyBelow[i] >= 0 {
			return busyBelow[i] == 1
		}
		for _, c := range children[i] {
			if list[c].State == "busy" || hasBusyDescendant(c) {
				busyBelow[i] = 1
				return true
			}
		}
		busyBelow[i] = 0
		return false
	}
	for i, a := range list {
		waiting[i] = !subagent[i] && a.Live && a.State == "idle" && !hasBusyDescendant(i)
	}

	less := func(i, j int) bool {
		wi, wj := waiting[i], waiting[j]
		if wi != wj {
			return wi
		}
		if wi {
			ki, kj := knownTime[i], knownTime[j]
			if ki != kj {
				return ki
			}
			if ki && !times[i].Equal(times[j]) {
				return times[i].Before(times[j])
			}
		}
		if dirs[i] != dirs[j] {
			return dirs[i] < dirs[j]
		}
		return list[i].ID < list[j].ID
	}
	sort.SliceStable(roots, func(a, b int) bool { return less(roots[a], roots[b]) })
	for i := range children {
		sort.SliceStable(children[i], func(a, b int) bool { return less(children[i][a], children[i][b]) })
	}

	rows := make([]Row, 0, n)
	var visit func(i, depth int, orphan bool)
	visit = func(i, depth int, orphan bool) {
		state := printable(list[i].State)
		switch {
		case waiting[i]:
			state = "WAITING"
		case state == "":
			state = "-"
		}
		rows = append(rows, Row{
			ID: list[i].ID, Depth: depth, State: state,
			Dir: dirs[i], Harness: harnesses[i], Model: models[i], Age: ages[i],
			Waiting: waiting[i], Subagent: orphan,
		})
		for _, c := range children[i] {
			visit(c, depth+1, false)
		}
	}
	for _, r := range roots {
		visit(r, 0, subagent[r])
	}
	return rows
}

// creatorID is the local agent a Subagent names as its creator.
func creatorID(launchedBy string) (string, bool) {
	if launchedBy == "" {
		return "", false
	}
	a, err := addr.Parse(launchedBy)
	if err != nil || !a.IsLocal() {
		return "", false
	}
	return a.Agent, true
}

func stateTime(a agents.Agent) (time.Time, bool) {
	for _, s := range []string{a.StateTS, a.Started} {
		if s == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func formatAge(now, ts time.Time, ok bool) string {
	if !ok {
		return "-"
	}
	d := now.Sub(ts)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func displayDir(cwd, home string) string {
	if cwd == "" {
		return "-"
	}
	shown := cwd
	if home != "" {
		if cwd == home {
			shown = "~"
		} else if rest, ok := strings.CutPrefix(cwd, home+string(os.PathSeparator)); ok {
			shown = "~" + string(os.PathSeparator) + rest
		}
	}
	shown = printable(shown)
	if shown == "" {
		return "-"
	}
	return shown
}

func displayHarness(harness string) string {
	harness = printable(harness)
	switch harness {
	case "":
		return "-"
	case "claude":
		return "CC"
	case "pi":
		return "Pi"
	case "opencode":
		return "OC"
	case "agy":
		return "AG"
	case "codex":
		return "CX"
	default:
		return harness
	}
}

func displayModel(model string) string {
	model = printable(model)
	if model == "" {
		return "-"
	}
	if i := strings.LastIndex(model, "/"); i >= 0 {
		model = model[i+1:]
	}
	model = strings.TrimPrefix(model, "claude-")
	if model == "" {
		return "-"
	}
	return model
}

// printable keeps one line of printable text, dropping terminal escape
// sequences and folding any whitespace to single spaces.
func printable(s string) string {
	s = stripEscapes(s)
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if b.Len() > 0 {
				space = true
			}
			continue
		}
		if !unicode.IsPrint(r) {
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

func stripEscapes(s string) string {
	rs := []rune(s)
	var b strings.Builder
	for i := 0; i < len(rs); i++ {
		switch r := rs[i]; r {
		case '\x1b':
			i = skipEscape(rs, i)
		case '\u009b':
			i = skipCSI(rs, i+1)
		case '\u009d':
			i = skipOSC(rs, i+1)
		case '\u0090', '\u0098', '\u009e', '\u009f':
			i = skipST(rs, i+1)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func skipEscape(rs []rune, at int) int {
	i := at + 1
	if i >= len(rs) {
		return len(rs) - 1
	}
	switch rs[i] {
	case '[':
		return skipCSI(rs, i+1)
	case ']':
		return skipOSC(rs, i+1)
	case 'P', 'X', '^', '_':
		return skipST(rs, i+1)
	}
	for i < len(rs) && rs[i] >= 0x20 && rs[i] <= 0x2f {
		i++
	}
	if i < len(rs) && rs[i] >= 0x30 && rs[i] <= 0x7e {
		return i
	}
	return at
}

func skipCSI(rs []rune, i int) int {
	for ; i < len(rs); i++ {
		if rs[i] >= 0x40 && rs[i] <= 0x7e {
			return i
		}
	}
	return len(rs) - 1
}

func skipOSC(rs []rune, i int) int {
	for ; i < len(rs); i++ {
		switch rs[i] {
		case '\a', '\u009c':
			return i
		case '\x1b':
			if i+1 < len(rs) && rs[i+1] == '\\' {
				return i + 1
			}
		}
	}
	return len(rs) - 1
}

func skipST(rs []rune, i int) int {
	for ; i < len(rs); i++ {
		switch rs[i] {
		case '\u009c':
			return i
		case '\x1b':
			if i+1 < len(rs) && rs[i+1] == '\\' {
				return i + 1
			}
		}
	}
	return len(rs) - 1
}

// RenderRows lays rows out in at most width columns. It drops the model, then
// the harness, and shortens directories from the start only when nothing else
// fits.
func RenderRows(rows []Row, width int) []string {
	if len(rows) == 0 {
		return nil
	}
	widthOf := lipgloss.Width
	stateW, dirW, harnessW, modelW, ageW, suffixW := 0, 0, 0, 0, 0, 0
	for _, r := range rows {
		stateW = max(stateW, 2+2*r.Depth+widthOf(r.State))
		dirW = max(dirW, widthOf(r.Dir))
		harnessW = max(harnessW, widthOf(r.Harness))
		modelW = max(modelW, widthOf(r.Model))
		ageW = max(ageW, widthOf(r.Age))
		if r.Subagent {
			suffixW = max(suffixW, 2+widthOf("subagent"))
		}
	}
	const gap = 2
	// state, dir, [harness, [model,]] age, [subagent]
	fits := func(harness, model bool) bool {
		w := stateW + dirW + ageW + 2*gap + suffixW
		if harness {
			w += harnessW + gap
		}
		if model {
			w += modelW + gap
		}
		return w <= width
	}
	full, withHarness, minimal := fits(true, true), fits(true, false), fits(false, false)
	showModel := false
	showHarness := false
	switch {
	case full:
		showModel, showHarness = true, true
	case withHarness:
		showHarness = true
	case minimal:
	default:
		dirW = width - (stateW + 2*gap + ageW + suffixW)
		if dirW < 1 {
			dirW = 1
		}
	}
	lines := make([]string, len(rows))
	for i, r := range rows {
		state := strings.Repeat(" ", 2+2*r.Depth) + r.State
		dir := shortenTail(r.Dir, dirW)
		var b strings.Builder
		b.WriteString(padRight(state, stateW))
		b.WriteString("  ")
		b.WriteString(padRight(dir, dirW))
		if showHarness {
			b.WriteString("  ")
			b.WriteString(padRight(r.Harness, harnessW))
		}
		if showModel {
			b.WriteString("  ")
			b.WriteString(padRight(r.Model, modelW))
		}
		b.WriteString("  ")
		b.WriteString(padLeft(r.Age, ageW))
		if r.Subagent {
			b.WriteString("  subagent")
		}
		lines[i] = b.String()
	}
	return lines
}

func padRight(s string, width int) string {
	if n := width - lipgloss.Width(s); n > 0 {
		return s + strings.Repeat(" ", n)
	}
	return s
}

func padLeft(s string, width int) string {
	if n := width - lipgloss.Width(s); n > 0 {
		return strings.Repeat(" ", n) + s
	}
	return s
}

// shortenTail cuts the start of s so the end stays, with an ellipsis marking
// the cut.
func shortenTail(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= width {
		return s
	}
	if width == 1 {
		return "…"
	}
	runes := []rune(s)
	used := 0
	cut := len(runes)
	for cut > 0 {
		w := lipgloss.Width(string(runes[cut-1]))
		if used+w > width-1 {
			break
		}
		used += w
		cut--
	}
	return "…" + string(runes[cut:])
}
