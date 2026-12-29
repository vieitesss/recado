package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/remote"
	"github.com/vieitesss/recado/internal/store"
	"github.com/vieitesss/recado/internal/testenv"
)

// sent is what send, ask, reply and deliver report about one message.
type sent = remote.Delivered

func TestMain(m *testing.M) {
	os.Unsetenv("REX_SESSION")
	os.Unsetenv("REX_BLOCK")
	if os.Getenv(actAsRelayEnv) != "" {
		actAsRelay()
		return
	}
	cleanup, err := testenv.GuardClipboard()
	if err != nil {
		fmt.Fprintln(os.Stderr, "recado test guard:", err)
		os.Exit(1)
	}
	code := m.Run()
	cleanup()
	if build.dir != "" {
		_ = os.RemoveAll(build.dir)
	}
	os.Exit(code)
}

// hermeticEnv returns the process environment without harness session
// variables, so child recado processes resolve identity only from what a test
// sets explicitly.
func hermeticEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case name == "RECADO_HARNESS", name == "RECADO_MANAGER", name == "REX_SESSION", name == "REX_BLOCK",
			strings.HasPrefix(name, "ANTIGRAVITY_"),
			strings.HasPrefix(name, "CODEX_"),
			strings.HasPrefix(name, "CLAUDE_CODE_"),
			name == "CLAUDE_ENV_FILE":
			continue
		}
		out = append(out, kv)
	}
	return out
}

func rexStub(ls string, sessions map[string]string) func(...string) ([]byte, error) {
	return func(args ...string) ([]byte, error) {
		switch {
		case len(args) == 2 && args[0] == "ls" && ls != "":
			return []byte(ls), nil
		case len(args) == 4 && args[0] == "session" && args[1] == "inspect":
			if out, ok := sessions[args[2]]; ok {
				return []byte(out), nil
			}
		}
		return nil, fmt.Errorf("rex %s: not found", strings.Join(args, " "))
	}
}

func testMachines(t *testing.T) *machine.Registry {
	t.Helper()
	return &machine.Registry{Path: filepath.Join(t.TempDir(), "recado", "machines.toml"), Kinds: machine.DefaultKinds()}
}

func testRelayStarter(string) error { return nil }

func newTestApp(t *testing.T, queues bool) (*app, *harness.Fake) {
	t.Helper()
	t.Setenv("RECADO_HARNESS", "")
	t.Setenv("RECADO_MANAGER", "")
	fake := &harness.Fake{Dir: t.TempDir(), Queue: queues}
	return &app{
		Root:       filepath.Join(t.TempDir(), "state"),
		Harnesses:  harness.Set{fake},
		Machines:   testMachines(t),
		startRelay: testRelayStarter,
	}, fake
}

func exec(t *testing.T, a *app, stdin string, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd(a)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func mustExec(t *testing.T, a *app, stdin string, args ...string) string {
	t.Helper()
	out, err := exec(t, a, stdin, args...)
	if err != nil {
		t.Fatalf("recado %s: %v", strings.Join(args, " "), err)
	}
	return out
}

func decode[T any](t *testing.T, data string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(data), &v); err != nil {
		t.Fatalf("decode %q: %v", data, err)
	}
	return v
}

func startSession(t *testing.T, a *app, id string) {
	t.Helper()
	t.Setenv("RECADO_ADDR", id)
	mustExec(t, a, "", "hook", "fake", "session-start")
}

func TestWhoami(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("FAKE_AGENT_ID", "")

	t.Setenv("RECADO_ADDR", "asker")
	out, err := exec(t, a, "", "whoami")
	if err != nil || exitCode(err) != 0 {
		t.Errorf("whoami: exit %d, want 0 (err %v)", exitCode(err), err)
	}
	if got := strings.TrimSpace(out); got != "recado://local/asker" {
		t.Errorf("whoami = %q, want recado://local/asker", got)
	}

	t.Setenv("RECADO_ADDR", "")
	t.Setenv("FAKE_AGENT_ID", "detected-1")
	if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/detected-1" {
		t.Errorf("whoami = %q, want the harness-detected address", got)
	}
	if out := strings.TrimSpace(mustExec(t, a, "", "whoami", "--json")); !strings.Contains(out, `"agent": "detected-1"`) {
		t.Errorf("whoami --json = %s", out)
	}
	if out := strings.TrimSpace(mustExec(t, a, "", "--json", "whoami")); !strings.Contains(out, `"agent": "detected-1"`) {
		t.Errorf("recado --json whoami = %s", out)
	}

	t.Setenv("FAKE_AGENT_ID", "")
	if _, err := exec(t, a, "", "whoami"); exitCode(err) != 2 {
		t.Errorf("whoami with no address: exit %d, want 2 (err %v)", exitCode(err), err)
	}
}

func TestSendStoresForBusyAgentAndDrainDelivers(t *testing.T) {
	a, fake := newTestApp(t, false)
	startSession(t, a, "worker")
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "fake", "turn-start")

	t.Setenv("RECADO_ADDR", "asker")
	short := strings.TrimSpace(mustExec(t, a, "", "ask", "worker", "which branch?", "--meta", "item=login"))

	if pushes, err := fake.Pushes(); err != nil || len(pushes) != 0 {
		t.Fatalf("pushed while busy = %d, %v; want none", len(pushes), err)
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" stored" {
		t.Errorf("status = %q, want %q", got, short+" stored")
	}

	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "fake", "turn-end")
	pushes, err := fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 1 || pushes[0].Body != "which branch?" || pushes[0].Kind != "question" {
		t.Fatalf("pushed = %+v, want the question", pushes)
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" queued" {
		t.Errorf("status after drain = %q, want queued", got)
	}

	mustExec(t, a, "", "hook", "fake", "turn-end")
	if pushes, err := fake.Pushes(); err != nil || len(pushes) != 1 {
		t.Fatalf("pushes after second drain = %d, %v; want 1", len(pushes), err)
	}

	mustExec(t, a, "", "hook", "fake", "turn-start")
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" read" {
		t.Errorf("status after turn start = %q, want read", got)
	}
}

func TestSendPushesToLiveQueueingHarness(t *testing.T) {
	a, fake := newTestApp(t, true)
	startSession(t, a, "worker")
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "fake", "turn-start")

	t.Setenv("RECADO_ADDR", "asker")
	out := mustExec(t, a, "", "send", "recado://local/worker", "hi", "--kind", "complete", "--meta", "report=.agents/reports/x.md", "--json")
	got := decode[sent](t, out)
	if got.Short == "" || !got.Pushed || got.To != "recado://local/worker" {
		t.Errorf("send --json = %+v", got)
	}
	pushes, err := fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 1 || pushes[0].Meta["report"] != ".agents/reports/x.md" || pushes[0].Kind != "complete" {
		t.Fatalf("pushed = %+v, want the complete message", pushes)
	}
}

func TestSendReadsStdin(t *testing.T) {
	a, fake := newTestApp(t, true)
	startSession(t, a, "worker")
	t.Setenv("RECADO_ADDR", "asker")
	mustExec(t, a, "a body\nfrom stdin\n", "send", "worker", "-")
	pushes, err := fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 1 || pushes[0].Body != "a body\nfrom stdin" {
		t.Fatalf("pushed = %+v, want the stdin body", pushes)
	}
}

