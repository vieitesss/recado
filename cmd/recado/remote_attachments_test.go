package main

import (
	"bytes"
	"errors"
	"os"
	osExec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

const attachmentMessageID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"

func TestRemoteSendWithFilesUsesRealDeliver(t *testing.T) {
	remote, _ := newTestApp(t, false)
	startSession(t, remote, "sub-1")
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	t.Setenv("RECADO_ADDR", "manager")
	local, _ := newTestApp(t, false)
	local.Machines = remoteTestRegistry(t)

	dir := t.TempDir()
	t.Chdir(dir)
	writeAttachment(t, filepath.Join(dir, "report.md"), []byte("REPORT-BODY"))
	writeAttachment(t, filepath.Join(dir, "data", "raw.bin"), []byte{0, 1, 2, 255})

	out := decode[sent](t, mustExec(t, local, "", "send", "recado://rpi/sub-1", "see report", "--file", "report.md", "--file", "data/raw.bin", "--json"))
	if out.ID == "" || out.Short == "" || out.To != "recado://rpi/sub-1" {
		t.Fatalf("send --json = %+v", out)
	}
	if _, err := os.Stat(filepath.Join(local.Root, "files")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sender copied files into its state: err=%v", err)
	}

	msgDir := filepath.Join(remote.Root, "files", out.ID)
	if info, err := os.Stat(msgDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("message files dir = %v, err=%v, want mode 700", info, err)
	}
	reportPath := filepath.Join(msgDir, "report.md")
	rawPath := filepath.Join(msgDir, "raw.bin")
	for _, f := range []struct {
		path string
		want []byte
	}{
		{reportPath, []byte("REPORT-BODY")},
		{rawPath, []byte{0, 1, 2, 255}},
	} {
		info, err := os.Stat(f.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o, want 600", f.path, info.Mode().Perm())
		}
		data, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, f.want) {
			t.Errorf("%s = %v, want %v", f.path, data, f.want)
		}
	}
	if entries, err := os.ReadDir(msgDir); err != nil || len(entries) != 2 {
		t.Fatalf("message files dir = %v, err=%v, want two files", entries, err)
	}
	if stages, err := filepath.Glob(filepath.Join(remote.Root, "files", "."+out.ID+".tmp-*")); err != nil || len(stages) != 0 {
		t.Fatalf("leftover staging dirs = %v, err=%v", stages, err)
	}

	t.Setenv("RECADO_ADDR", "sub-1")
	raw := mustExec(t, remote, "", "inbox", "--peek", "--json")
	if strings.Contains(raw, `"data"`) || strings.Contains(raw, "REPORT-BODY") {
		t.Fatalf("inbox --json leaked attachment bytes: %s", raw)
	}
	inbox := decode[struct {
		Messages []message `json:"messages"`
	}](t, raw)
	if len(inbox.Messages) != 1 {
		t.Fatalf("remote inbox = %+v, want one message", inbox.Messages)
	}
	msg := inbox.Messages[0]
	if msg.Short != out.Short {
		t.Errorf("stored short = %q, want %q", msg.Short, out.Short)
	}
	attachments := msg.Envelope.Attachments
	if len(attachments) != 2 ||
		attachments[0].Name != "report.md" || attachments[0].Path != reportPath || attachments[0].Data != nil ||
		attachments[1].Name != "raw.bin" || attachments[1].Path != rawPath || attachments[1].Data != nil {
		t.Errorf("stored attachments = %+v", attachments)
	}
	if !strings.HasSuffix(msg.Text, "see report\nattached: "+reportPath+"\nattached: "+rawPath) {
		t.Errorf("rendered message = %q, want attached lines after body in order", msg.Text)
	}
	for _, path := range []string{reportPath, rawPath} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("attachment %s disappeared after inbox read: %v", path, err)
		}
	}
}

func assertNoStoredMessages(t *testing.T, remoteRoot string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(remoteRoot, "mail", "sub-1", "inbox.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(data)) != "" {
		t.Fatalf("failed delivery stored messages: %s", data)
	}
}

