package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/remote"
)

func writeAttachment(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSendAskReplyWithFilesLocally(t *testing.T) {
	a, fake := newTestApp(t, true)
	startSession(t, a, "worker")
	startSession(t, a, "asker")
	dir := t.TempDir()
	t.Chdir(dir)
	first := filepath.Join(dir, "first.txt")
	second := filepath.Join(dir, "sub", "second.bin")
	writeAttachment(t, first, []byte("PAYLOAD-ALPHA"))
	writeAttachment(t, second, []byte{0, 1, 2, 255})

	t.Setenv("RECADO_ADDR", "asker")
	sendOut := decode[sent](t, mustExec(t, a, "", "send", "worker", "see", "--file", "first.txt", "--file", "sub/second.bin", "--json"))
	if sendOut.Short == "" || sendOut.To != "recado://local/worker" {
		t.Fatalf("send --json = %+v", sendOut)
	}
	texts, err := fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 1 || !strings.HasSuffix(texts[0], "see\nattached: "+first+"\nattached: "+second) {
		t.Fatalf("pushed text = %q, want attachment lines after text in order", texts)
	}
	if _, err := os.Stat(filepath.Join(a.Root, "files")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("same-machine send copied files: err=%v", err)
	}

	t.Setenv("RECADO_ADDR", "worker")
	raw := mustExec(t, a, "", "inbox", "--peek", "--json")
	if strings.Contains(raw, `"data"`) || strings.Contains(raw, "PAYLOAD-ALPHA") {
		t.Fatalf("inbox --json leaked attachment bytes: %s", raw)
	}
	inbox := decode[struct {
		Messages []message `json:"messages"`
	}](t, raw)
	if len(inbox.Messages) != 1 {
		t.Fatalf("worker inbox = %+v, want one message", inbox.Messages)
	}
	msg := inbox.Messages[0]
	if !strings.HasSuffix(msg.Text, "see\nattached: "+first+"\nattached: "+second) {
		t.Errorf("inbox text = %q, want attachment paths in order", msg.Text)
	}
	if len(msg.Envelope.Attachments) != 2 ||
		msg.Envelope.Attachments[0].Name != "first.txt" || msg.Envelope.Attachments[0].Path != first || msg.Envelope.Attachments[0].Data != nil ||
		msg.Envelope.Attachments[1].Name != "second.bin" || msg.Envelope.Attachments[1].Path != second || msg.Envelope.Attachments[1].Data != nil {
		t.Errorf("inbox attachments = %+v", msg.Envelope.Attachments)
	}

	t.Setenv("RECADO_ADDR", "asker")
	askOut := decode[sent](t, mustExec(t, a, "", "ask", "worker", "where?", "--file", "first.txt", "--json"))
	texts, err = fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 2 {
		t.Fatalf("pushes = %d, want 2", len(texts))
	}
	questionText := texts[1]
	attachedAt := strings.Index(questionText, "attached: "+first)
	replyAt := strings.Index(questionText, "reply with: recado reply "+askOut.Short+` "…"`)
	if attachedAt < 0 || replyAt < 0 || !strings.HasPrefix(questionText[strings.Index(questionText, "where?")+len("where?"):], "\nattached: "+first) || attachedAt > replyAt {
		t.Errorf("question text = %q, want attached line after text and before reply line", questionText)
	}

	t.Setenv("RECADO_ADDR", "worker")
	replyOut := decode[sent](t, mustExec(t, a, "", "reply", askOut.Short, "here", "--file", "sub/second.bin", "--json"))
	if replyOut.Short == "" || replyOut.To != "recado://local/asker" {
		t.Fatalf("reply --json = %+v", replyOut)
	}
	texts, err = fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 3 || !strings.HasSuffix(texts[2], "here\nattached: "+second) {
		t.Fatalf("answer text = %q, want attachment line", texts)
	}

	t.Setenv("RECADO_ADDR", "asker")
	raw = mustExec(t, a, "", "inbox", "--peek", "--json")
	if strings.Contains(raw, `"data"`) {
		t.Fatalf("answer inbox --json leaked bytes: %s", raw)
	}
	answerInbox := decode[struct {
		Messages []message `json:"messages"`
	}](t, raw)
	if len(answerInbox.Messages) != 1 {
		t.Fatalf("asker inbox = %+v, want one answer", answerInbox.Messages)
	}
	answer := answerInbox.Messages[0].Envelope
	if answer.ReplyTo != askOut.ID || len(answer.Attachments) != 1 || answer.Attachments[0].Name != "second.bin" || answer.Attachments[0].Path != second || answer.Attachments[0].Data != nil {
		t.Errorf("answer = %+v, want attached second.bin", answer)
	}
	for _, path := range []string{first, second} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("source file %s disappeared: %v", path, err)
		}
	}
	if _, err := exec(t, a, "", "cleanup"); err == nil {
		t.Error("recado cleanup exists; attached files are never deleted")
	}
	if help := mustExec(t, a, "", "deliver", "--help"); strings.Contains(help, "--attachments") {
		t.Errorf("deliver --help shows hidden flag --attachments: %s", help)
	}
}