func TestRepliesReachTheRightAsker(t *testing.T) {
	a, fake := newTestApp(t, true)
	startSession(t, a, "worker")
	startSession(t, a, "asker-a")
	startSession(t, a, "asker-b")

	type question struct{ id, short string }
	ask := func(asker, body string) question {
		t.Setenv("RECADO_ADDR", asker)
		out := decode[sent](t, mustExec(t, a, "", "ask", "worker", body, "--meta", "item="+asker, "--json"))
		return question{id: out.ID, short: out.Short}
	}
	qA := ask("asker-a", "a asks")
	qB := ask("asker-b", "b asks")
	if qA.short == qB.short {
		t.Fatalf("both questions got short id %q", qA.short)
	}

	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "reply", qA.short, "answer a")
	mustExec(t, a, "", "reply", qB.short, "answer b")

	type inbox struct {
		Messages []message `json:"messages"`
	}
	answers := map[string]inbox{}
	for _, asker := range []string{"asker-a", "asker-b"} {
		t.Setenv("RECADO_ADDR", asker)
		answers[asker] = decode[inbox](t, mustExec(t, a, "", "inbox", "--peek", "--json"))
	}
	for _, c := range []struct {
		asker, body string
		q           question
	}{{"asker-a", "answer a", qA}, {"asker-b", "answer b", qB}} {
		msgs := answers[c.asker].Messages
		if len(msgs) != 1 {
			t.Fatalf("%s has %d messages, want one answer", c.asker, len(msgs))
		}
		answer := msgs[0].Envelope
		if answer.Body != c.body || answer.Kind != "answer" {
			t.Errorf("%s got %q (%s), want %q", c.asker, answer.Body, answer.Kind, c.body)
		}
		if answer.To.String() != "recado://local/"+c.asker {
			t.Errorf("%s answer went to %s", c.asker, answer.To)
		}
		if answer.ReplyTo != c.q.id {
			t.Errorf("%s answer reply_to = %s, want %s", c.asker, answer.ReplyTo, c.q.id)
		}
		if answer.Meta["item"] != c.asker {
			t.Errorf("%s answer meta = %v, want the question's meta copied", c.asker, answer.Meta)
		}
	}

	pushes, err := fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 4 {
		t.Errorf("harness saw %d pushes, want 4", len(pushes))
	}
}

func TestInboxClaimPeekAndFilter(t *testing.T) {
	a, _ := newTestApp(t, false)
	startSession(t, a, "worker")
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "fake", "turn-start")
	t.Setenv("RECADO_ADDR", "asker")
	short := strings.TrimSpace(mustExec(t, a, "", "ask", "worker", "q", "--meta", "item=login"))
	t.Setenv("RECADO_ADDR", "worker")

	peeked := mustExec(t, a, "", "inbox", "--peek")
	if !strings.Contains(peeked, "[recado] from asker · question · item=login (id "+short+")") {
		t.Errorf("inbox --peek = %q", peeked)
	}
	if !strings.Contains(peeked, `reply with: recado reply `+short) {
		t.Errorf("inbox --peek lost the reply hint: %q", peeked)
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); !strings.HasSuffix(got, " stored") {
		t.Errorf("status after peek = %q, want still stored", got)
	}

	if got := strings.TrimSpace(mustExec(t, a, "", "inbox", "--meta", "item=other")); got != "" {
		t.Errorf("inbox --meta item=other = %q, want nothing", got)
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "inbox", "--as", "worker")); !strings.Contains(got, "which") && !strings.Contains(got, "q") {
		t.Errorf("inbox --as worker = %q", got)
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); !strings.HasSuffix(got, " queued") {
		t.Errorf("status after inbox = %q, want queued: inbox claimed it", got)
	}

	mustExec(t, a, "", "hook", "fake", "turn-start")
	if got := strings.TrimSpace(mustExec(t, a, "", "inbox")); got != "" {
		t.Errorf("inbox lists read messages by default: %q", got)
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "inbox", "--all")); !strings.Contains(got, "q") {
		t.Errorf("inbox --all = %q, want the read message", got)
	}
}

func TestDrainPrintsWhatItCouldNotPush(t *testing.T) {
	a, _ := newTestApp(t, false)
	startSession(t, a, "worker")
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "fake", "turn-start")
	t.Setenv("RECADO_ADDR", "asker")
	short := strings.TrimSpace(mustExec(t, a, "", "ask", "worker", "q"))

	setAgentPID(t, a, "worker", 0)
	t.Setenv("RECADO_ADDR", "worker")
	out := mustExec(t, a, "", "hook", "fake", "turn-end")
	if !strings.Contains(out, "[recado] from asker · question (id "+short+")") {
		t.Errorf("hook turn-end = %q, want the message the shim must deliver", out)
	}
	if !strings.HasSuffix(strings.TrimSpace(mustExec(t, a, "", "status", short)), " queued") {
		t.Error("a drained message was not claimed")
	}
	if out := mustExec(t, a, "", "hook", "fake", "turn-end"); out != "" {
		t.Errorf("second turn-end printed %q; it must not deliver the message again", out)
	}
}

func TestUnknownNamesExitTwo(t *testing.T) {
	a, _ := newTestApp(t, true)
	startSession(t, a, "worker")
	t.Setenv("RECADO_ADDR", "worker")

	cases := [][]string{
		{"send", "nobody", "hi"},
		{"ask", "nobody", "hi"},
		{"send", "rpi/worker", "hi"},
		{"reply", "abcd", "hi"},
		{"status", "abcd"},
		{"hook", "nope", "session-start"},
		{"hook", "fake", "nope"},
		{"send", "worker"},
		{"inbox", "--as", "rpi/worker"},
	}
	for _, args := range cases {
		if _, err := exec(t, a, "", args...); exitCode(err) != 2 {
			t.Errorf("recado %s: exit %d, want 2 (err %v)", strings.Join(args, " "), exitCode(err), err)
		}
	}
}

func TestNonLocalSenderIsUsageError(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "rpi/sender")
	for _, args := range [][]string{
		{"reply", "abcd", "hi"},
		{"send", "recado+upstream://host/worker", "hi"},
		{"send", "other/worker", "hi"},
	} {
		if _, err := exec(t, a, "", args...); exitCode(err) != 2 {
			t.Errorf("recado %s: exit %d, want 2 (err %v)", strings.Join(args, " "), exitCode(err), err)
		}
	}
}

func TestDeliverFromStdin(t *testing.T) {
	a, fake := newTestApp(t, true)
	startSession(t, a, "worker")
	t.Setenv("RECADO_ADDR", "asker")

	second, err := envelope.New(addr.Local("asker"), addr.Local("worker"), envelope.KindMessage, "second", nil)
	if err != nil {
		t.Fatal(err)
	}
	line, err := second.Line()
	if err != nil {
		t.Fatal(err)
	}
	out := mustExec(t, a, string(line), "deliver", "--json")
	got := decode[struct {
		Delivered []sent `json:"delivered"`
	}](t, out)
	if len(got.Delivered) != 1 || got.Delivered[0].ID != second.ID {
		t.Fatalf("deliver --json = %+v", got)
	}
	if pushes, _ := fake.Pushes(); len(pushes) != 1 {
		t.Errorf("pushes = %d, want 1", len(pushes))
	}

	if _, err := exec(t, a, string(line), "deliver"); err != nil {
		t.Errorf("deliver of a known envelope failed: %v", err)
	}
	if pushes, _ := fake.Pushes(); len(pushes) != 1 {
		t.Errorf("pushes after redelivery = %d, want 1", len(pushes))
	}
	if _, err := exec(t, a, `{"v":1}`, "deliver"); exitCode(err) != 2 {
		t.Errorf("deliver of a broken envelope: exit %d, want 2", exitCode(err))
	}
}

