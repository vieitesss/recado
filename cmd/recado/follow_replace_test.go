package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	osExec "os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// rejectAttachmentsUntil makes the switchbed's fake ssh behave like a remote
// recado from before #58: it rejects --attachments until marker exists.
func (b *switchbed) rejectAttachmentsUntil(marker string) {
	b.t.Helper()
	dir := filepath.Dir(b.state)
	script := fmt.Sprintf(`#!/bin/sh
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) shift 2 ;;
    *) break ;;
  esac
done
case " $* " in *" --attachments "*)
  if [ ! -e %s ]; then
    printf 'unknown flag: --attachments\n' >&2
    exit 2
  fi
esac
export XDG_STATE_HOME=%q-"$1"
shift 2
unset RECADO_STATE_DIR
exec %q "$@"
`, shellQuote(marker), filepath.Join(dir, "remote"), builtRecado(b.t))
	if err := writeExecutable(filepath.Join(dir, "ssh"), []byte(script), 0o700); err != nil {
		b.t.Fatal(err)
	}
}

// envWith replaces or removes variables from env. A value of "" sets an empty
// variable, which for recado's state lookup means unset.
func envWith(env []string, changes map[string]string) []string {
	out := make([]string, 0, len(env)+len(changes))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if _, ok := changes[name]; ok {
			continue
		}
		out = append(out, kv)
	}
	for name, value := range changes {
		out = append(out, name+"="+value)
	}
	return out
}

// remoteEnv is the environment a command over this switchbed's fake ssh sees
// for target.
func (b *switchbed) remoteEnv(target string) []string {
	dir := filepath.Dir(b.state)
	return envWith(b.env, map[string]string{
		"RECADO_STATE_DIR": "",
		"XDG_STATE_HOME":   filepath.Join(dir, "remote") + "-" + target,
	})
}

func (b *switchbed) selfID() string {
	b.t.Helper()
	r := machine.Registry{
		Path:  filepath.Join(filepath.Dir(b.state), "config", "recado", "machines.toml"),
		Kinds: machine.DefaultKinds(),
	}
	id, err := r.SelfID()
	if err != nil {
		b.t.Fatal(err)
	}
	return id
}

type followProc struct {
	pid  int
	args string
}

// outboxFollows lists processes following the Outbox of the installation with
// self id. The id is unique to this switchbed, so other follows are ignored.
func outboxFollows(id string) []followProc {
	out, err := osExec.Command("ps", "-ww", "-axo", "pid=,args=").Output()
	if err != nil {
		return nil
	}
	var found []followProc
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSpace(line)
		pidField, args, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(pidField)
		if err != nil {
			continue
		}
		args = strings.TrimSpace(args)
		if !strings.Contains(args, " outbox --follow ") || !strings.Contains(args, " --host "+id) {
			continue
		}
		found = append(found, followProc{pid: pid, args: args})
	}
	return found
}

func findFollow(id string, attachments bool) (followProc, bool) {
	for _, p := range outboxFollows(id) {
		if strings.Contains(p.args, " --attachments") == attachments {
			return p, true
		}
	}
	return followProc{}, false
}

// replyWithFile has the remote agent "worker" answer the local agent with a
// file.
func (b *switchbed) replyWithFile(to, body, file string) {
	b.t.Helper()
	host := hostname(b.t)
	ssh := filepath.Join(filepath.Dir(b.state), "ssh")
	cmd := osExec.Command(ssh, "rpi", "recado", "send", "recado+upstream://"+host+"/"+to, body, "--file", file)
	cmd.Env = append(slices.Clone(b.env), "RECADO_ADDR=worker")
	if out, err := cmd.CombinedOutput(); err != nil {
		b.t.Fatalf("remote reply with file %q: %v: %s", body, err, out)
	}
}

// An updated remote ends the old outbox follow, so the next Relay connects
// with a follow that reads attachments.
func TestUpdateElsewhereEndsTheOldFollowAndKeepsAttachments(t *testing.T) {
	t.Parallel()
	b := newSwitchbed(t)
	marker := filepath.Join(filepath.Dir(b.state), "remote-updated")
	b.rejectAttachmentsUntil(marker)
	b.enroll(store.Agent{ID: "manager"})
	b.startRelay(b.newBin)
	b.reply("manager", "before")
	b.waitFor("the reply before the update", func() bool { return len(b.bodies("manager")) == 1 })
	id := b.selfID()
	if _, ok := findFollow(id, false); !ok {
		t.Fatal("no follow without --attachments before the update")
	}

	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := osExec.Command(b.newBin, "skill", "setup")
	cmd.Env = b.remoteEnv("rpi")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("remote setup: %v: %s", err, out)
	}
	if !strings.Contains(string(out), "Outbox") || !strings.Contains(string(out), "ended") {
		t.Errorf("remote setup output lacks the ended outbox line:\n%s", out)
	}
	b.waitFor("the relay to reconnect with a follow reading attachments", func() bool {
		_, ok := findFollow(id, true)
		return ok
	})

	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	writeAttachment(t, file, []byte("kept intact"))
	b.replyWithFile("manager", "with file", file)
	b.waitFor("the reply with a file", func() bool { return len(b.bodies("manager")) == 2 })
	msgs, err := b.local.Messages("manager")
	if err != nil {
		t.Fatal(err)
	}
	last := msgs[len(msgs)-1].Envelope
	if last.Body != "with file" {
		t.Errorf("reply body = %q, want the file's message without a left-out note", last.Body)
	}
	if len(last.Attachments) != 1 || last.Attachments[0].Name != "notes.txt" {
		t.Fatalf("reply attachments = %+v, want notes.txt", last.Attachments)
	}
	data, err := os.ReadFile(last.Attachments[0].Path)
	if err != nil || string(data) != "kept intact" {
		t.Errorf("attachment = %q, %v, want kept intact", data, err)
	}
}

