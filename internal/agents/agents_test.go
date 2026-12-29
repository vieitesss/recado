package agents_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// deadPID is above Linux's and macOS's pid ceilings, so it is never live.
const deadPID = 1 << 22

// hermetic points everything a listing reads at temporary directories and
// returns the registry to fill. rex is not on PATH until stubRex puts it there.
func hermetic(t *testing.T) *store.Store {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv("RECADO_STATE_DIR", root)
	t.Setenv("PATH", t.TempDir())
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// stubRex puts on PATH a rex that runs body, a shell script.
func stubRex(t *testing.T, body string) {
	t.Helper()
	stubCommand(t, "rex", body)
}

// stubCommand makes name, running the shell script body, the only command on
// PATH.
func stubCommand(t *testing.T, name, body string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

const rexAnswers = `[ "$1" = --autostart=false ] && shift
case "$1 $2" in
"ls --json") echo '{"sessions":[{"session_id":"session:abc","label":"personal_sb"}]}' ;;
"session inspect")
	[ "$3" = block-1 ] || exit 1
	echo '{"session_id":"session:def","label":"personal_slots"}' ;;
*) exit 1 ;;
esac
`

func register(t *testing.T, st *store.Store, entry store.Agent) {
	t.Helper()
	if err := st.Register(entry); err != nil {
		t.Fatal(err)
	}
}

func list(t *testing.T, l agents.Lister, machine string, withGone bool) map[string]agents.Agent {
	t.Helper()
	listed, damaged, err := l.List(context.Background(), machine, withGone)
	if err != nil {
		t.Fatal(err)
	}
	if len(damaged) != 0 {
		t.Fatalf("damaged = %v, want none", damaged)
	}
	byID := map[string]agents.Agent{}
	for _, a := range listed {
		if _, ok := byID[a.ID]; ok {
			t.Fatalf("%s is listed twice: %+v", a.ID, listed)
		}
		byID[a.ID] = a
	}
	return byID
}

func TestListLabelsARecordedSession(t *testing.T) {
	st := hermetic(t)
	stubRex(t, rexAnswers)
	register(t, st, store.Agent{ID: "sub-1", Harness: "fake", PID: os.Getpid(), Name: "recado", CWD: "/work", State: store.AgentIdle, RexSession: "session:abc"})

	got := list(t, agents.Lister{}, "", false)["sub-1"]
	if got.Unread == nil || *got.Unread != 0 {
		t.Errorf("sub-1 unread = %v, want 0", got.Unread)
	}
	got.Unread = nil
	want := agents.Agent{
		ID: "sub-1", Address: "recado://local/sub-1", Name: "recado", Harness: "fake", PID: os.Getpid(),
		Live: true, State: "idle", CWD: "/work", RexSession: "session:abc", RexLabel: "personal_sb",
	}
	if got != want {
		t.Errorf("sub-1 = %+v, want %+v", got, want)
	}
}

func TestListCarriesLaunchedByModelAndTimestamps(t *testing.T) {
	st := hermetic(t)
	started := time.Date(2026, 8, 1, 10, 2, 3, 456000000, time.UTC)
	register(t, st, store.Agent{
		ID: "sub-1", Harness: "claude", PID: os.Getpid(), Started: started,
		LaunchedBy: "recado://local/manager", Model: "claude-sonnet-4-5", State: store.AgentBusy,
	})
	register(t, st, store.Agent{
		ID: "gone", Harness: "claude", PID: deadPID, Started: started,
		LaunchedBy: "recado://local/manager", Model: "claude-sonnet-4-5", State: store.AgentBusy,
	})
	for _, id := range []string{"sub-1", "gone"} {
		if err := st.SetState(id, store.AgentBusy); err != nil {
			t.Fatal(err)
		}
	}

	live := list(t, agents.Lister{}, "", false)["sub-1"]
	if live.LaunchedBy != "recado://local/manager" || live.Model != "claude-sonnet-4-5" {
		t.Errorf("sub-1 = %+v, want launched_by and model carried", live)
	}
	if live.Started != envelope.FormatTime(started) {
		t.Errorf("started = %q, want %q", live.Started, envelope.FormatTime(started))
	}
	if live.StateTS == "" {
		t.Error("live StateTS is empty, want the state change time")
	}

	all := list(t, agents.Lister{}, "", true)
	gone := all["gone"]
	if gone.StateTS != "" {
		t.Errorf("gone state_ts = %q, want none", gone.StateTS)
	}
	if gone.Started != envelope.FormatTime(started) || gone.LaunchedBy != "recado://local/manager" || gone.Model != "claude-sonnet-4-5" {
		t.Errorf("gone = %+v, want its session data kept without state_ts", gone)
	}
}

func TestListLooksUpTheSessionOfABlock(t *testing.T) {
	st := hermetic(t)
	stubRex(t, rexAnswers)
	register(t, st, store.Agent{ID: "sub-1", Harness: "fake", PID: os.Getpid(), RexBlock: "block-1"})

	got := list(t, agents.Lister{}, "local", false)["sub-1"]
	if got.RexSession != "session:def" || got.RexLabel != "personal_slots" || got.RexBlock != "block-1" {
		t.Errorf("sub-1 = %+v, want session:def labelled personal_slots, looked up from block-1", got)
	}
}

func TestListWithoutGoneDoesNotRunRexForGoneRecordedSession(t *testing.T) {
	st := hermetic(t)
	register(t, st, store.Agent{ID: "gone", Harness: "fake", PID: deadPID, RexSession: "session:abc"})
	called := false
	l := agents.Lister{Rex: func(...string) ([]byte, error) {
		called = true
		return nil, nil
	}}

	listed, _, err := l.List(context.Background(), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("List ran rex for a gone entry it does not show")
	}
	if len(listed) != 0 {
		t.Errorf("List = %+v, want no live agents", listed)
	}
}

func TestListShowsGoneAgentsOnlyWhenAsked(t *testing.T) {
	st := hermetic(t)
	stubRex(t, rexAnswers)
	register(t, st, store.Agent{ID: "live", Harness: "fake", PID: os.Getpid()})
	register(t, st, store.Agent{ID: "gone", Harness: "fake", PID: deadPID, State: store.AgentBusy, RexSession: "session:abc"})
	register(t, st, store.Agent{ID: "gone-block", Harness: "fake", PID: deadPID, RexBlock: "block-1"})
	archive := filepath.Join(os.Getenv("RECADO_STATE_DIR"), "agents", "gone")
	if err := os.MkdirAll(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archive, "archived.json"), []byte(`{"harness":"fake","pid":4194304}`), 0o600); err != nil {
		t.Fatal(err)
	}

	live := list(t, agents.Lister{}, "", false)
	if _, ok := live["live"]; !ok || len(live) != 1 {
		t.Errorf("without gone = %+v, want only live", live)
	}
	all := list(t, agents.Lister{}, "", true)
	if len(all) != 4 {
		t.Fatalf("with gone = %+v, want live, gone, gone-block and archived", all)
	}
	if got := all["gone"]; got.Live || got.State != "" || got.RexLabel != "personal_sb" {
		t.Errorf("gone = %+v, want not live, no state and its recorded session labelled", got)
	}
	if got := all["gone-block"]; got.RexSession != "" || got.RexLabel != "" {
		t.Errorf("gone-block = %+v, want no session: a gone agent's block is not looked up", got)
	}
}

func TestListReturnsDamagedEntriesAsData(t *testing.T) {
	st := hermetic(t)
	register(t, st, store.Agent{ID: "sub-1", Harness: "fake", PID: os.Getpid()})
	if err := os.WriteFile(filepath.Join(os.Getenv("RECADO_STATE_DIR"), "agents", "broken.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	listed, damaged, err := agents.Lister{}.List(context.Background(), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != "sub-1" {
		t.Errorf("listed = %+v, want only sub-1", listed)
	}
	var bad *store.DamagedError
	if len(damaged) != 1 || !errors.As(damaged[0], &bad) || !strings.HasPrefix(damaged[0].Error(), "agents/broken.json: ") {
		t.Errorf("damaged = %v, want one *store.DamagedError naming agents/broken.json", damaged)
	}
}

func TestListLeavesRexFieldsEmptyWithoutAUsableRex(t *testing.T) {
	for name, body := range map[string]string{
		"missing": "",
		"failing": "exit 1\n",
		"junk":    "echo 'not json'\n",
	} {
		t.Run(name, func(t *testing.T) {
			st := hermetic(t)
			if body != "" {
				stubRex(t, body)
			}
			register(t, st, store.Agent{ID: "recorded", Harness: "fake", PID: os.Getpid(), RexSession: "session:abc"})
			register(t, st, store.Agent{ID: "block", Harness: "fake", PID: os.Getpid(), RexBlock: "block-1"})

			got := list(t, agents.Lister{}, "", false)
			if r := got["recorded"]; r.RexSession != "session:abc" || r.RexLabel != "" {
				t.Errorf("recorded = %+v, want its session and no label", r)
			}
			if b := got["block"]; b.RexSession != "" || b.RexLabel != "" || b.RexBlock != "block-1" {
				t.Errorf("block = %+v, want only its block", b)
			}
		})
	}
}

func TestListReturnsWhenContextEndsWhileRexSleeps(t *testing.T) {
	st := hermetic(t)
	started := filepath.Join(t.TempDir(), "rex-started")
	stubRex(t, ": > '"+started+"'\n/bin/sleep 2\n")
	register(t, st, store.Agent{ID: "sub-1", Harness: "fake", PID: os.Getpid(), RexSession: "session:abc"})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := agents.Lister{}.List(ctx, "", false)
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("rex never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("List did not return within 500ms after context ended while rex slept")
	}
}

// remoteLister lists a machine "rpi" whose transport runs script.
func remoteLister(t *testing.T, script string) agents.Lister {
	t.Helper()
	r := &machine.Registry{Path: filepath.Join(t.TempDir(), "machines.toml"), Kinds: map[string]machine.Kind{
		"fake": func(string) []string { return []string{"sh", "-c", script} },
	}}
	if err := r.Add("rpi", "fake", "rpi"); err != nil {
		t.Fatal(err)
	}
	return agents.Lister{Machines: r}
}

func TestListAsksAConfiguredMachineAndAddressesItsAgents(t *testing.T) {
	l := remoteLister(t, `printf '{"agents":[{"id":"sub-1","name":"sb","harness":"fake","pid":7,"live":true,"state":"idle","cwd":"/work","rex_label":"login"},{"id":"sub-2","harness":"fake","pid":8,"live":false,"state":"busy"}]}'`)

	live := list(t, l, "rpi", false)
	want := agents.Agent{ID: "sub-1", Address: "recado://rpi/sub-1", Name: "sb", Harness: "fake", PID: 7, Live: true, State: "idle", CWD: "/work", RexLabel: "login"}
	if len(live) != 1 || live["sub-1"] != want {
		t.Errorf("without gone = %+v, want only %+v", live, want)
	}
	all := list(t, l, "rpi", true)
	if got := all["sub-2"]; len(all) != 2 || got.Live || got.State != "" || got.Address != "recado://rpi/sub-2" {
		t.Errorf("with gone = %+v, want sub-2 gone, with no state", all)
	}
}

func TestListReadsANewerRecadosOptionalFields(t *testing.T) {
	l := remoteLister(t, `printf '{"agents":[{"id":"sub-1","harness":"claude","pid":7,"live":true,"state":"idle","launched_by":"recado://rpi/manager","model":"claude-sonnet-4-5","started":"2026-08-01T10:02:03.456Z","state_ts":"2026-08-01T10:05:00.000Z","unread":2,"last_message":{"from":"recado://rpi/boss","time":"2026-08-01T10:04:00.000Z","text":"hello"}},{"id":"sub-2","harness":"claude","pid":8,"live":false,"state":"idle","state_ts":"2026-08-01T10:05:00.000Z"}]}'`)

	live := list(t, l, "rpi", false)["sub-1"]
	if live.LaunchedBy != "recado://rpi/manager" || live.Model != "claude-sonnet-4-5" || live.Started != "2026-08-01T10:02:03.456Z" || live.StateTS != "2026-08-01T10:05:00.000Z" {
		t.Errorf("live = %+v, want the remote optional fields kept", live)
	}
	if live.Unread == nil || *live.Unread != 2 {
		t.Errorf("live unread = %v, want 2", live.Unread)
	}
	wantLast := agents.LastMessage{From: "recado://rpi/boss", Time: "2026-08-01T10:04:00.000Z", Text: "hello"}
	if live.LastMessage == nil || *live.LastMessage != wantLast {
		t.Errorf("live last_message = %+v, want %+v", live.LastMessage, wantLast)
	}
	gone := list(t, l, "rpi", true)["sub-2"]
	if gone.State != "" || gone.StateTS != "" {
		t.Errorf("gone = %+v, want no state or state_ts", gone)
	}
	if gone.Unread != nil || gone.LastMessage != nil {
		t.Errorf("gone = %+v, want fields an older recado does not send left absent", gone)
	}
}

func TestListRejectsAnInvalidRemoteResponse(t *testing.T) {
	l := remoteLister(t, `printf '{"agents":[{"id":"../etc"}]}'`)
	_, _, err := l.List(context.Background(), "rpi", false)
	if want := `machine "rpi": invalid agents response: agent id "../etc"`; err == nil || err.Error() != want {
		t.Fatalf("invalid id error = %v, want %q", err, want)
	}

	l = remoteLister(t, `printf 'not json'`)
	_, _, err = l.List(context.Background(), "rpi", false)
	if err == nil || !strings.HasPrefix(err.Error(), `machine "rpi": invalid agents response: `) {
		t.Fatalf("bad JSON error = %v, want an invalid agents response", err)
	}
}

func TestListCarriesUnreadAndLastMessage(t *testing.T) {
	st := hermetic(t)
	register(t, st, store.Agent{ID: "live", Harness: "fake", PID: os.Getpid()})
	register(t, st, store.Agent{ID: "gone", Harness: "fake", PID: deadPID})
	appendTo := func(id, body string) envelope.Envelope {
		t.Helper()
		env, err := envelope.New(addr.Local("manager"), addr.Local(id), "message", body, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Append(id, env, false); err != nil {
			t.Fatal(err)
		}
		return env
	}

	first := appendTo("live", "first")
	if _, err := st.Mailbox("live", store.MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkRead("live", []string{first.ID}); err != nil {
		t.Fatal(err)
	}
	appendTo("live", "second")
	if _, err := st.Mailbox("live", store.MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	last := appendTo("live", "third\nignored second line")
	appendTo("gone", "waiting")

	got := list(t, agents.Lister{}, "", true)["live"]
	if got.Unread == nil || *got.Unread != 2 {
		t.Errorf("unread = %v, want 2 (queued and stored, not read)", got.Unread)
	}
	wantLast := agents.LastMessage{From: addr.Local("manager").String(), Time: envelope.FormatTime(last.TS), Text: "third"}
	if got.LastMessage == nil || *got.LastMessage != wantLast {
		t.Errorf("last_message = %+v, want %+v", got.LastMessage, wantLast)
	}
	gone := list(t, agents.Lister{}, "", true)["gone"]
	if gone.Unread == nil || *gone.Unread != 1 || gone.LastMessage == nil || gone.LastMessage.Text != "waiting" {
		t.Errorf("gone = %+v, want its unread and last message listed too", gone)
	}
}

func TestListShortensHostileLastMessageText(t *testing.T) {
	st := hermetic(t)
	bodies := map[string]string{
		"ansi":    "\x1b[31mred\x1b[0m\x07\x1b]0;title\x07 ok\nsecond",
		"newline": "first line\nsecond line",
		"long":    strings.Repeat("a", 130),
	}
	for id, body := range bodies {
		register(t, st, store.Agent{ID: id, Harness: "fake", PID: os.Getpid()})
		env, err := envelope.New(addr.Local("manager"), addr.Local(id), "message", body, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Append(id, env, false); err != nil {
			t.Fatal(err)
		}
	}

	listed := list(t, agents.Lister{}, "", false)
	if got := listed["ansi"].LastMessage; got == nil || got.Text != "red ok" {
		t.Errorf("ansi text = %+v, want red ok with escapes removed", got)
	}
	if got := listed["newline"].LastMessage; got == nil || got.Text != "first line" {
		t.Errorf("newline text = %+v, want only the first line", got)
	}
	long := listed["long"].LastMessage
	if long == nil {
		t.Fatal("long last_message missing")
	}
	if n := utf8.RuneCountInString(long.Text); n > 120 {
		t.Errorf("long text has %d runes, want at most 120", n)
	}
	if !strings.HasPrefix(long.Text, strings.Repeat("a", 100)) {
		t.Errorf("long text = %q, want the start kept", long.Text)
	}
	for _, r := range long.Text {
		if r < ' ' || r == 0x7f {
			t.Errorf("long text still has control %q", r)
		}
	}
}

// medianOf returns the median of samples.
func medianOf(samples []time.Duration) time.Duration {
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	return sorted[len(sorted)/2]
}

// measureMedian runs fn runs times and returns the median time it took.
func measureMedian(runs int, fn func()) time.Duration {
	samples := make([]time.Duration, runs)
	for i := range samples {
		start := time.Now()
		fn()
		samples[i] = time.Since(start)
	}
	return medianOf(samples)
}

func TestShortTextStaysFastOnAHugeBody(t *testing.T) {
	huge := strings.Repeat("a", 32*1024*1024)
	// A body larger than the prefix ShortText keeps does the same bounded work
	// as a 32 MB one. Comparing a 32 MB body with such a small body catches work
	// proportional to the whole body (such as cleaning it before cutting it)
	// without depending on machine speed.
	small := strings.Repeat("a", 64*1024)
	for _, tc := range []struct {
		name  string
		body  string
		small string
		want  string
	}{
		{"one huge line", huge, small, strings.Repeat("a", 119) + "…"},
		{"huge second line", "first\n" + huge, "first\n" + small, "first"},
	} {
		var got string
		hugeElapsed := measureMedian(5, func() { got = agents.ShortText(tc.body) })
		if got != tc.want {
			t.Errorf("%s: ShortText returned %d runes %q, want %q", tc.name, utf8.RuneCountInString(got), string([]rune(got)[:min(utf8.RuneCountInString(got), 20)]), tc.want)
		}
		var smallGot string
		smallElapsed := measureMedian(5, func() { smallGot = agents.ShortText(tc.small) })
		if smallGot != tc.want {
			t.Errorf("%s: ShortText on a small body returned %d runes %q, want %q", tc.name, utf8.RuneCountInString(smallGot), string([]rune(smallGot)[:min(utf8.RuneCountInString(smallGot), 20)]), tc.want)
		}
		t.Logf("%s: 32 MB body took %s, small body took %s", tc.name, hugeElapsed, smallElapsed)
		if hugeElapsed > 4*smallElapsed && hugeElapsed > 50*time.Millisecond {
			t.Errorf("%s: ShortText took %s on a 32 MB body, want at most 4x the %s on a small body and at most 50ms", tc.name, hugeElapsed, smallElapsed)
		}
	}
}

func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[rel+"/"] = ""
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestListLeavesMailboxesUnchangedAndToleratesDamage(t *testing.T) {
	st := hermetic(t)
	root := os.Getenv("RECADO_STATE_DIR")
	for _, id := range []string{"live", "nomail", "corrupt", "unreadable", "emptydir"} {
		register(t, st, store.Agent{ID: id, Harness: "fake", PID: os.Getpid()})
	}
	env, err := envelope.New(addr.Local("manager"), addr.Local("live"), "message", "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("live", env, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Mailbox("live", store.MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	mail := filepath.Join(root, "mail")
	if err := os.MkdirAll(filepath.Join(mail, "corrupt"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mail, "corrupt", "inbox.jsonl"), []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mail, "unreadable", "inbox.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mail, "emptydir"), 0o700); err != nil {
		t.Fatal(err)
	}

	before := snapshotTree(t, root)
	listed, damaged, err := agents.Lister{}.List(context.Background(), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(damaged) != 0 {
		t.Fatalf("damaged = %v, want only registry damage", damaged)
	}
	after := snapshotTree(t, root)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("listing changed state:\nbefore %v\nafter  %v", before, after)
	}
	byID := map[string]agents.Agent{}
	for _, a := range listed {
		byID[a.ID] = a
	}
	if a := byID["live"]; a.Unread == nil || *a.Unread != 1 || a.LastMessage == nil {
		t.Errorf("live = %+v, want unread 1 and a last message", a)
	}
	if a := byID["nomail"]; a.Unread == nil || *a.Unread != 0 || a.LastMessage != nil {
		t.Errorf("nomail = %+v, want unread 0 and no last message", a)
	}
	if a := byID["emptydir"]; a.Unread == nil || *a.Unread != 0 || a.LastMessage != nil {
		t.Errorf("emptydir = %+v, want unread 0 and no last message", a)
	}
	for _, id := range []string{"corrupt", "unreadable"} {
		if a := byID[id]; a.Unread != nil || a.LastMessage != nil {
			t.Errorf("%s = %+v, want damaged mailbox fields absent", id, a)
		}
	}
}

func TestListDoesNotWaitOnAHeldMailboxLock(t *testing.T) {
	st := hermetic(t)
	root := os.Getenv("RECADO_STATE_DIR")
	for _, id := range []string{"locked", "free"} {
		register(t, st, store.Agent{ID: id, Harness: "fake", PID: os.Getpid()})
		env, err := envelope.New(addr.Local("manager"), addr.Local(id), "message", "hello "+id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Append(id, env, false); err != nil {
			t.Fatal(err)
		}
	}
	holder, err := os.OpenFile(filepath.Join(root, "mail", "locked", "inbox.jsonl"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Flock(int(holder.Fd()), syscall.LOCK_UN) }()

	type result struct {
		list []agents.Agent
		err  error
	}
	done := make(chan result, 1)
	go func() {
		listed, _, err := agents.Lister{}.List(context.Background(), "", false)
		done <- result{listed, err}
	}()
	var got result
	select {
	case got = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("listing waited on a held Mailbox lock")
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	byID := map[string]agents.Agent{}
	for _, a := range got.list {
		byID[a.ID] = a
	}
	if a := byID["locked"]; a.Unread != nil || a.LastMessage != nil {
		t.Errorf("locked = %+v, want no unread count or last message while its lock is held", a)
	}
	if a := byID["free"]; a.Unread == nil || *a.Unread != 1 || a.LastMessage == nil || a.LastMessage.Text != "hello free" {
		t.Errorf("free = %+v, want its fields listed beside the locked Mailbox", a)
	}
}

func TestListKeepsMailboxModesAndReadsReadOnlyMailboxes(t *testing.T) {
	st := hermetic(t)
	root := os.Getenv("RECADO_STATE_DIR")
	for _, id := range []string{"live", "readonly"} {
		register(t, st, store.Agent{ID: id, Harness: "fake", PID: os.Getpid()})
		env, err := envelope.New(addr.Local("manager"), addr.Local(id), "message", "hello "+id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Append(id, env, false); err != nil {
			t.Fatal(err)
		}
	}
	modes := map[string]os.FileMode{
		filepath.Join(root, "mail"):                            0o750,
		filepath.Join(root, "mail", "live"):                    0o750,
		filepath.Join(root, "mail", "live", "inbox.jsonl"):     0o640,
		filepath.Join(root, "mail", "readonly"):                0o750,
		filepath.Join(root, "mail", "readonly", "inbox.jsonl"): 0o400,
	}
	for path, mode := range modes {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	listed := list(t, agents.Lister{}, "", false)
	for _, id := range []string{"live", "readonly"} {
		a := listed[id]
		if a.Unread == nil || *a.Unread != 1 || a.LastMessage == nil || a.LastMessage.Text != "hello "+id {
			t.Errorf("%s = %+v, want its fields read from a readable Mailbox", id, a)
		}
	}
	for path, want := range modes {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o left unchanged by the listing", path, got, want)
		}
	}
}

func TestListWith3000MessagesFitsTheRefreshBudget(t *testing.T) {
	st := hermetic(t)
	root := os.Getenv("RECADO_STATE_DIR")
	register(t, st, store.Agent{ID: "live", Harness: "fake", PID: os.Getpid()})
	dir := filepath.Join(root, "mail", "live")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var inbox strings.Builder
	for i := 0; i < 3000; i++ {
		env, err := envelope.New(addr.Local("manager"), addr.Local("live"), "message", fmt.Sprintf("message %d", i), nil)
		if err != nil {
			t.Fatal(err)
		}
		line, err := env.Line()
		if err != nil {
			t.Fatal(err)
		}
		inbox.Write(line)
	}
	if err := os.WriteFile(filepath.Join(dir, "inbox.jsonl"), []byte(inbox.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var elapsed, baseline []time.Duration
	var lastList []agents.Agent
	for i := 0; i < 5; i++ {
		start := time.Now()
		listed, _, err := agents.Lister{}.List(context.Background(), "", false)
		elapsed = append(elapsed, time.Since(start))
		if err != nil {
			t.Fatal(err)
		}
		if len(listed) != 1 {
			t.Fatalf("listed = %+v, want one agent", listed)
		}
		lastList = listed
		start = time.Now()
		if _, err := st.ReadOnlyMailbox("live"); err != nil {
			t.Fatal(err)
		}
		baseline = append(baseline, time.Since(start))
	}
	t.Logf("listing one 3000-message mailbox: runs=%v, one mailbox read=%v", elapsed, baseline)
	if got := lastList[0]; got.Unread == nil || *got.Unread != 3000 || got.LastMessage == nil || got.LastMessage.Text != "message 2999" {
		t.Errorf("live = %+v, want all 3000 unread and the last message", got)
	}
	// A listing normally reads the Mailbox once, the same work as baseline.
	// Allowing 3x leaves room for noise while a listing that reads it five
	// times still fails.
	median := medianOf(elapsed)
	baseMedian := medianOf(baseline)
	if median > 3*baseMedian {
		t.Errorf("median listing time = %s, want at most 3x one mailbox read (%s)", median, baseMedian)
	}
	// The TUI refreshes every 2s, so a listing slower than that is broken even
	// when it matches a slow baseline.
	if median > 2*time.Second {
		t.Errorf("median listing time = %s, want at most the 2s refresh interval", median)
	}
}

func TestListReadsTheConfiguredMachinesByDefault(t *testing.T) {
	hermetic(t)
	stubCommand(t, "docker", `echo '{"agents":[{"id":"sub-1","live":true}]}'`)
	configured := &machine.Registry{
		Path:  filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "recado", "machines.toml"),
		Kinds: machine.DefaultKinds(),
	}
	if err := configured.Add("box", "docker", "box"); err != nil {
		t.Fatal(err)
	}

	if got := list(t, agents.Lister{}, "box", false)["sub-1"]; got.Address != "recado://box/sub-1" {
		t.Errorf("sub-1 = %+v, want it listed through the configured machine box", got)
	}
	_, _, err := agents.Lister{}.List(context.Background(), "nas", false)
	if !errors.Is(err, machine.ErrUnknownMachine) {
		t.Fatalf("List(nas) = %v, want machine.ErrUnknownMachine from the default registry", err)
	}
}