func TestDeliverDoesNotReportStoredMessageWhenASyncFails(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d}`, deadPID))
	line := envelopeLine(t, "worker")
	mustExec(t, a, line, "deliver", "--json")

	a.fsync = func(*os.File) error { return errors.New("sync failed") }
	stdout, stderr, err := execStreams(t, a, line, "deliver", "--json")
	if err == nil || exitCode(err) != 1 {
		t.Fatalf("deliver: exit %d, err %v; want failure", exitCode(err), err)
	}
	if stdout != "" || stderr != "" {
		t.Errorf("deliver printed stdout %q and stderr %q, want nothing reported stored", stdout, stderr)
	}
}

func TestHookRegistersAgent(t *testing.T) {
	a, _ := newTestApp(t, false)
	startSession(t, a, "sub-1")

	out := decode[struct {
		Agents []struct {
			ID      string `json:"id"`
			Harness string `json:"harness"`
			Live    bool   `json:"live"`
			State   string `json:"state"`
		} `json:"agents"`
	}](t, mustExec(t, a, "", "agents", "--json"))
	if len(out.Agents) != 1 {
		t.Fatalf("agents = %+v, want one", out.Agents)
	}
	got := out.Agents[0]
	if got.ID != "sub-1" || got.Harness != "fake" || !got.Live {
		t.Errorf("agents = %+v, want sub-1, fake, live", got)
	}
	if got.State != "" {
		t.Errorf("state = %q, want never reported", got.State)
	}

	t.Setenv("RECADO_ADDR", "sub-1")
	mustExec(t, a, "", "hook", "fake", "turn-start")
	if !strings.Contains(mustExec(t, a, "", "agents"), "busy") {
		t.Error("agents does not show the agent busy")
	}
	mustExec(t, a, "", "hook", "fake", "turn-end")
	if !strings.Contains(mustExec(t, a, "", "agents"), "idle") {
		t.Error("agents does not show the agent idle")
	}
}

func TestAgentsJSONShowsCWD(t *testing.T) {
	a, _ := newTestApp(t, false)
	agentsDir := filepath.Join(a.Root, "agents")
	if err := os.MkdirAll(agentsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	records := map[string]string{
		"with-cwd": `{"harness":"fake","endpoint":"/secret/endpoint.sock","token":"secret-token","pid":1,"cwd":"/work/tree"}`,
		"old":      `{"harness":"fake","endpoint":"/secret/endpoint.sock","token":"secret-token","pid":1}`,
	}
	for id, record := range records {
		if err := os.WriteFile(filepath.Join(agentsDir, id+".json"), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	raw := mustExec(t, a, "", "agents", "--json")
	out := decode[struct {
		Agents []map[string]json.RawMessage `json:"agents"`
	}](t, raw)
	byID := map[string]map[string]json.RawMessage{}
	for _, ag := range out.Agents {
		byID[strings.Trim(string(ag["id"]), `"`)] = ag
	}
	if got := string(byID["with-cwd"]["cwd"]); got != `"/work/tree"` {
		t.Errorf("with-cwd cwd = %s, want \"/work/tree\"", got)
	}
	if byID["old"] == nil {
		t.Fatalf("agents = %s, want a record for old", raw)
	}
	if got, ok := byID["old"]["cwd"]; ok {
		t.Errorf("old record has cwd %s, want the key absent", got)
	}
	for _, private := range []string{"endpoint", "token", "/secret/endpoint.sock", "secret-token"} {
		if strings.Contains(raw, private) {
			t.Errorf("agents --json exposes %q: %s", private, raw)
		}
	}
}

func writeAgent(t *testing.T, a *app, id, record string) {
	t.Helper()
	dir := filepath.Join(a.Root, "agents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
}

func agentsByID(t *testing.T, a *app) map[string]map[string]json.RawMessage {
	t.Helper()
	out := decode[struct {
		Agents []map[string]json.RawMessage `json:"agents"`
	}](t, mustExec(t, a, "", "agents", "--all", "--json"))
	byID := map[string]map[string]json.RawMessage{}
	for _, ag := range out.Agents {
		byID[strings.Trim(string(ag["id"]), `"`)] = ag
	}
	return byID
}

func namedAgent(t *testing.T, a *app, id, name, cwd string, pid int) {
	t.Helper()
	writeAgent(t, a, id, fmt.Sprintf(`{"harness":"fake","pid":%d,"name":%q,"cwd":%q}`, pid, name, cwd))
}

// deadPID is above Linux's and macOS's pid ceilings, so it is never live.
const deadPID = 1 << 22

func TestHookRecordsRexSessionAndBlock(t *testing.T) {
	a, _ := newTestApp(t, false)
	a.rex = rexStub("", map[string]string{"block-2": `{"session_id":"session:def","label":"other"}`})
	t.Setenv("REX_SESSION", "session:abc")
	t.Setenv("REX_BLOCK", "block-1")
	startSession(t, a, "sub-1")

	byID := agentsByID(t, a)
	if got := string(byID["sub-1"]["rex_session"]); got != `"session:abc"` {
		t.Errorf("rex_session = %s, want \"session:abc\"", got)
	}
	if got := string(byID["sub-1"]["rex_block"]); got != `"block-1"` {
		t.Errorf("rex_block = %s, want \"block-1\"", got)
	}

	t.Setenv("REX_SESSION", "")
	t.Setenv("REX_BLOCK", "block-2")
	startSession(t, a, "sub-2")
	a.rex = rexStub("", nil)
	if got := string(agentsByID(t, a)["sub-2"]["rex_session"]); got != `"session:def"` {
		t.Errorf("rex_session = %s, want \"session:def\" looked up from the block", got)
	}

	t.Setenv("REX_SESSION", "")
	t.Setenv("REX_BLOCK", "")
	startSession(t, a, "sub-3")
	for _, key := range []string{"rex_session", "rex_block"} {
		if raw, ok := agentsByID(t, a)["sub-3"][key]; ok {
			t.Errorf("sub-3 records %s=%s with Rex unset", key, raw)
		}
	}
}

func TestAgentsShowRexLabel(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "sub-1", `{"harness":"fake","pid":1,"rex_session":"session:abc"}`)
	writeAgent(t, a, "old", `{"harness":"fake","pid":1}`)
	a.rex = rexStub(`{"sessions":[{"session_id":"session:abc","label":"personal_sb"},{"session_id":"session:def","label":"elsewhere"}]}`, nil)

	text := mustExec(t, a, "", "agents")
	if got := cell(text, "sub-1", "REX"); got != "personal_sb" {
		t.Errorf("agents = %q, want REX personal_sb for sub-1", text)
	}
	byID := agentsByID(t, a)
	if got := string(byID["sub-1"]["rex_label"]); got != `"personal_sb"` {
		t.Errorf("sub-1 rex_label = %s, want \"personal_sb\"", got)
	}
	if got, ok := byID["old"]["rex_label"]; ok {
		t.Errorf("an entry with no rex_session got rex_label %s", got)
	}
}

func TestAgentsResolveRexSessionFromBlock(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "live", `{"harness":"fake","pid":1,"rex_block":"block-1"}`)
	writeAgent(t, a, "gone", fmt.Sprintf(`{"harness":"fake","pid":%d,"rex_block":"block-2"}`, deadPID))
	var asked []string
	stub := rexStub("", map[string]string{
		"block-1": `{"session_id":"session:abc","label":"personal_slots","windows":[]}`,
		"block-2": `{"session_id":"session:def","label":"other"}`,
	})
	a.rex = func(args ...string) ([]byte, error) {
		asked = append(asked, strings.Join(args, " "))
		return stub(args...)
	}

	if got := cell(mustExec(t, a, "", "agents"), "live", "REX"); got != "personal_slots" {
		t.Errorf("live REX = %q, want personal_slots", got)
	}
	byID := agentsByID(t, a)
	if got := string(byID["live"]["rex_session"]); got != `"session:abc"` {
		t.Errorf("live rex_session = %s, want \"session:abc\"", got)
	}
	if got, ok := byID["gone"]["rex_session"]; ok {
		t.Errorf("gone entry got rex_session %s", got)
	}
	for _, call := range asked {
		if strings.Contains(call, "block-2") {
			t.Errorf("listing asked rex about a gone entry's block: %q", call)
		}
	}
	if out := mustExec(t, a, "", "agents", "--rex-session", "personal_slots"); !strings.Contains(out, "live") {
		t.Errorf("agents --rex-session personal_slots = %q, want live", out)
	}
}

func TestAgentsRexLabelFailureIsSilent(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "sub-1", `{"harness":"fake","pid":1,"rex_session":"session:abc"}`)
	writeAgent(t, a, "sub-2", `{"harness":"fake","pid":1,"rex_block":"block-1"}`)
	stubs := map[string]func(...string) ([]byte, error){
		"rex failed":       func(...string) ([]byte, error) { return nil, errors.New("exec: rex: not found") },
		"rex printed junk": func(...string) ([]byte, error) { return []byte("not json"), nil },
	}
	for name, stub := range stubs {
		t.Run(name, func(t *testing.T) {
			a.rex = stub
			if out := mustExec(t, a, "", "agents", "--json"); strings.Contains(out, "rex_label") {
				t.Errorf("agents --json = %s, want no rex_label", out)
			}
			if got, ok := agentsByID(t, a)["sub-2"]["rex_session"]; ok {
				t.Errorf("sub-2 rex_session = %s, want none when rex fails", got)
			}
			out := mustExec(t, a, "", "agents")
			for _, id := range []string{"sub-1", "sub-2"} {
				if cell(out, id, "REX") != "-" {
					t.Errorf("agents = %q, want no rex for %s", out, id)
				}
			}
		})
	}
}

