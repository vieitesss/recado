package harness

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

// socketDir is a short temporary directory: a unix socket path is limited to
// about a hundred bytes, which t.TempDir() can exceed.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "recado")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func collect(t *testing.T, sock string) <-chan []string {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	lines := make(chan []string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			lines <- nil
			return
		}
		defer conn.Close()
		var got []string
		reader := bufio.NewReader(conn)
		for {
			line, err := reader.ReadString('\n')
			if line = strings.TrimSuffix(line, "\n"); line != "" {
				got = append(got, line)
				_, _ = conn.Write([]byte(`{"ok":true}` + "\n"))
			}
			if err != nil {
				break
			}
		}
		lines <- got
	}()
	return lines
}

func onlyText(t *testing.T, line string) string {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("socket line %q is not JSON: %v", line, err)
	}
	if len(got) != 1 {
		t.Fatalf("socket line %q carries %d fields, want only text", line, len(got))
	}
	text, ok := got["text"].(string)
	if !ok {
		t.Fatalf("socket line %q has no text", line)
	}
	return text
}

func TestPiPushWritesTheTextItIsGiven(t *testing.T) {
	sock := filepath.Join(socketDir(t), "pi.sock")
	lines := collect(t, sock)
	agent := store.Agent{ID: "worker", Harness: "pi", Endpoint: sock}
	want := "[recado] from asker · message (id v6t7)\nline one\nline two"
	if err := (&Pi{}).Push(agent, Outgoing{Text: want}); err != nil {
		t.Fatal(err)
	}

	got := <-lines
	if len(got) != 1 {
		t.Fatalf("socket received %d lines, want one per push: %q", len(got), got)
	}
	if text := onlyText(t, got[0]); text != want {
		t.Errorf("socket text =\n%s\nwant\n%s", text, want)
	}
}

func TestPiPushFailsInsteadOfDropping(t *testing.T) {
	if err := (&Pi{}).Push(store.Agent{ID: "worker", Harness: "pi"}, Outgoing{Text: "hi"}); err == nil || !strings.Contains(err.Error(), "endpoint") {
		t.Fatalf("Push without an endpoint = %v, want an error mentioning the endpoint", err)
	}

	sock := filepath.Join(socketDir(t), "gone.sock")
	agent := store.Agent{ID: "worker", Harness: "pi", Endpoint: sock}
	if err := (&Pi{}).Push(agent, Outgoing{Text: "hi"}); err == nil {
		t.Fatal("Push to a socket nobody listens on succeeded")
	}
}

// Push must give up when the shim accepts the connection but never
// acknowledges the line, within the package's Pi timeout.
func TestPiPushGivesUpWhenTheShimNeverAnswers(t *testing.T) {
	sock := filepath.Join(socketDir(t), "silent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		_ = ln.Close()
	})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = bufio.NewReader(conn).ReadString('\n')
		<-release
	}()

	const wantTimeout = 2 * time.Second
	if piTimeout != wantTimeout {
		t.Fatalf("piTimeout = %s, want %s", piTimeout, wantTimeout)
	}
	start := time.Now()
	agent := store.Agent{ID: "worker", Harness: "pi", Endpoint: sock}
	err = (&Pi{}).Push(agent, Outgoing{Text: "hi"})
	took := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "did not acknowledge") {
		t.Fatalf("Push to a silent shim = %v, want the acknowledgement timeout", err)
	}
	if took < wantTimeout/2 || took > wantTimeout+2*time.Second {
		t.Errorf("Push gave up after %s, want near %s", took, wantTimeout)
	}
}

func TestDefaultRegistersPi(t *testing.T) {
	h, ok := Default().Lookup("pi")
	if !ok {
		t.Fatal("Default does not register pi")
	}
	if !h.QueuesWhileBusy() {
		t.Error("Pi must be pushed to mid-turn: its extension steers")
	}
}