func TestRemoteSendWithFilesReportsWriteFailure(t *testing.T) {
	remote, _ := newTestApp(t, false)
	startSession(t, remote, "sub-1")
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	t.Setenv("RECADO_ADDR", "manager")
	local, _ := newTestApp(t, false)
	local.Machines = remoteTestRegistry(t)

	blocked := filepath.Join(remote.Root, "files")
	if err := os.WriteFile(blocked, []byte("block"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "note.txt")
	writeAttachment(t, file, []byte("x"))
	_, err := exec(t, local, "", "send", "recado://rpi/sub-1", "hi", "--file", file)
	if err == nil {
		t.Fatal("send succeeded despite files path being a file on the receiver")
	}
	if exitCode(err) != 1 {
		t.Errorf("exit code = %d, want 1 (err %v)", exitCode(err), err)
	}
	assertNoStoredMessages(t, remote.Root)
	if data, err := os.ReadFile(blocked); err != nil || string(data) != "block" {
		t.Fatalf("blocked files path changed: %q, err=%v", data, err)
	}
}

func rawAttachmentLine(t *testing.T, id string, attachments []envelope.Attachment) string {
	t.Helper()
	from, err := addr.Parse("recado+upstream://local/manager")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(from, addr.Local("sub-1"), envelope.KindMessage, "files", nil)
	if err != nil {
		t.Fatal(err)
	}
	env.ID = id
	env.Attachments = attachments
	line, err := env.Line()
	if err != nil {
		t.Fatal(err)
	}
	return string(line) + "\n"
}

func runFakeMachineDeliver(t *testing.T, remoteRoot, stdin string) (string, error) {
	t.Helper()
	prefix := remoteTestRegistry(t).Kinds["fake"]("rpi")
	args := append(append([]string{}, prefix[1:]...), "recado", "deliver", "--json", "--attachments")
	cmd := osExec.Command(prefix[0], args...)
	env := make([]string, 0, len(hermeticEnv())+4)
	for _, kv := range hermeticEnv() {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "RECADO_STATE_DIR", "RECADO_TEST_REMOTE", "RECADO_ADDR", "XDG_CONFIG_HOME":
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"RECADO_TEST_REMOTE=1",
		"RECADO_STATE_DIR="+remoteRoot,
		"XDG_CONFIG_HOME="+t.TempDir(),
		"RECADO_ADDR=",
	)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestRealDeliverRejectsUntrustedAttachments(t *testing.T) {
	cases := []struct {
		name        string
		attachments []envelope.Attachment
		wantError   string
	}{
		{name: "path", attachments: []envelope.Attachment{{Name: "note.txt", Path: "/etc/passwd"}}, wantError: "only the receiving machine decides paths"},
		{name: "empty name", attachments: []envelope.Attachment{{Name: "", Data: []byte("x")}}, wantError: "attachment name is empty"},
		{name: "dot", attachments: []envelope.Attachment{{Name: ".", Data: []byte("x")}}, wantError: "is not a plain file name"},
		{name: "dotdot", attachments: []envelope.Attachment{{Name: "..", Data: []byte("x")}}, wantError: "is not a plain file name"},
		{name: "slash", attachments: []envelope.Attachment{{Name: "dir/file", Data: []byte("x")}}, wantError: "contains a path separator"},
		{name: "backslash", attachments: []envelope.Attachment{{Name: `dir\file`, Data: []byte("x")}}, wantError: "contains a path separator"},
		{name: "control", attachments: []envelope.Attachment{{Name: "bad\nname", Data: []byte("x")}}, wantError: "control characters are not allowed"},
		{name: "case clash", attachments: []envelope.Attachment{{Name: "Report.md", Data: []byte("a")}, {Name: "report.md", Data: []byte("b")}}, wantError: "clashes with"},
		{name: "over limit", attachments: []envelope.Attachment{{Name: "a.bin", Data: bytes.Repeat([]byte("a"), 3<<20)}, {Name: "b.bin", Data: bytes.Repeat([]byte("b"), (2<<20)+1)}}, wantError: "5 MB limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			remote, _ := newTestApp(t, false)
			startSession(t, remote, "sub-1")
			line := rawAttachmentLine(t, attachmentMessageID, tc.attachments)
			out, err := runFakeMachineDeliver(t, remote.Root, line)
			if err == nil {
				t.Fatalf("deliver accepted %s: %s", tc.name, out)
			}
			if !strings.Contains(out, tc.wantError) {
				t.Errorf("deliver error = %q, want %q", out, tc.wantError)
			}
			assertNoStoredMessages(t, remote.Root)
			entries, readErr := os.ReadDir(filepath.Join(remote.Root, "files"))
			if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				t.Fatal(readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("rejected envelope left files: %v", entries)
			}
		})
	}
}

func TestRealDeliverReplacesAttachmentSymlinkWithoutTouchingTarget(t *testing.T) {
	remote, _ := newTestApp(t, false)
	startSession(t, remote, "sub-1")
	filesRoot := filepath.Join(remote.Root, "files")
	if err := os.MkdirAll(filesRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(keep, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(filesRoot, attachmentMessageID)); err != nil {
		t.Fatal(err)
	}
	line := rawAttachmentLine(t, attachmentMessageID, []envelope.Attachment{{Name: "escape.txt", Data: []byte("inside")}})
	out, err := runFakeMachineDeliver(t, remote.Root, line)
	if err != nil {
		t.Fatalf("deliver over symlink path failed: %v: %s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(filesRoot, attachmentMessageID, "escape.txt"))
	if err != nil || string(data) != "inside" {
		t.Fatalf("incoming escape.txt = %q, err=%v, want inside", data, err)
	}
	kept, err := os.ReadFile(keep)
	if err != nil || string(kept) != "untouched" {
		t.Fatalf("symlink target was changed: %q, err=%v", kept, err)
	}
}

func TestRealDeliverDuplicateIDKeepsFiles(t *testing.T) {
	remote, _ := newTestApp(t, false)
	startSession(t, remote, "sub-1")
	first := rawAttachmentLine(t, attachmentMessageID, []envelope.Attachment{{Name: "note.txt", Data: []byte("first")}})
	out, err := runFakeMachineDeliver(t, remote.Root, first)
	if err != nil {
		t.Fatalf("first deliver failed: %v: %s", err, out)
	}
	if !strings.Contains(out, `"delivered"`) {
		t.Fatalf("first deliver output = %s", out)
	}
	second := rawAttachmentLine(t, attachmentMessageID, []envelope.Attachment{{Name: "note.txt", Data: []byte("second")}})
	out, err = runFakeMachineDeliver(t, remote.Root, second)
	if err != nil {
		t.Fatalf("repeat deliver failed: %v: %s", err, out)
	}
	path := filepath.Join(remote.Root, "files", attachmentMessageID, "note.txt")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "first" {
		t.Fatalf("repeat changed attachment to %q, want first", data)
	}
	mailbox, err := os.ReadFile(filepath.Join(remote.Root, "mail", "sub-1", "inbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(mailbox)), "\n")
	if len(lines) != 1 {
		t.Fatalf("mailbox has %d messages after repeat, want 1", len(lines))
	}
	if strings.Contains(lines[0], `"data"`) || !strings.Contains(lines[0], `"path":"`+path+`"`) {
		t.Fatalf("stored message = %s, want path without bytes", lines[0])
	}
	if stages, err := filepath.Glob(filepath.Join(remote.Root, "files", "."+attachmentMessageID+".tmp-*")); err != nil || len(stages) != 0 {
		t.Fatalf("leftover staging dirs = %v, err=%v", stages, err)
	}
}

func TestRealDeliverAttachmentWriteFailureCleansPartialFiles(t *testing.T) {
	remote, _ := newTestApp(t, false)
	startSession(t, remote, "sub-1")
	line := rawAttachmentLine(t, attachmentMessageID, []envelope.Attachment{
		{Name: "first.txt", Data: []byte("written before failure")},
		{Name: strings.Repeat("x", 300), Data: []byte("cannot be a file name")},
	})
	out, err := runFakeMachineDeliver(t, remote.Root, line)
	if err == nil {
		t.Fatalf("deliver succeeded despite bad attachment name: %s", out)
	}
	if !strings.Contains(out, "attachment") {
		t.Errorf("deliver error = %q, want attachment failure", out)
	}
	assertNoStoredMessages(t, remote.Root)
	entries, readErr := os.ReadDir(filepath.Join(remote.Root, "files"))
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("partial files remain: %v", entries)
	}
	if stages, err := filepath.Glob(filepath.Join(remote.Root, "files", "."+attachmentMessageID+".tmp-*")); err != nil || len(stages) != 0 {
		t.Fatalf("leftover staging dirs = %v, err=%v", stages, err)
	}
}