func TestAgentsCallRexOnlyWhenAnEntryHasASession(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "old", `{"harness":"fake","pid":1}`)
	called := false
	a.rex = func(...string) ([]byte, error) { called = true; return nil, nil }
	mustExec(t, a, "", "agents")
	if called {
		t.Error("agents ran rex with no rex_session to resolve")
	}
}

func TestAgentsFilterByRexSession(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "sub-1", `{"harness":"fake","pid":1,"rex_session":"session:abc"}`)
	writeAgent(t, a, "sub-2", `{"harness":"fake","pid":1,"rex_session":"session:def"}`)
	a.rex = rexStub(`{"sessions":[{"session_id":"session:abc","label":"personal_sb"},{"session_id":"session:def","label":"other"}]}`, nil)

	for _, query := range []string{"personal_sb", "session:abc"} {
		out := mustExec(t, a, "", "agents", "--rex-session", query, "--json")
		if !strings.Contains(out, `"sub-1"`) || strings.Contains(out, `"sub-2"`) {
			t.Errorf("agents --rex-session %s --json = %s, want only sub-1", query, out)
		}
		text := mustExec(t, a, "", "agents", "--rex-session", query)
		if !strings.Contains(text, "sub-1") || strings.Contains(text, "sub-2") {
			t.Errorf("agents --rex-session %s = %q, want only sub-1", query, text)
		}
	}
	if out := mustExec(t, a, "", "agents", "--rex-session", "nobody", "--json"); !strings.Contains(out, `"agents": []`) {
		t.Errorf("agents --rex-session nobody --json = %s, want no agents", out)
	}
}

func TestUsageErrorExitCode(t *testing.T) {
	a, _ := newTestApp(t, false)
	if _, err := exec(t, a, "", "nonsense"); exitCode(err) != 2 {
		t.Errorf("unknown command: exit %d, want 2", exitCode(err))
	}
	if _, err := exec(t, a, "", "send", "--nope"); exitCode(err) != 2 {
		t.Errorf("unknown flag: exit %d, want 2", exitCode(err))
	}
	if _, err := exec(t, a, "", "send", "worker", "hi", "--meta", "nometa"); exitCode(err) != 2 {
		t.Errorf("bad --meta: exit %d, want 2", exitCode(err))
	}
}

func TestHookSessionStartRecordsTheEndpoint(t *testing.T) {
	a, _ := newTestApp(t, true)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "fake", "session-start", "--endpoint", "/tmp/recado-pi.sock")

	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	agent, err := st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if agent.Endpoint != "/tmp/recado-pi.sock" {
		t.Errorf("endpoint = %q, want the socket the shim pushed", agent.Endpoint)
	}
}

func setAgentPID(t *testing.T, a *app, id string, pid int) int {
	t.Helper()
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	agent, err := st.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	old := agent.PID
	agent.PID = pid
	if err := st.Register(agent); err != nil {
		t.Fatal(err)
	}
	return old
}

func TestTurnEndJSONCarriesTheTextTheShimDelivers(t *testing.T) {
	a, _ := newTestApp(t, false)
	startSession(t, a, "worker")
	t.Setenv("RECADO_ADDR", "asker")
	short := strings.TrimSpace(mustExec(t, a, "", "send", "worker", "one\ntwo"))

	setAgentPID(t, a, "worker", 0)
	t.Setenv("RECADO_ADDR", "worker")
	out := mustExec(t, a, "", "hook", "fake", "turn-end", "--json")
	got := decode[struct {
		Stored []message `json:"pending"`
	}](t, out)
	if len(got.Stored) != 1 {
		t.Fatalf("turn-end --json stored = %+v, want one message", got.Stored)
	}
	want := "[recado] from asker · message (id " + short + ")\none\ntwo"
	if got.Stored[0].Text != want {
		t.Errorf("stored text = %q, want %q", got.Stored[0].Text, want)
	}
}

type brokenWriter struct{ err error }

func (w brokenWriter) Write([]byte) (int, error) { return 0, w.err }

func TestDrainReleasesMessagesWhenItsOutputFails(t *testing.T) {
	a, fake := newTestApp(t, false)
	startSession(t, a, "worker")
	t.Setenv("RECADO_ADDR", "asker")
	short := strings.TrimSpace(mustExec(t, a, "", "send", "worker", "one"))
	pid := setAgentPID(t, a, "worker", 0)
	t.Setenv("RECADO_ADDR", "worker")

	root := newRootCmd(a)
	root.SetOut(brokenWriter{errors.New("stdout closed")})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"hook", "fake", "turn-end", "--json"})
	if err := root.Execute(); err == nil {
		t.Fatal("hook succeeded though its output failed")
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" stored" {
		t.Fatalf("after the failed output the message is %q, want it stored for a later drain", got)
	}

	setAgentPID(t, a, "worker", pid)
	mustExec(t, a, "", "hook", "fake", "turn-end")
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" queued" {
		t.Fatalf("the next drain left the message %q, want it queued to the agent", got)
	}
	pushes, err := fake.Pushes()
	if err != nil || len(pushes) != 1 {
		t.Fatalf("pushes = %d, %v; want the message handed over exactly once", len(pushes), err)
	}
}

func cell(table, id, column string) string {
	lines := strings.Split(strings.TrimRight(table, "\n"), "\n")
	col := slices.Index(strings.Fields(lines[0]), column)
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) > col && col >= 0 && fields[0] == id {
			return fields[col]
		}
	}
	return ""
}

func lineWith(out, part string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, part) {
			return line
		}
	}
	return ""
}

func TestSkillManagesThePiExtension(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	a := &app{Root: filepath.Join(t.TempDir(), "state"), Harnesses: harness.Set{&harness.Pi{Home: home}}}
	shimPath := filepath.Join(home, ".pi", "agent", "extensions", "recado.ts")

	if out := mustExec(t, a, "", "skill", "setup"); !strings.Contains(lineWith(out, shimPath), "installed") {
		t.Errorf("skill setup = %q, want the Pi extension installed", out)
	}
	data, err := os.ReadFile(shimPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), `// recado-shim: "13"`+"\n") {
		t.Errorf("the installed extension is not version-stamped: %q", string(data[:40]))
	}
	if out := mustExec(t, a, "", "skill", "status"); !strings.Contains(lineWith(out, shimPath), "current") {
		t.Errorf("skill status = %q, want the Pi extension current", out)
	}

	if out := mustExec(t, a, "", "skill", "remove"); !strings.Contains(lineWith(out, shimPath), "removed") {
		t.Errorf("skill remove = %q, want the Pi extension removed", out)
	}
	if _, err := os.Stat(shimPath); !os.IsNotExist(err) {
		t.Errorf("the Pi extension is still there: %v", err)
	}
	if out := mustExec(t, a, "", "skill", "status"); !strings.Contains(lineWith(out, shimPath), "missing") {
		t.Errorf("skill status = %q, want the Pi extension missing", out)
	}
}