func TestPiShims(t *testing.T) {
	home := t.TempDir()
	shims, err := (&Pi{Home: home}).Shims()
	if err != nil || len(shims) != 1 {
		t.Fatalf("Shims = %d files, %v; want the one extension", len(shims), err)
	}
	shim := shims[0]
	want := filepath.Join(home, ".pi", "agent", "extensions", "recado.ts")
	if shim.Path != want {
		t.Errorf("shim path = %s, want %s", shim.Path, want)
	}
	if shim.Mode != 0o644 {
		t.Errorf("shim mode = %v, want 0644", shim.Mode)
	}
	text := string(shim.Content)
	for _, wantPart := range []string{
		"recado-shim:",
		"session_start",
		"session_shutdown",
		"message_start",
		`deliverAs: "steer"`,
		"RECADO_ADDR",
		"RECADO_HARNESS",
		"hook",
	} {
		if !strings.Contains(text, wantPart) {
			t.Errorf("the extension does not mention %q", wantPart)
		}
	}
}

func TestPiShimsReportNoHome(t *testing.T) {
	t.Setenv("HOME", "")
	if shims, err := (&Pi{}).Shims(); err == nil || len(shims) != 0 {
		t.Fatalf("Shims() = %d files, %v; want the missing-home error", len(shims), err)
	}
}

func fakePi(t *testing.T, version string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\necho " + version + "\n"
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func TestPiPrepareHookReadsTheSessionReasonAndReadReports(t *testing.T) {
	pi := &Pi{}
	for _, c := range []struct {
		name      string
		event     string
		env       []string
		replace   bool
		deferRead bool
	}{
		{"new session", "session-start", []string{"RECADO_PI_SESSION_REASON=new"}, true, false},
		{"resumed session", "session-start", []string{"RECADO_PI_SESSION_REASON=resume"}, true, false},
		{"forked session", "session-start", []string{"RECADO_PI_SESSION_REASON=fork"}, true, false},
		{"reloaded session", "session-start", []string{"RECADO_PI_SESSION_REASON=reload"}, false, false},
		{"started session", "session-start", []string{"RECADO_PI_SESSION_REASON=startup"}, false, false},
		{"old shim start", "session-start", nil, false, false},
		{"current shim turn", "turn-start", []string{"RECADO_PI_REPORTS_READ=1"}, false, true},
		{"old shim turn", "turn-start", nil, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			plan, err := pi.PrepareHook(HookRequest{Event: c.event, Env: c.env})
			if err != nil {
				t.Fatal(err)
			}
			if plan.ReplaceQueued != c.replace {
				t.Errorf("ReplaceQueued = %v, want %v", plan.ReplaceQueued, c.replace)
			}
			if plan.DeferRead != c.deferRead {
				t.Errorf("DeferRead = %v, want %v", plan.DeferRead, c.deferRead)
			}
		})
	}
	plan, err := pi.PrepareHook(HookRequest{Event: "turn-start", Env: []string{"RECADO_PID=4242"}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Process != 4242 {
		t.Errorf("Process = %d, want the shim's recorded 4242", plan.Process)
	}
}

func TestPiCheck(t *testing.T) {
	t.Run("pi not on PATH", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		err := (&Pi{Home: t.TempDir()}).Check()
		if err == nil || !strings.Contains(err.Error(), "PATH") {
			t.Fatalf("Check = %v, want a missing-binary error", err)
		}
	})

	t.Run("pi too old", func(t *testing.T) {
		fakePi(t, "1.1.9")
		err := (&Pi{Home: t.TempDir()}).Check()
		if err == nil || !strings.Contains(err.Error(), "older than 1.2.0") {
			t.Fatalf("Check = %v, want a too-old error", err)
		}
	})

	t.Run("shim missing, outdated, then current", func(t *testing.T) {
		home := t.TempDir()
		fakePi(t, "1.4.0")
		pi := &Pi{Home: home}
		if err := pi.Check(); err == nil || !strings.Contains(err.Error(), "recado skill setup") {
			t.Fatalf("Check with no extension = %v, want an install hint", err)
		}

		shims, err := pi.Shims()
		if err != nil || len(shims) != 1 {
			t.Fatalf("Shims = %d files, %v; want one extension", len(shims), err)
		}
		shim := shims[0]
		if err := os.MkdirAll(filepath.Dir(shim.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(shim.Path, []byte("// recado-shim: \"0\"\nold\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := pi.Check(); err == nil || !strings.Contains(err.Error(), "outdated") {
			t.Fatalf("Check with an outdated extension = %v, want an outdated error", err)
		}

		if err := os.WriteFile(shim.Path, shim.Content, shim.Mode); err != nil {
			t.Fatal(err)
		}
		if err := pi.Check(); err != nil {
			t.Fatalf("Check with a current extension = %v, want nil", err)
		}
	})
}
