package main

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/store"
)

// listenPi answers as the Pi extension does and reports each text it takes.
func listenPi(t *testing.T) (string, <-chan string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "recado")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "pi.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	texts := make(chan string, 16)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			var line struct{ Text string }
			data, err := bufio.NewReader(conn).ReadBytes('\n')
			if err == nil && json.Unmarshal(data, &line) == nil {
				texts <- line.Text
				_, _ = conn.Write([]byte(`{"ok":true}` + "\n"))
			}
			_ = conn.Close()
		}
	}()
	return sock, texts
}

// A push is acknowledged before the command that made it returns, so what the
// socket took is all there once the command has.
func taken(texts <-chan string) []string {
	var got []string
	for {
		select {
		case text := <-texts:
			got = append(got, text)
		default:
			return got
		}
	}
}

func TestPiSessionStartHandsOverWhatADeadPiHadQueued(t *testing.T) {
	a, _ := newForeignApp(t)
	as := func(harness, addr string) {
		t.Setenv("RECADO_HARNESS", harness)
		t.Setenv("RECADO_ADDR", addr)
	}
	states := func() string {
		t.Helper()
		st, err := a.store()
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := st.Mailbox("pi-worker", store.MailboxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, msg := range msgs {
			got = append(got, msg.Envelope.Body+":"+string(msg.State))
		}
		return strings.Join(got, " ")
	}

	pi := osexec.Command("sleep", "60")
	if err := pi.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = pi.Process.Kill()
		_ = pi.Wait()
	})
	oldSock, oldTexts := listenPi(t)
	as("pi", "pi-worker")
	t.Setenv("RECADO_PID", strconv.Itoa(pi.Process.Pid))
	mustExec(t, a, "", "hook", "pi", "session-start", "--json", "--endpoint", oldSock)
	as("", "asker")
	mustExec(t, a, "", "send", "pi-worker", "first")
	if got := taken(oldTexts); len(got) != 1 {
		t.Fatalf("the first Pi took %q, want the one message", got)
	}

	if err := pi.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = pi.Wait()
	mustExec(t, a, "", "send", "pi-worker", "second")
	if got, want := states(), "first:queued second:stored"; got != want {
		t.Fatalf("after the Pi died: %s, want %s", got, want)
	}

	newSock, newTexts := listenPi(t)
	as("pi", "pi-worker")
	t.Setenv("RECADO_PID", strconv.Itoa(startProcess(t)))
	mustExec(t, a, "", "hook", "pi", "session-start", "--json", "--endpoint", newSock)
	got := taken(newTexts)
	if len(got) != 2 || !strings.Contains(got[0], "first") || !strings.Contains(got[1], "second") {
		t.Fatalf("the next Pi took %q, want first then second", got)
	}
	if got, want := states(), "first:queued second:queued"; got != want {
		t.Errorf("before the turn: %s, want %s", got, want)
	}

	// /new and /reload start a session in the same process.
	mustExec(t, a, "", "hook", "pi", "session-start", "--json", "--endpoint", newSock)
	if got := taken(newTexts); len(got) != 0 {
		t.Errorf("the same Pi took %q again", got)
	}

	mustExec(t, a, "", "hook", "pi", "turn-start", "--json")
	if got, want := states(), "first:read second:read"; got != want {
		t.Errorf("after the turn started: %s, want %s", got, want)
	}
}

func TestPiNewSessionInTheSameProcessReleasesOnlyWhatItReplaces(t *testing.T) {
	a, _ := newForeignApp(t)
	as := func(harness, addr string) {
		t.Setenv("RECADO_HARNESS", harness)
		t.Setenv("RECADO_ADDR", addr)
	}
	states := func() string {
		t.Helper()
		st, err := a.store()
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := st.Mailbox("pi-worker", store.MailboxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, msg := range msgs {
			got = append(got, msg.Envelope.Body+":"+string(msg.State))
		}
		return strings.Join(got, " ")
	}
	pid := startProcess(t)
	oldSock, oldTexts := listenPi(t)
	as("pi", "pi-worker")
	t.Setenv("RECADO_PID", strconv.Itoa(pid))
	mustExec(t, a, "", "hook", "pi", "session-start", "--json", "--endpoint", oldSock)
	as("", "asker")
	mustExec(t, a, "", "send", "pi-worker", "one")
	if got := taken(oldTexts); len(got) != 1 {
		t.Fatalf("the busy Pi took %q, want the one message", got)
	}

	// /reload keeps the runtime and its queue: nothing is pushed again.
	as("pi", "pi-worker")
	t.Setenv("RECADO_PI_SESSION_REASON", "reload")
	mustExec(t, a, "", "hook", "pi", "session-start", "--json", "--endpoint", oldSock)
	if got := taken(oldTexts); len(got) != 0 {
		t.Errorf("/reload pushed %q again, want nothing", got)
	}

	// A shim that reports message-read keeps queued messages unread at turn start.
	t.Setenv("RECADO_PI_REPORTS_READ", "1")
	mustExec(t, a, "", "hook", "pi", "turn-start", "--json")
	if got, want := states(), "one:queued"; got != want {
		t.Errorf("after the turn started: %s, want %s", got, want)
	}

	// /new replaces the session in the same process: the new session takes it.
	newSock, newTexts := listenPi(t)
	as("pi", "pi-worker")
	t.Setenv("RECADO_PI_SESSION_REASON", "new")
	mustExec(t, a, "", "hook", "pi", "session-start", "--json", "--endpoint", newSock)
	got := taken(newTexts)
	if len(got) != 1 || !strings.Contains(got[0], "one") {
		t.Fatalf("the new session took %q, want the queued message once", got)
	}
	if got, want := states(), "one:queued"; got != want {
		t.Errorf("after /new: %s, want %s", got, want)
	}

	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := st.Mailbox("pi-worker", store.MailboxOptions{})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("mailbox = %v, %v", msgs, err)
	}
	mustExec(t, a, "", "hook", "pi", "message-read", "--json", "--message", msgs[0].Envelope.ID)
	if got, want := states(), "one:read"; got != want {
		t.Errorf("after the model took it: %s, want %s", got, want)
	}
}