func TestSkillRemoveKeepsALinkedExtension(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	a := &app{Root: filepath.Join(t.TempDir(), "state"), Harnesses: harness.Set{&harness.Pi{Home: home}}}
	shimPath := filepath.Join(home, ".pi", "agent", "extensions", "recado.ts")
	linked := filepath.Join(t.TempDir(), "dotfiles", "recado.ts")
	if err := os.MkdirAll(filepath.Dir(shimPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linked, shimPath); err != nil {
		t.Fatal(err)
	}
	mustExec(t, a, "", "skill", "setup")

	out := mustExec(t, a, "", "skill", "remove")
	if !strings.Contains(lineWith(out, shimPath), "symlink") {
		t.Errorf("skill remove = %q, want it to say the symlink stays", out)
	}
	if got, err := os.Readlink(shimPath); err != nil || got != linked {
		t.Errorf("the extension links to %q, %v; want %q kept", got, err, linked)
	}
	if _, err := os.Stat(linked); !os.IsNotExist(err) {
		t.Errorf("the linked extension is still there: %v", err)
	}
}

func TestSkillLeavesAForeignPiExtensionAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	a := &app{Root: filepath.Join(t.TempDir(), "state"), Harnesses: harness.Set{&harness.Pi{Home: home}}}
	shimPath := filepath.Join(home, ".pi", "agent", "extensions", "recado.ts")
	if err := os.MkdirAll(filepath.Dir(shimPath), 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := "export default function () { /* mine */ }\n"
	if err := os.WriteFile(shimPath, []byte(foreign), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := exec(t, a, "", "skill", "setup"); err == nil {
		t.Fatal("skill setup overwrote an extension recado did not install")
	}
	if _, err := exec(t, a, "", "skill", "remove"); err == nil {
		t.Fatal("skill remove deleted an extension recado did not install")
	}
	if got, err := os.ReadFile(shimPath); err != nil || string(got) != foreign {
		t.Errorf("the foreign extension changed: %q, %v", string(got), err)
	}
}

func TestSkillManagesTheOpenCodePlugin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	a := &app{Root: filepath.Join(t.TempDir(), "state"), Harnesses: harness.Set{&harness.OpenCode{Home: home}}}
	pluginPath := filepath.Join(home, ".config", "opencode", "plugins", "recado.js")

	if out := mustExec(t, a, "", "skill", "setup"); !strings.Contains(lineWith(out, pluginPath), "installed") {
		t.Errorf("skill setup = %q, want the OpenCode plugin installed", out)
	}
	data, err := os.ReadFile(pluginPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), `// recado-shim: "14"`+"\n") {
		t.Errorf("the installed plugin is not version-stamped: %q", string(data[:40]))
	}
	if out := mustExec(t, a, "", "skill", "status"); !strings.Contains(lineWith(out, pluginPath), "current") {
		t.Errorf("skill status = %q, want the OpenCode plugin current", out)
	}

	if out := mustExec(t, a, "", "skill", "remove"); !strings.Contains(lineWith(out, pluginPath), "removed") {
		t.Errorf("skill remove = %q, want the OpenCode plugin removed", out)
	}
	if _, err := os.Stat(pluginPath); !os.IsNotExist(err) {
		t.Errorf("the OpenCode plugin is still there: %v", err)
	}
	if out := mustExec(t, a, "", "skill", "status"); !strings.Contains(lineWith(out, pluginPath), "missing") {
		t.Errorf("skill status = %q, want the OpenCode plugin missing", out)
	}
}

func TestSkillLeavesAForeignOpenCodePluginAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	a := &app{Root: filepath.Join(t.TempDir(), "state"), Harnesses: harness.Set{&harness.OpenCode{Home: home}}}
	pluginPath := filepath.Join(home, ".config", "opencode", "plugins", "recado.js")
	if err := os.MkdirAll(filepath.Dir(pluginPath), 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := "export default { id: \"mine\" }\n"
	if err := os.WriteFile(pluginPath, []byte(foreign), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := exec(t, a, "", "skill", "setup"); err == nil {
		t.Fatal("skill setup overwrote a plugin recado did not install")
	}
	if _, err := exec(t, a, "", "skill", "remove"); err == nil {
		t.Fatal("skill remove deleted a plugin recado did not install")
	}
	if got, err := os.ReadFile(pluginPath); err != nil || string(got) != foreign {
		t.Errorf("the foreign plugin changed: %q, %v", string(got), err)
	}
}

func TestAgentsTextShowsNameAndCWD(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	a, _ := newTestApp(t, false)
	namedAgent(t, a, "sub-4123", "sb", filepath.Join(home, "personal", "recado"), os.Getpid())
	namedAgent(t, a, "sub-4188", "sb", "/work/elsewhere", os.Getpid())
	namedAgent(t, a, "old", "", "/work/legacy", deadPID)

	text := mustExec(t, a, "", "agents", "--all")
	for _, want := range []struct{ id, column, value string }{
		{"sub-4123", "NAME", "sb-23"},
		{"sub-4123", "CWD", "~/personal/recado"},
		{"sub-4188", "NAME", "sb-88"},
		{"sub-4188", "CWD", "/work/elsewhere"},
		{"old", "NAME", "-"},
		{"old", "CWD", "/work/legacy"},
	} {
		if got := cell(text, want.id, want.column); got != want.value {
			t.Errorf("%s of %s = %q, want %q in %q", want.column, want.id, got, want.value, text)
		}
	}

	byID := agentsByID(t, a)
	if got := string(byID["sub-4123"]["name"]); got != `"sb-23"` {
		t.Errorf("sub-4123 name = %s, want the displayed form \"sb-23\"", got)
	}
	if got := string(byID["sub-4188"]["name"]); got != `"sb-88"` {
		t.Errorf("sub-4188 name = %s, want the displayed form \"sb-88\"", got)
	}
	if raw, ok := byID["old"]["name"]; ok {
		t.Errorf("nameless entry has name %s, want the key absent", raw)
	}
	if got := string(byID["old"]["cwd"]); got != `"/work/legacy"` {
		t.Errorf("old cwd = %s, want the full path in JSON", got)
	}
}

func TestSessionStartRecordsTheName(t *testing.T) {
	a, _ := newTestApp(t, false)
	root := filepath.Join(t.TempDir(), "sb")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "internal")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	startSession(t, a, "sub-1")

	if got := string(agentsByID(t, a)["sub-1"]["name"]); got != `"sb"` {
		t.Errorf("registry name = %s, want \"sb\" from the git root", got)
	}
}

func TestSendToAgentNameUsesItsID(t *testing.T) {
	a, _ := newTestApp(t, false)
	namedAgent(t, a, "sub-4123", "sb", "/work/recado", os.Getpid())
	t.Setenv("RECADO_ADDR", "manager")

	sent := decode[sent](t, mustExec(t, a, "", "send", "sb", "hi", "--json"))
	if sent.To != "recado://local/sub-4123" {
		t.Errorf("send to sb = %+v, want the resolved id", sent)
	}
	inbox := decode[struct {
		Messages []message `json:"messages"`
	}](t, mustExec(t, a, "", "inbox", "--peek", "--as", "sub-4123", "--json"))
	if len(inbox.Messages) != 1 || inbox.Messages[0].Envelope.To.String() != "recado://local/sub-4123" {
		t.Errorf("inbox = %+v, want one message addressed to sub-4123", inbox.Messages)
	}
}

func TestDeliverToAgentNameUsesItsID(t *testing.T) {
	a, _ := newTestApp(t, false)
	namedAgent(t, a, "sub-4123", "sb", "/work/recado", os.Getpid())
	env, err := envelope.New(addr.Local("manager"), addr.Local("sb"), envelope.KindMessage, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	line, err := env.Line()
	if err != nil {
		t.Fatal(err)
	}
	out := decode[struct {
		Delivered []sent `json:"delivered"`
	}](t, mustExec(t, a, string(line), "deliver", "--json"))
	if len(out.Delivered) != 1 || out.Delivered[0].To != "recado://local/sub-4123" {
		t.Errorf("deliver --json = %+v, want the resolved id", out.Delivered)
	}
}

func TestSendToAmbiguousNameListsMatches(t *testing.T) {
	a, _ := newTestApp(t, false)
	namedAgent(t, a, "sub-4123", "sb", "/work/one", os.Getpid())
	namedAgent(t, a, "sub-4188", "sb", "/work/two", os.Getpid())
	t.Setenv("RECADO_ADDR", "manager")

	_, err := exec(t, a, "", "send", "sb", "hi")
	if exitCode(err) != 2 {
		t.Fatalf("send to an ambiguous name: exit %d, want 2 (%v)", exitCode(err), err)
	}
	for _, want := range []string{"sb-23", "sub-4123", "/work/one", "sb-88", "sub-4188", "/work/two"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("ambiguity error %q does not mention %q", err, want)
		}
	}
	if inbox := decode[struct {
		Messages []message `json:"messages"`
	}](t, mustExec(t, a, "", "inbox", "--peek", "--as", "sub-4123", "--json")); len(inbox.Messages) != 0 {
		t.Errorf("an ambiguous send stored a message: %+v", inbox.Messages)
	}
}