func TestQueuedAttachmentMessageDrainsWithAttachedLines(t *testing.T) {
	a, fake := newTestApp(t, false)
	startSession(t, a, "worker")
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "fake", "turn-start")
	path := filepath.Join(t.TempDir(), "note.txt")
	writeAttachment(t, path, []byte("x"))

	t.Setenv("RECADO_ADDR", "asker")
	short := decode[sent](t, mustExec(t, a, "", "ask", "worker", "which?", "--file", path, "--json")).Short
	if pushes, err := fake.Pushes(); err != nil || len(pushes) != 0 {
		t.Fatalf("pushed while busy = %d, %v; want none", len(pushes), err)
	}

	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "fake", "turn-end")
	texts, err := fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 1 {
		t.Fatalf("pushed texts = %q, want one", texts)
	}
	if !strings.Contains(texts[0], "which?\nattached: "+path+"\nreply with: recado reply "+short) {
		t.Errorf("drained text = %q, want attached line after text and before reply line", texts[0])
	}

	mustExec(t, a, "", "hook", "fake", "turn-start")
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" read" {
		t.Errorf("status after turn start = %q, want read", got)
	}
}

func TestSenderRejectsBadFilesNamingTheFileAndSendsNothing(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	writeAttachment(t, filepath.Join(dir, "adir", "inside"), []byte("x"))
	unreadable := filepath.Join(dir, "unreadable.txt")
	writeAttachment(t, unreadable, []byte("secret"))
	if err := os.Chmod(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(unreadable, 0o644)
	writeAttachment(t, filepath.Join(dir, "big.bin"), bytes.Repeat([]byte("x"), (5<<20)+1))
	writeAttachment(t, filepath.Join(dir, "part1.bin"), bytes.Repeat([]byte("a"), 3<<20))
	writeAttachment(t, filepath.Join(dir, "part2.bin"), bytes.Repeat([]byte("b"), (2<<20)+1))
	controlFile := filepath.Join(dir, "bad\x01.txt")
	writeAttachment(t, controlFile, []byte("x"))
	writeAttachment(t, filepath.Join(dir, "bad\x02dir", "file.txt"), []byte("x"))

	cases := []struct {
		name      string
		files     []string
		wantError []string
	}{
		{name: "missing", files: []string{"missing.txt"}, wantError: []string{"missing.txt"}},
		{name: "non regular", files: []string{"adir"}, wantError: []string{"adir", "not a regular file"}},
		{name: "oversize", files: []string{"big.bin"}, wantError: []string{"big.bin", "5 MB limit"}},
		{name: "combined oversize", files: []string{"part1.bin", "part2.bin"}, wantError: []string{"part2.bin", "5 MB limit"}},
		{name: "control in file name", files: []string{"bad\x01.txt"}, wantError: []string{"bad", "control character"}},
		{name: "control in path", files: []string{"bad\x02dir/file.txt"}, wantError: []string{"bad", "control character"}},
	}
	if os.Geteuid() != 0 {
		cases = append(cases, struct {
			name      string
			files     []string
			wantError []string
		}{name: "unreadable", files: []string{"unreadable.txt"}, wantError: []string{"unreadable.txt"}})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(t, true)
			t.Setenv("RECADO_ADDR", "asker")
			args := []string{"send", "worker", "hi"}
			for _, file := range tc.files {
				args = append(args, "--file", file)
			}
			_, err := exec(t, a, "", args...)
			if err == nil {
				t.Fatalf("send with %v succeeded", tc.files)
			}
			if exitCode(err) != 1 {
				t.Errorf("exit code = %d, want 1 (err %v)", exitCode(err), err)
			}
			for _, want := range tc.wantError {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing %q", err, want)
				}
			}
			if _, statErr := os.Stat(a.Root); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("failed send created state at %s: err=%v", a.Root, statErr)
			}
		})
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"send", []string{"send", "worker", "hi", "--file", "missing.txt"}},
		{"ask", []string{"ask", "worker", "q?", "--file", "missing.txt"}},
		{"reply", []string{"reply", "v6t7", "answer", "--file", "missing.txt"}},
	} {
		t.Run(tc.name+" missing file", func(t *testing.T) {
			a, _ := newTestApp(t, true)
			t.Setenv("RECADO_ADDR", "asker")
			_, err := exec(t, a, "", tc.args...)
			if err == nil || !strings.Contains(err.Error(), "missing.txt") {
				t.Fatalf("%s = %v, want error naming missing.txt", tc.name, err)
			}
			if _, statErr := os.Stat(a.Root); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("failed %s created state at %s: err=%v", tc.name, a.Root, statErr)
			}
		})
	}
}