// startFollow starts a follow process and returns the lines it prints.
func startFollow(t *testing.T, bin string, env []string, args ...string) (*osExec.Cmd, <-chan string) {
	t.Helper()
	cmd := osExec.Command(bin, args...)
	cmd.Env = env
	cmd.Stderr = io.Discard
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	lines := make(chan string, 16)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	return cmd, lines
}

// waitForFollowLine waits until the follow prints a line with body.
func waitForFollowLine(t *testing.T, lines <-chan string, what, body string) {
	t.Helper()
	deadline := time.After(replaceWait)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("%s ended before reading %q", what, body)
			}
			if strings.Contains(line, body) {
				return
			}
		case <-deadline:
			t.Fatalf("%s did not read its new message %q", what, body)
		}
	}
}

// Setup ends only follows of its own state directory that stream JSON, and
// leaves alone a JSON follow of another state, a follow without --json, and an
// outbox without --follow.
func TestSetupLeavesForeignAndNonJSONFollowsAndOneShotAlone(t *testing.T) {
	t.Parallel()
	b := newSwitchbed(t)

	other := t.TempDir()
	foreign, foreignLines := startFollow(t, b.newBin,
		envWith(b.env, map[string]string{"RECADO_STATE_DIR": other}),
		"outbox", "--host", "rpi", "--follow", "--json")
	b.waitFor("the foreign follow to start", func() bool {
		return strings.Contains(commandLine(foreign.Process.Pid), "outbox --host rpi --follow --json")
	})
	local, localLines := startFollow(t, b.newBin, b.env,
		"outbox", "--host", "rpi", "--follow")
	b.waitFor("the follow without --json to start", func() bool {
		return strings.HasSuffix(commandLine(local.Process.Pid), "outbox --host rpi --follow")
	})

	lock, err := store.LockFile(filepath.Join(b.state, "outbox.jsonl"), os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Unlock(lock)
	oneShot := osExec.Command(b.newBin, "outbox", "--host", "rpi", "--json")
	oneShot.Env = b.env
	oneShot.Stdout = io.Discard
	oneShot.Stderr = io.Discard
	if err := oneShot.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- oneShot.Wait() }()
	t.Cleanup(func() { _ = oneShot.Process.Kill() })
	b.waitFor("the one-shot outbox to start", func() bool {
		return strings.Contains(commandLine(oneShot.Process.Pid), "outbox --host rpi --json")
	})

	out := b.run(b.newBin, "skill", "setup")
	if strings.Contains(out, "Outbox") || strings.Contains(out, "warning") {
		t.Errorf("setup output:\n%s", out)
	}

	// The one-shot outbox was still blocked on outbox.jsonl; releasing it lets
	// it end normally, not by a signal.
	store.Unlock(lock)
	select {
	case err := <-waited:
		if err != nil {
			t.Errorf("the one-shot outbox ended with %v", err)
		}
	case <-time.After(replaceWait):
		t.Fatal("the one-shot outbox did not end")
	}

	// A follow of another state still reads its own Outbox.
	send := osExec.Command(b.newBin, "send", "recado+upstream://rpi/manager", "foreign-after")
	send.Env = envWith(b.env, map[string]string{"RECADO_STATE_DIR": other, "RECADO_ADDR": "worker"})
	if out, err := send.CombinedOutput(); err != nil {
		t.Fatalf("foreign send: %v: %s", err, out)
	}
	waitForFollowLine(t, foreignLines, "the foreign follow", "foreign-after")

	// A follow without --json of this state still reads its Outbox.
	send = osExec.Command(b.newBin, "send", "recado+upstream://rpi/manager", "local-after")
	send.Env = envWith(b.env, map[string]string{"RECADO_ADDR": "worker"})
	if out, err := send.CombinedOutput(); err != nil {
		t.Fatalf("local send: %v: %s", err, out)
	}
	waitForFollowLine(t, localLines, "the follow without --json", "local-after")
}

// A symlinked state directory is the same state directory.
func TestSetupEndsFollowThroughSymlinkedStateDirectory(t *testing.T) {
	t.Parallel()
	b := newSwitchbed(t)
	link := filepath.Join(filepath.Dir(b.state), "state-link")
	if err := os.Symlink(b.state, link); err != nil {
		t.Fatal(err)
	}
	follow := osExec.Command(b.newBin, "outbox", "--host", "rpi", "--follow", "--json")
	follow.Env = b.env
	follow.Stdout = io.Discard
	follow.Stderr = io.Discard
	if err := follow.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- follow.Wait() }()
	t.Cleanup(func() { _ = follow.Process.Kill() })
	b.waitFor("the follow to start", func() bool {
		return strings.Contains(commandLine(follow.Process.Pid), "outbox --host rpi --follow --json")
	})

	cmd := osExec.Command(b.newBin, "skill", "setup")
	cmd.Env = envWith(b.env, map[string]string{"RECADO_STATE_DIR": link})
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("setup: %v: %s", err, out)
	}
	if !strings.Contains(string(out), "Outbox") || !strings.Contains(string(out), "ended") {
		t.Errorf("setup output lacks the ended outbox line:\n%s", out)
	}
	select {
	case err := <-waited:
		var exit *osExec.ExitError
		if !errors.As(err, &exit) || !exit.ProcessState.Sys().(syscall.WaitStatus).Signaled() ||
			exit.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM {
			t.Errorf("follow ended with %v, want SIGTERM", err)
		}
	case <-time.After(replaceWait):
		t.Fatal("setup did not end the follow")
	}
}