func TestSendToAPrefixOfSeveralGoneAgentsListsMatches(t *testing.T) {
	for _, by := range []struct{ name, query, one, two string }{
		{"prefix", "sub-4", "sub-4123", "sub-4188"},
		{"suffix", "4123", "sub-4123", "old-4123"},
	} {
		t.Run(by.name, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			namedAgent(t, a, by.one, "", "/work/one", deadPID)
			namedAgent(t, a, by.two, "", "/work/two", deadPID)
			t.Setenv("RECADO_ADDR", "manager")

			_, err := exec(t, a, "", "send", by.query, "hi")
			if exitCode(err) != 2 {
				t.Fatalf("send %s: exit %d, want 2 (%v)", by.query, exitCode(err), err)
			}
			for _, want := range []string{"ambiguous", "2 gone agents match", by.one, "/work/one", by.two, "/work/two"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("ambiguity error %q does not mention %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "live") {
				t.Errorf("ambiguity error %q calls gone agents live", err)
			}
		})
	}
}

func TestLocalSendReportsStoredWhenDeliveryFailsAfterStoring(t *testing.T) {
	t.Run("unreadable receipts", func(t *testing.T) {
		a, _ := newTestApp(t, false)
		writeAgent(t, a, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d}`, deadPID))
		dir := filepath.Join(a.Root, "mail", "worker")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "receipts.jsonl"), []byte("garbage\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("RECADO_ADDR", "manager")

		stdout, stderr, err := execStreams(t, a, "", "send", "worker", "hi")
		if err != nil || exitCode(err) != 0 {
			t.Fatalf("send: exit %d, err %v", exitCode(err), err)
		}
		if strings.TrimSpace(stdout) == "" || strings.ContainsAny(stdout, " \t") {
			t.Errorf("stdout = %q, want only the short id", stdout)
		}
		if !strings.Contains(stderr, "warning: message stored") || !strings.Contains(stderr, "receipts") {
			t.Errorf("stderr = %q, want a warning that the message is stored and the receipts failure", stderr)
		}
		inbox, readErr := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
		if readErr != nil || !strings.Contains(string(inbox), "hi") {
			t.Errorf("inbox = %q, %v; want the message stored", inbox, readErr)
		}
	})

	t.Run("message not stored", func(t *testing.T) {
		a, _ := newTestApp(t, false)
		writeAgent(t, a, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d}`, deadPID))
		dir := filepath.Join(a.Root, "mail", "worker")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "inbox.jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("RECADO_ADDR", "manager")

		stdout, _, err := execStreams(t, a, "", "send", "worker", "hi")
		if err == nil || exitCode(err) != 1 {
			t.Fatalf("send: exit %d, err %v; want failure", exitCode(err), err)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want nothing reported sent", stdout)
		}
	})
}

func TestInboxAsMailboxIDWinsOverAnotherAgentsName(t *testing.T) {
	a, _ := newTestApp(t, false)
	namedAgent(t, a, "sub-4123", "collide", "/work/one", os.Getpid())
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	for id, body := range map[string]string{"collide": "mailbox", "sub-4123": "named agent"} {
		env, err := envelope.New(addr.Local("manager"), addr.Local(id), envelope.KindMessage, body, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Append(id, env, false); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("RECADO_ADDR", "manager")

	inbox := decode[struct {
		Messages []message `json:"messages"`
	}](t, mustExec(t, a, "", "inbox", "--peek", "--as", "collide", "--json"))
	if len(inbox.Messages) != 1 || inbox.Messages[0].Envelope.Body != "mailbox" {
		t.Errorf("inbox --as collide = %+v, want the message in mailbox collide", inbox.Messages)
	}
}

func TestInboxAsAgentNameReadsItsMailbox(t *testing.T) {
	a, _ := newTestApp(t, false)
	namedAgent(t, a, "sub-4123", "sb", "/work/recado", os.Getpid())
	t.Setenv("RECADO_ADDR", "manager")
	mustExec(t, a, "", "send", "sub-4123", "hi")

	inbox := decode[struct {
		Messages []message `json:"messages"`
	}](t, mustExec(t, a, "", "inbox", "--peek", "--as", "sb", "--json"))
	if len(inbox.Messages) != 1 || inbox.Messages[0].Envelope.To.String() != "recado://local/sub-4123" {
		t.Errorf("inbox --as sb = %+v, want the message sent to sub-4123", inbox.Messages)
	}
}

func TestInboxAsUnregisteredIDReadsItsMailbox(t *testing.T) {
	a, _ := newTestApp(t, false)
	env, err := envelope.New(addr.Local("manager"), addr.Local("sub-9"), envelope.KindMessage, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("sub-9", env, false); err != nil {
		t.Fatal(err)
	}

	inbox := decode[struct {
		Messages []message `json:"messages"`
	}](t, mustExec(t, a, "", "inbox", "--peek", "--as", "sub-9", "--json"))
	if len(inbox.Messages) != 1 || inbox.Messages[0].Envelope.Body != "hi" {
		t.Errorf("inbox --as sub-9 = %+v, want the message stored for the unregistered id", inbox.Messages)
	}
}

func TestInboxAsUnknownNameWithNoStateDirectoryCreatesNothing(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "manager")
	parent := filepath.Dir(a.Root)
	before := tree(t, parent)

	_, err := exec(t, a, "", "inbox", "--as", "typo")
	if exitCode(err) != 2 || !errors.Is(err, store.ErrUnknownAgent) {
		t.Fatalf("inbox --as typo: exit %d, want 2 with unknown agent (%v)", exitCode(err), err)
	}
	if _, statErr := os.Stat(a.Root); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("state directory stat = %v, want it not created", statErr)
	}
	if after := tree(t, parent); !slices.Equal(before, after) {
		t.Errorf("parent entries = %v, want unchanged from %v", after, before)
	}
}

func TestInboxAsUnknownIDCreatesNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		caller string
		args   []string
	}{
		{"claiming", "manager", []string{"inbox", "--as", "typo"}},
		{"peeking", "manager", []string{"inbox", "--peek", "--as", "typo"}},
		{"caller without identity", "", []string{"inbox", "--as", "typo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			namedAgent(t, a, "sub-4123", "sb", "/work/one", os.Getpid())
			t.Setenv("RECADO_ADDR", tc.caller)
			before := tree(t, a.Root)

			_, err := exec(t, a, "", tc.args...)
			if exitCode(err) != 2 || !errors.Is(err, store.ErrUnknownAgent) {
				t.Errorf("recado %s: exit %d, want 2 with unknown agent (%v)", strings.Join(tc.args, " "), exitCode(err), err)
			}
			if after := tree(t, a.Root); !slices.Equal(before, after) {
				t.Errorf("state = %v, want it unchanged from %v", after, before)
			}
		})
	}
}

