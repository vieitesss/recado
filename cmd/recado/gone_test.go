package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

func execStreams(t *testing.T, a *app, stdin string, args ...string) (string, string, error) {
	t.Helper()
	root := newRootCmd(a)
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), errOut.String(), err
}

func TestSendToGoneAgentPrintsNoteOnStderrAndStores(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d}`, deadPID))
	t.Setenv("RECADO_ADDR", "asker")

	stdout, stderr, err := execStreams(t, a, "", "send", "worker", "hi")
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("send to gone agent: exit %d, err %v", exitCode(err), err)
	}
	if got := strings.TrimSpace(stdout); got == "" || strings.Contains(got, "gone") {
		t.Errorf("stdout = %q, want only the short id", stdout)
	}
	if want := "note: recado://local/worker is gone; the message waits for a new session\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	inbox := decode[struct {
		Messages []message `json:"messages"`
	}](t, mustExec(t, a, "", "inbox", "--peek", "--as", "worker", "--json"))
	if len(inbox.Messages) != 1 || inbox.Messages[0].Envelope.Body != "hi" {
		t.Errorf("inbox = %+v, want the stored message", inbox.Messages)
	}
}

func TestSendToLiveAgentHasNoGoneNoteOrField(t *testing.T) {
	a, _ := newTestApp(t, false)
	startSession(t, a, "worker")
	t.Setenv("RECADO_ADDR", "asker")

	stdout, stderr, err := execStreams(t, a, "", "send", "worker", "hi")
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("send to live agent: exit %d, err %v", exitCode(err), err)
	}
	if strings.TrimSpace(stdout) == "" {
		t.Errorf("stdout = %q, want the short id", stdout)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want no note", stderr)
	}

	out := mustExec(t, a, "", "send", "worker", "hi", "--json")
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["gone"]; ok {
		t.Errorf("live send --json has gone field: %s", out)
	}
}

func TestSendToGoneAgentJSONHasGoneField(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d}`, deadPID))
	t.Setenv("RECADO_ADDR", "asker")

	out := mustExec(t, a, "", "send", "worker", "hi", "--json")
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["gone"]) != "true" {
		t.Errorf("gone send --json = %s, want gone true", out)
	}
}

func TestSendToGoneRemoteAgentPrintsNoteAndStoresMessage(t *testing.T) {
	local, remote := remotePair(t)
	writeAgent(t, remote, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d}`, deadPID))

	stdout, stderr, err := execStreams(t, local, "", "send", "rpi/worker", "hi")
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("remote send to gone agent: exit %d, err %v", exitCode(err), err)
	}
	if strings.TrimSpace(stdout) == "" {
		t.Errorf("stdout = %q, want the short id", stdout)
	}
	if want := "note: recado://rpi/worker is gone; the message waits for a new session\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	inbox := decode[struct {
		Messages []message `json:"messages"`
	}](t, mustExec(t, remote, "", "inbox", "--peek", "--as", "worker", "--json"))
	if len(inbox.Messages) != 1 || inbox.Messages[0].Envelope.Body != "hi" {
		t.Errorf("remote inbox = %+v, want the stored message", inbox.Messages)
	}

	out := mustExec(t, local, "", "send", "rpi/worker", "hi", "--json")
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["gone"]) != "true" {
		t.Errorf("remote gone send --json = %s, want gone true", out)
	}
}

func TestSendToUpstreamPrintsNoGoneNote(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "worker")

	stdout, stderr, err := execStreams(t, a, "", "send", "recado+upstream://host/manager", "hi")
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("upstream send: exit %d, err %v", exitCode(err), err)
	}
	if strings.TrimSpace(stdout) == "" {
		t.Errorf("stdout = %q, want the short id", stdout)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want no note", stderr)
	}
}

func TestDeliverJSONReportsGoneRecipient(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d}`, deadPID))
	env, err := envelope.New(addr.Local("asker"), addr.Local("worker"), envelope.KindMessage, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	line, err := env.Line()
	if err != nil {
		t.Fatal(err)
	}
	out := mustExec(t, a, string(line), "deliver", "--json")
	got := decode[struct {
		Delivered []map[string]json.RawMessage `json:"delivered"`
	}](t, out)
	if len(got.Delivered) != 1 || string(got.Delivered[0]["gone"]) != "true" {
		t.Errorf("deliver --json = %s, want gone true", out)
	}
}
