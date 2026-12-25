package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

type localOutboxFrame struct {
	Offset   int64           `json:"offset"`
	Envelope json.RawMessage `json:"envelope"`
	CaughtUp bool            `json:"caught_up"`
	OutboxID string          `json:"outbox_id"`
}

// localRecadoScript writes a machine prefix that runs this test binary's
// recado command against a state directory of its own.
func localRecadoScript(t *testing.T, remoteRoot, mode string) (script, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	config := filepath.Join(dir, "config")
	scripts := filepath.Join(dir, "recado-local.sh")
	prelude := ""
	switch mode {
	case "", "normal":
	case "reject-flag":
		prelude = `case " $* " in *" --attachments "*)
	printf 'recado: unknown flag: --attachments\n' >&2
	exit 2
esac
`
	case "strip-flag":
		prelude = `n=$#
i=0
while [ "$i" -lt "$n" ]; do
	arg=$1
	shift
	i=$((i + 1))
	[ "$arg" = "--attachments" ] && continue
	set -- "$@" "$arg"
done
`
	default:
		t.Fatalf("unknown script mode %q", mode)
	}
	body := fmt.Sprintf(`#!/bin/sh
export RECADO_TEST_REMOTE=1
export RECADO_STATE_DIR=%s
export XDG_CONFIG_HOME=%s
export RECADO_ADDR=worker
printf '%%s\n' "$*" >> %s
%s
exec %s -test.run=^TestRemoteDeliverHelper$ -- "$@"
`, shellQuote(remoteRoot), shellQuote(config), shellQuote(calls), prelude, shellQuote(os.Args[0]))
	if err := os.WriteFile(scripts, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return scripts, calls
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func localMachineRegistry(t *testing.T, kind machine.Kind) *machine.Registry {
	t.Helper()
	r := &machine.Registry{
		Path:  filepath.Join(t.TempDir(), "machines.toml"),
		Kinds: map[string]machine.Kind{"local": kind},
	}
	if err := r.Add("rpi", "local", "rpi"); err != nil {
		t.Fatal(err)
	}
	return r
}

func localKind(script string) machine.Kind {
	return func(string) []string { return []string{script} }
}

func runLocalOutbox(t *testing.T, script string, args ...string) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := osexec.CommandContext(ctx, script, append([]string{"recado", "outbox"}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("outbox timed out: %v", ctx.Err())
	}
	if err != nil {
		t.Fatalf("outbox %s: %v (stderr %q)", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String(), stderr.String()
}

func followLocalOutbox(t *testing.T, script string, lines int, args ...string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := osexec.CommandContext(ctx, script, append([]string{"recado", "outbox"}, args...)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := bufio.NewScanner(stdout)
	s.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var got []string
	for len(got) < lines && s.Scan() {
		got = append(got, s.Text())
	}
	cancel()
	_ = cmd.Wait()
	if len(got) != lines {
		t.Fatalf("follow %s wrote %q, want %d lines (stderr %q)", strings.Join(args, " "), got, lines, stderr.String())
	}
	return got
}

func assertLeftOutBody(t *testing.T, body string) {
	t.Helper()
	want := "first text\n\n[recado] attachments left out: \"notes.txt\" (update recado on the receiving machine to receive them)."
	if body != want {
		t.Fatalf("body = %q, want %q", body, want)
	}
}

func TestRealOutboxWithAttachmentsAndRelay(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	startSession(t, local, "manager")
	t.Setenv("RECADO_ADDR", "worker")
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	writeAttachment(t, file, []byte("secret notes"))
	mustExec(t, remote, "", "send", "recado+upstream://"+hostname(t)+"/manager", "first text", "--file", file)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}

	script, calls := localRecadoScript(t, remote.Root, "normal")
	// The real outbox command, with the hidden flag, emits attachment bytes.
	framesOut, stderr := runLocalOutbox(t, script, "--host", hostname(t), "--json", "--attachments")
	if stderr != "" {
		t.Fatalf("outbox stderr = %q", stderr)
	}
	var frame localOutboxFrame
	if err := json.Unmarshal([]byte(strings.TrimSpace(framesOut)), &frame); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(frame.Envelope), `"name":"notes.txt"`) || !strings.Contains(string(frame.Envelope), `"data":"c2VjcmV0IG5vdGVz"`) {
		t.Fatalf("envelope = %s, want notes.txt bytes", frame.Envelope)
	}

	local.Machines = localMachineRegistry(t, localKind(script))
	mustExec(t, local, "", "relay", "rpi")
	st, err := store.Open(local.Root)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := st.Messages("manager")
	if err != nil || len(messages) != 1 {
		t.Fatalf("messages = %+v, %v; want one", messages, err)
	}
	atts := messages[0].Envelope.Attachments
	if len(atts) != 1 || atts[0].Name != "notes.txt" || strings.Contains(messages[0].Envelope.Body, "attachments") {
		t.Fatalf("delivered message = %+v", messages[0].Envelope)
	}
	data, err := os.ReadFile(atts[0].Path)
	if err != nil || string(data) != "secret notes" {
		t.Fatalf("attachment = %q, %v", data, err)
	}
	callsData, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(callsData), "--attachments") {
		t.Fatalf("Relay did not pass --attachments: %q", callsData)
	}
}

func TestRealOutboxWithoutAttachmentsLeavesThemOutForEveryOutputForm(t *testing.T) {
	remote, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "worker")
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	writeAttachment(t, file, []byte("secret notes"))
	host := hostname(t)
	mustExec(t, remote, "", "send", "recado+upstream://"+host+"/manager", "first text", "--file", file)
	mustExec(t, remote, "", "send", "recado+upstream://"+host+"/manager", "later reply")
	storedBefore, err := os.ReadFile(filepath.Join(remote.Root, "outbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	script, _ := localRecadoScript(t, remote.Root, "normal")

	// With the flag, the bytes go out with the same ids and offsets.
	withFlag, _ := runLocalOutbox(t, script, "--host", host, "--json", "--attachments")
	var withFrames []localOutboxFrame
	for _, line := range strings.Split(strings.TrimSpace(withFlag), "\n") {
		var f localOutboxFrame
		if err := json.Unmarshal([]byte(line), &f); err != nil {
			t.Fatal(err)
		}
		withFrames = append(withFrames, f)
	}
	if len(withFrames) != 2 || !strings.Contains(string(withFrames[0].Envelope), `"data"`) {
		t.Fatalf("with flag frames = %+v", withFrames)
	}

	checkFrames := func(label, out string) {
		t.Helper()
		var frames []localOutboxFrame
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			var f localOutboxFrame
			if err := json.Unmarshal([]byte(line), &f); err != nil {
				t.Fatalf("%s frame %q: %v", label, line, err)
			}
			if len(f.Envelope) == 0 {
				continue
			}
			frames = append(frames, f)
		}
		if len(frames) != 2 {
			t.Fatalf("%s frames = %d, want 2", label, len(frames))
		}
		for i, f := range frames {
			if f.Offset != withFrames[i].Offset {
				t.Fatalf("%s frame %d offset = %d, want %d", label, i, f.Offset, withFrames[i].Offset)
			}
			if strings.Contains(string(f.Envelope), `"attachments"`) {
				t.Fatalf("%s frame %d carries attachments: %s", label, i, f.Envelope)
			}
			env, err := envelope.Decode(f.Envelope)
			if err != nil {
				t.Fatal(err)
			}
			if env.ID != envelopeID(t, withFrames[i].Envelope) {
				t.Fatalf("%s frame %d id = %q, want stored id", label, i, env.ID)
			}
			if i == 0 {
				assertLeftOutBody(t, env.Body)
			} else if env.Body != "later reply" {
				t.Fatalf("%s second body = %q", label, env.Body)
			}
		}
	}

	jsonOne, _ := runLocalOutbox(t, script, "--host", host, "--json")
	checkFrames("json one-shot", jsonOne)
	jsonFollow := strings.Join(followLocalOutbox(t, script, 3, "--follow", "--host", host, "--json"), "\n")
	checkFrames("json follow", jsonFollow)

	for _, args := range [][]string{{"--host", host}, {"--follow", "--host", host}} {
		var out string
		if slicesContains(args, "--follow") {
			out = strings.Join(followLocalOutbox(t, script, 2, args...), "\n")
		} else {
			out, _ = runLocalOutbox(t, script, args...)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != 2 {
			t.Fatalf("plain %v lines = %q, want 2", args, lines)
		}
		for i, line := range lines {
			if strings.Contains(line, `"attachments"`) {
				t.Fatalf("plain %v line %d has attachments: %s", args, i, line)
			}
			env, err := envelope.Decode([]byte(line))
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				assertLeftOutBody(t, env.Body)
				if env.ID != envelopeID(t, withFrames[0].Envelope) {
					t.Fatalf("plain first id = %q, want stored id", env.ID)
				}
			} else if env.Body != "later reply" {
				t.Fatalf("plain second body = %q", env.Body)
			}
		}
	}
	storedAfter, err := os.ReadFile(filepath.Join(remote.Root, "outbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(storedBefore, storedAfter) {
		t.Fatalf("outbox output without the flag changed the stored outbox")
	}
}

func slicesContains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func envelopeID(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var env envelope.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	return env.ID
}

func TestOlderRelayHonoursTheLeftOutNote(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	startSession(t, local, "manager")
	t.Setenv("RECADO_ADDR", "worker")
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	writeAttachment(t, file, []byte("secret notes"))
	host := hostname(t)
	mustExec(t, remote, "", "send", "recado+upstream://"+host+"/manager", "first text", "--file", file)
	mustExec(t, remote, "", "send", "recado+upstream://"+host+"/manager", "later reply")

	script, _ := localRecadoScript(t, remote.Root, "strip-flag")
	local.Machines = localMachineRegistry(t, localKind(script))
	mustExec(t, local, "", "relay", "rpi")
	st, err := store.Open(local.Root)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := st.Messages("manager")
	if err != nil || len(messages) != 2 {
		t.Fatalf("messages = %+v, %v; want two", messages, err)
	}
	assertLeftOutBody(t, messages[0].Envelope.Body)
	if len(messages[0].Envelope.Attachments) != 0 {
		t.Fatalf("first message attachments = %+v", messages[0].Envelope.Attachments)
	}
	if messages[1].Envelope.Body != "later reply" {
		t.Fatalf("later body = %q", messages[1].Envelope.Body)
	}
	if _, err := os.Stat(filepath.Join(local.Root, "files")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("older Relay wrote files: %v", err)
	}
}

func TestRelayFallsBackFromAnOlderRemoteAndRetriesFlagEveryPull(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	startSession(t, local, "manager")
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, remote, "", "send", "recado+upstream://"+hostname(t)+"/manager", "first answer")

	script, calls := localRecadoScript(t, remote.Root, "reject-flag")
	local.Machines = localMachineRegistry(t, localKind(script))
	mustExec(t, local, "", "relay", "rpi")
	st, err := store.Open(local.Root)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := st.Messages("manager")
	if err != nil || len(messages) != 1 || messages[0].Envelope.Body != "first answer" {
		t.Fatalf("messages = %+v, %v; want first answer", messages, err)
	}
	relayLog := func() string {
		data, err := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.log"))
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if log := relayLog(); strings.Contains(log, "outbox connection") {
		t.Fatalf("Relay recorded the fallback as a failure: %q", log)
	}
	logCalls := func() []string {
		data, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
	firstCalls := logCalls()
	if len(firstCalls) != 2 || !strings.Contains(firstCalls[0], "--attachments") || strings.Contains(firstCalls[1], "--attachments") {
		t.Fatalf("first pull calls = %q, want flag then fallback without it", firstCalls)
	}

	mustExec(t, remote, "", "send", "recado+upstream://"+hostname(t)+"/manager", "second answer")
	mustExec(t, local, "", "relay", "rpi")
	messages, err = st.Messages("manager")
	if err != nil || len(messages) != 2 || messages[1].Envelope.Body != "second answer" {
		t.Fatalf("messages after second pull = %+v, %v", messages, err)
	}
	secondCalls := logCalls()[len(firstCalls):]
	if len(secondCalls) != 2 || !strings.Contains(secondCalls[0], "--attachments") || strings.Contains(secondCalls[1], "--attachments") {
		t.Fatalf("second pull calls = %q, want the flag retried first", secondCalls)
	}
	if log := relayLog(); strings.Contains(log, "outbox connection") {
		t.Fatalf("Relay recorded the fallback as a failure: %q", log)
	}
}