func tree(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		paths = append(paths, path)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestInboxAsOwnEmptyMailboxIsReadable(t *testing.T) {
	a, _ := newTestApp(t, false)
	namedAgent(t, a, "manager-1", "", "/work/one", deadPID)
	namedAgent(t, a, "manager-2", "", "/work/two", deadPID)
	for _, own := range []string{"manager", "solo"} {
		t.Setenv("RECADO_ADDR", own)
		if out := mustExec(t, a, "", "inbox", "--as", own, "--json"); strings.Contains(out, "envelope") {
			t.Errorf("inbox --as %s = %q, want no messages", own, out)
		}
	}
}

func TestInboxPeekOwnMissingMailboxCreatesNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"text", []string{"inbox", "--peek", "--all", "--as", "manager"}},
		{"json", []string{"inbox", "--peek", "--all", "--as", "manager", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			namedAgent(t, a, "sub-1", "sb", "/work/one", deadPID)
			t.Setenv("RECADO_ADDR", "manager")
			before := tree(t, a.Root)

			out, err := exec(t, a, "", tc.args...)
			if err != nil {
				t.Fatalf("inbox peek: %v", err)
			}
			if tc.name == "text" {
				if strings.TrimSpace(out) != "" {
					t.Errorf("inbox --peek = %q, want empty", out)
				}
			} else {
				inbox := decode[struct {
					Messages []message `json:"messages"`
				}](t, out)
				if len(inbox.Messages) != 0 {
					t.Errorf("inbox --peek --json = %+v, want no messages", inbox.Messages)
				}
			}
			if after := tree(t, a.Root); !slices.Equal(before, after) {
				t.Errorf("peeking created state: %v, want unchanged from %v", after, before)
			}
		})
	}
}

func TestInboxPeekWithOnlyDeliveryLockCreatesNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"text", []string{"inbox", "--peek", "--all", "--as", "manager"}},
		{"json", []string{"inbox", "--peek", "--all", "--as", "manager", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			st, err := a.store()
			if err != nil {
				t.Fatal(err)
			}
			release, err := st.LockDelivery("manager")
			if err != nil {
				t.Fatal(err)
			}
			release()
			t.Setenv("RECADO_ADDR", "manager")
			before := tree(t, a.Root)

			out, err := exec(t, a, "", tc.args...)
			if err != nil {
				t.Fatalf("inbox peek: %v", err)
			}
			if tc.name == "text" {
				if strings.TrimSpace(out) != "" {
					t.Errorf("inbox --peek = %q, want empty", out)
				}
			} else {
				inbox := decode[struct {
					Messages []message `json:"messages"`
				}](t, out)
				if len(inbox.Messages) != 0 {
					t.Errorf("inbox --peek --json = %+v, want no messages", inbox.Messages)
				}
			}
			if after := tree(t, a.Root); !slices.Equal(before, after) {
				t.Errorf("peeking created state: %v, want unchanged from %v", after, before)
			}
		})
	}
}

func TestInboxAsAmbiguousNameFails(t *testing.T) {
	for _, tc := range []struct {
		name, query, agentName string
		pid                    int
	}{
		{"live agents sharing a Name", "sb", "sb", os.Getpid()},
		{"gone agents sharing a suffix or prefix", "sub-4", "", deadPID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			namedAgent(t, a, "sub-4123", tc.agentName, "/work/one", tc.pid)
			namedAgent(t, a, "sub-4188", tc.agentName, "/work/two", tc.pid)
			fails := func(t *testing.T) {
				t.Helper()
				out, err := exec(t, a, "", "inbox", "--peek", "--as", tc.query)
				if err == nil || exitCode(err) != 2 || !strings.Contains(err.Error(), "sub-4123") || !strings.Contains(err.Error(), "sub-4188") {
					t.Errorf("inbox --as %s: exit %d, output %q: %v", tc.query, exitCode(err), out, err)
				}
			}
			fails(t)

			env, err := envelope.New(addr.Local("manager"), addr.Local(tc.query), envelope.KindMessage, "hi", nil)
			if err != nil {
				t.Fatal(err)
			}
			st, err := a.store()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Append(tc.query, env, false); err != nil {
				t.Fatal(err)
			}
			t.Run("with a mailbox of that name", func(t *testing.T) {
				inbox := decode[struct {
					Messages []message `json:"messages"`
				}](t, mustExec(t, a, "", "inbox", "--peek", "--as", tc.query, "--json"))
				if len(inbox.Messages) != 1 || inbox.Messages[0].Envelope.Body != "hi" {
					t.Errorf("inbox --as %s = %+v, want the message in that mailbox", tc.query, inbox.Messages)
				}
			})

			t.Run("the caller's own exact id", func(t *testing.T) {
				t.Setenv("RECADO_ADDR", tc.query)
				inbox := decode[struct {
					Messages []message `json:"messages"`
				}](t, mustExec(t, a, "", "inbox", "--peek", "--as", tc.query, "--json"))
				if len(inbox.Messages) != 1 || inbox.Messages[0].Envelope.Body != "hi" {
					t.Errorf("inbox --as %s = %+v, want its stored message", tc.query, inbox.Messages)
				}
			})
		})
	}
}

func TestAgentsShowsARetiredSessionGone(t *testing.T) {
	a, fake := newTestApp(t, false)
	fake.Single = true
	startSession(t, a, "old")
	startSession(t, a, "new")

	text := mustExec(t, a, "", "agents", "--all")
	if got := cell(text, "old", "SESSION"); got != "gone" {
		t.Errorf("session of the superseded id = %q, want gone in %q", got, text)
	}
	if got := cell(text, "new", "SESSION"); got != "live" {
		t.Errorf("session of the current id = %q, want live in %q", got, text)
	}
}

func TestAgentsListLiveOnlyUnlessAll(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "idle-1", fmt.Sprintf(`{"harness":"fake","pid":%d,"state":"idle"}`, os.Getpid()))
	writeAgent(t, a, "busy-1", fmt.Sprintf(`{"harness":"fake","pid":%d,"state":"busy"}`, os.Getpid()))
	writeAgent(t, a, "asking-1", fmt.Sprintf(`{"harness":"fake","pid":%d,"state":"asking"}`, os.Getpid()))
	writeAgent(t, a, "quiet-1", fmt.Sprintf(`{"harness":"fake","pid":%d}`, os.Getpid()))
	writeAgent(t, a, "dead-1", fmt.Sprintf(`{"harness":"fake","pid":%d,"state":"busy"}`, deadPID))

	ids := func(args ...string) []string {
		t.Helper()
		got := listAgents(t, mustExec(t, a, "", append([]string{"agents", "--json"}, args...)...))
		var ids []string
		for _, ag := range got.Agents {
			ids = append(ids, ag.ID)
		}
		slices.Sort(ids)
		return ids
	}
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{nil, []string{"asking-1", "busy-1", "idle-1", "quiet-1"}},
		{[]string{"--all"}, []string{"asking-1", "busy-1", "dead-1", "idle-1", "quiet-1"}},
		{[]string{"--state", "idle"}, []string{"idle-1"}},
		{[]string{"--state", "idle", "--all"}, []string{"idle-1"}},
		{[]string{"--state", "busy"}, []string{"busy-1"}},
		{[]string{"--state", "busy", "--all"}, []string{"busy-1"}},
		{[]string{"--state", "asking"}, []string{"asking-1"}},
		{[]string{"--state", "asking", "--all"}, []string{"asking-1"}},
	} {
		if got := ids(tc.args...); !slices.Equal(got, tc.want) {
			t.Errorf("agents %v = %v, want %v", tc.args, got, tc.want)
		}
	}

	text := mustExec(t, a, "", "agents")
	if !strings.HasPrefix(text, "ID ") || cell(text, "dead-1", "SESSION") != "" || cell(text, "quiet-1", "STATE") != "-" {
		t.Errorf("agents text = %q, want a header and the live agents", text)
	}

	all := mustExec(t, a, "", "agents", "--all")
	if cell(all, "dead-1", "SESSION") != "gone" || cell(all, "dead-1", "STATE") != "-" {
		t.Errorf("agents --all = %q, want dead-1 gone with no state", all)
	}
	if raw, ok := agentsByID(t, a)["dead-1"]["state"]; ok {
		t.Errorf("gone agent has state %s in JSON, want the key absent", raw)
	}

	for _, bad := range []string{"gone", "live", "unknown"} {
		_, err := exec(t, a, "", "agents", "--state", bad)
		if exitCode(err) != 2 || !strings.Contains(err.Error(), "busy, asking or idle") {
			t.Errorf("agents --state %s: exit %d: %v", bad, exitCode(err), err)
		}
	}
}

func TestAgentsListNothingPrintsNothing(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "dead-1", fmt.Sprintf(`{"harness":"fake","pid":%d}`, deadPID))
	if out := mustExec(t, a, "", "agents"); out != "" {
		t.Errorf("agents with only gone entries = %q, want nothing", out)
	}
}