func TestAttachmentsToUpstreamTravelInOutbox(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "asker")
	dir := t.TempDir()
	file := filepath.Join(dir, "file.txt")
	writeAttachment(t, file, []byte("payload"))
	if _, err := exec(t, a, "", "send", "recado+upstream://host/manager", "hi", "--file", file); err != nil {
		t.Fatalf("send to upstream with file = %v", err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	askFile := filepath.Join(dir, "ask.bin")
	writeAttachment(t, askFile, []byte{0, 1, 2, 255})
	if _, err := exec(t, a, "", "ask", "recado+upstream://host/manager", "q?", "--file", askFile); err != nil {
		t.Fatalf("ask upstream with file = %v", err)
	}
	if err := os.Remove(askFile); err != nil {
		t.Fatal(err)
	}

	startSession(t, a, "worker")
	from, err := addr.Parse("recado+upstream://host/asker")
	if err != nil {
		t.Fatal(err)
	}
	question, err := envelope.New(from, addr.Local("worker"), envelope.KindQuestion, "q", nil)
	if err != nil {
		t.Fatal(err)
	}
	line, err := question.Line()
	if err != nil {
		t.Fatal(err)
	}
	delivered := decode[struct {
		Delivered []sent `json:"delivered"`
	}](t, mustExec(t, a, string(line)+"\n", "deliver", "--json"))
	if len(delivered.Delivered) != 1 {
		t.Fatalf("deliver = %+v", delivered)
	}
	replyFile := filepath.Join(dir, "answer.txt")
	writeAttachment(t, replyFile, []byte("answer bytes"))
	t.Setenv("RECADO_ADDR", "worker")
	if _, err := exec(t, a, "", "reply", delivered.Delivered[0].Short, "answer", "--file", replyFile); err != nil {
		t.Fatalf("reply upstream with file = %v", err)
	}
	if err := os.Remove(replyFile); err != nil {
		t.Fatal(err)
	}

	// A record without files stays exactly what envelope.Line writes today.
	t.Setenv("RECADO_ADDR", "asker")
	if _, err := exec(t, a, "", "send", "recado+upstream://host/manager", "plain"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(a.Root, "outbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("outbox records = %d, want 4", len(lines))
	}
	wantRecords := []struct {
		body string
		data []byte
	}{
		{"hi", []byte("payload")},
		{"q?", []byte{0, 1, 2, 255}},
		{"answer", []byte("answer bytes")},
		{"plain", nil},
	}
	for i, want := range wantRecords {
		raw := lines[i]
		if strings.Contains(raw, dir) || strings.Contains(raw, `"path"`) {
			t.Fatalf("record %d leaked a local path: %s", i, raw)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["v"]) != "1" {
			t.Fatalf("record %d version = %s, want 1", i, fields["v"])
		}
		env, err := envelope.Decode([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if env.Body != want.body {
			t.Fatalf("record %d body = %q, want %q", i, env.Body, want.body)
		}
		if want.data == nil {
			if len(env.Attachments) != 0 || strings.Contains(raw, "attachments") {
				t.Fatalf("plain record %d carries attachments: %s", i, raw)
			}
			plain, err := env.Line()
			if err != nil {
				t.Fatal(err)
			}
			if string(plain) != raw+"\n" {
				t.Fatalf("plain record = %q, want envelope.Line %q byte-for-byte", raw+"\n", plain)
			}
			continue
		}
		if len(env.Attachments) != 1 || env.Attachments[0].Path != "" || !bytes.Equal(env.Attachments[0].Data, want.data) {
			t.Fatalf("record %d attachments = %+v, want bytes %v and no path", i, env.Attachments, want.data)
		}
	}
}

func TestOlderRecadoAttachmentsFailureAsksToUpdate(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "recado-old")
	script := "#!/bin/sh\nprintf 'unknown flag: --attachments\\n' >&2\nexit 2\n"
	if err := os.WriteFile(old, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &machine.Registry{Path: filepath.Join(dir, "machines.toml"), Kinds: map[string]machine.Kind{
		"old": func(string) []string { return []string{old} },
	}}
	if err := r.Add("rpi", "old", "old-host"); err != nil {
		t.Fatal(err)
	}
	local, _ := newTestApp(t, false)
	local.Machines = r
	t.Setenv("RECADO_ADDR", "manager")
	file := filepath.Join(dir, "x.txt")
	writeAttachment(t, file, []byte("x"))
	_, err := exec(t, local, "", "send", "recado://rpi/sub-1", "hi", "--file", file)
	if err == nil || err.Error() != "update recado on rpi" {
		t.Fatalf("send to old recado = %v, want update recado on rpi", err)
	}
	if exitCode(err) != 1 {
		t.Errorf("exit code = %d, want 1", exitCode(err))
	}
	if _, statErr := os.Stat(filepath.Join(local.Root, "mail")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("old-recado failure stored something locally: err=%v", statErr)
	}

	other := filepath.Join(dir, "recado-other")
	if err := os.WriteFile(other, []byte("#!/bin/sh\nprintf 'invalid input\\n' >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.Kinds["other"] = func(string) []string { return []string{other} }
	if err := r.Add("rpi2", "other", "other-host"); err != nil {
		t.Fatal(err)
	}
	_, err = exec(t, local, "", "send", "recado://rpi2/sub-1", "hi", "--file", file)
	want := `remote recado rejected input on machine "rpi2": invalid input`
	if err == nil || err.Error() != want {
		t.Fatalf("other exit 2 = %v, want %q", err, want)
	}
	if errors.Is(err, remote.ErrRemoteUsage) == false || exitCode(err) != 2 {
		t.Errorf("other exit 2 classified as %v (exit %d)", err, exitCode(err))
	}
}