func TestDamagedAgentEntryAffectsOnlyThatAgent(t *testing.T) {
	for _, tc := range []struct{ name, record, reason string }{
		{"invalid JSON", "{not json", "invalid character"},
		{"empty file", "", "unexpected end of JSON input"},
		{"bad started", `{"harness":"fake","started":"yesterday"}`, `cannot parse "yesterday"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, fake := newTestApp(t, false)
			// A one-session process makes a session start scan the registry.
			fake.Single = true
			registerNamed(t, a, "sub-4123", "sb", "/work/recado")
			writeAgent(t, a, "broken-77", tc.record)
			t.Setenv("RECADO_ADDR", "asker")

			t.Run("agents lists the others and warns", func(t *testing.T) {
				out, warning, err := execStreams(t, a, "", "agents", "--json")
				if err != nil {
					t.Fatal(err)
				}
				if list := listAgents(t, out).Agents; len(list) != 1 || list[0].ID != "sub-4123" {
					t.Errorf("agents = %+v, want sub-4123 only", list)
				}
				for _, want := range []string{"warning:", "agents/broken-77.json", tc.reason} {
					if !strings.Contains(warning, want) {
						t.Errorf("stderr = %q, want %q", warning, want)
					}
				}
			})
			for _, to := range []struct{ by, query string }{{"name", "sb"}, {"prefix", "sub-4"}, {"exact id", "sub-4123"}} {
				t.Run("send by "+to.by, func(t *testing.T) {
					out := mustExec(t, a, "", "send", to.query, "hello", "--json")
					if got := decode[sent](t, out).To; got != "recado://local/sub-4123" {
						t.Errorf("sent to %s", got)
					}
				})
			}
			t.Run("its own exact id fails with the file's error", func(t *testing.T) {
				_, err := exec(t, a, "", "send", "broken-77", "hello")
				if err == nil || errors.Is(err, store.ErrUnknownAgent) || exitCode(err) != 1 ||
					!strings.Contains(err.Error(), "agents/broken-77.json") || !strings.Contains(err.Error(), tc.reason) {
					t.Errorf("send error = %v, exit = %d", err, exitCode(err))
				}
			})
			t.Run("session start of another agent", func(t *testing.T) {
				startSession(t, a, "newcomer")
				st, err := a.store()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := st.Lookup("newcomer"); err != nil {
					t.Error(err)
				}
			})
			data, err := os.ReadFile(filepath.Join(a.Root, "agents", "broken-77.json"))
			if err != nil || string(data) != tc.record {
				t.Errorf("damaged file = %q, %v; want it left as it was", data, err)
			}
		})
	}
}

// denyAccess removes every permission of path for the rest of the test.
func denyAccess(t *testing.T, path string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads files whatever their mode")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, info.Mode().Perm()) })
}

func TestUnreadableAgentFileAffectsOnlyThatAgent(t *testing.T) {
	a, _ := newTestApp(t, false)
	registerNamed(t, a, "sub-4123", "sb", "/work/recado")
	writeAgent(t, a, "broken-77", "{}")
	denyAccess(t, filepath.Join(a.Root, "agents", "broken-77.json"))
	out, warning, err := execStreams(t, a, "", "agents", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if list := listAgents(t, out).Agents; len(list) != 1 || list[0].ID != "sub-4123" {
		t.Errorf("agents = %+v, want sub-4123 only", list)
	}
	if !strings.Contains(warning, "broken-77.json") || !strings.Contains(warning, "permission denied") {
		t.Errorf("stderr = %q", warning)
	}
}

func TestUnreadableAgentDirectoryStaysAnError(t *testing.T) {
	a, _ := newTestApp(t, false)
	a.Machines = remoteTestRegistry(t)
	registerNamed(t, a, "sub-4123", "sb", "/work/recado")
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	enrollRelay(t, st, "rpi", "sub-4123")
	denyAccess(t, filepath.Join(a.Root, "agents"))
	t.Setenv("RECADO_ADDR", "asker")
	for _, args := range [][]string{{"agents"}, {"send", "sb", "hello"}, {"relay", "rpi"}} {
		if _, err := exec(t, a, "", args...); !errors.Is(err, os.ErrPermission) || exitCode(err) != 1 {
			t.Errorf("recado %v: error = %v, exit = %d", args, err, exitCode(err))
		}
	}
}

// notAFile holds the ways a registry entry can be there and yet not be a file.
var notAFile = []struct {
	name, reason string
	create       func(path string) error
}{
	{"directory", "is a directory", func(path string) error { return os.Mkdir(path, 0o700) }},
	{"looping symlink", "too many levels of symbolic links", func(path string) error { return os.Symlink(path, path) }},
}

func TestAgentEntryThatIsNotAFileAffectsOnlyThatAgent(t *testing.T) {
	for _, tc := range notAFile {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			registerNamed(t, a, "sub-4123", "sb", "/work/recado")
			if err := tc.create(filepath.Join(a.Root, "agents", "broken-77.json")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("RECADO_ADDR", "asker")

			out, warning, err := execStreams(t, a, "", "agents", "--json")
			if err != nil {
				t.Fatal(err)
			}
			if list := listAgents(t, out).Agents; len(list) != 1 || list[0].ID != "sub-4123" {
				t.Errorf("agents = %+v, want sub-4123 only", list)
			}
			for _, want := range []string{"warning:", "broken-77.json", tc.reason} {
				if !strings.Contains(warning, want) {
					t.Errorf("stderr = %q, want %q", warning, want)
				}
			}

			out = mustExec(t, a, "", "send", "sb", "hello", "--json")
			if got := decode[sent](t, out).To; got != "recado://local/sub-4123" {
				t.Errorf("sent to %s", got)
			}

			_, err = exec(t, a, "", "send", "broken-77", "hello")
			if err == nil || errors.Is(err, store.ErrUnknownAgent) || exitCode(err) != 1 ||
				!strings.Contains(err.Error(), "broken-77.json") || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("send error = %v, exit = %d", err, exitCode(err))
			}
		})
	}
}

// A dangling symlink is listed by the directory and gone when read, like an
// entry removed while the registry is being listed.
func TestAgentsSkipsAnEntryThatDisappears(t *testing.T) {
	a, _ := newTestApp(t, false)
	registerNamed(t, a, "sub-4123", "sb", "/work/recado")
	if err := os.Symlink(filepath.Join(a.Root, "nowhere"), filepath.Join(a.Root, "agents", "left-1.json")); err != nil {
		t.Fatal(err)
	}
	out, warning, err := execStreams(t, a, "", "agents", "--json")
	if err != nil || warning != "" {
		t.Fatalf("agents: %v, stderr %q", err, warning)
	}
	if list := listAgents(t, out).Agents; len(list) != 1 || list[0].ID != "sub-4123" {
		t.Errorf("agents = %+v, want sub-4123 only", list)
	}
}

// The mailbox of an agent whose entry is damaged is not read as that of an
// unregistered id.
func TestInboxAsADamagedAgentFails(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "manager")
	registerNamed(t, a, "broken-77", "sb", "/work/recado")
	mustExec(t, a, "", "send", "broken-77", "hi")
	writeAgent(t, a, "broken-77", "{")
	out, err := exec(t, a, "", "inbox", "--peek", "--as", "broken-77")
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "agents/broken-77.json") {
		t.Errorf("inbox --as broken-77: exit %d, output %q: %v", exitCode(err), out, err)
	}
}

func TestSendToOverlongAgentIDIsAnUnknownAddress(t *testing.T) {
	a, _ := newTestApp(t, false)
	registerNamed(t, a, "worker", "worker", "/work/worker")
	t.Setenv("RECADO_ADDR", "worker")
	long := strings.Repeat("a", 300)
	_, err := exec(t, a, "", "send", long, "hello")
	if !errors.Is(err, store.ErrUnknownAgent) || exitCode(err) != 2 {
		t.Fatalf("send to overlong id = %v, exit %d; want unknown agent as usage", err, exitCode(err))
	}
}
