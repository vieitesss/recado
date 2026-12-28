package main

import (
	"context"
	"fmt"
	"os"
	osExec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/launch/state"
	"github.com/vieitesss/recado/internal/tui"
)

func TestTuiNeedsATerminal(t *testing.T) {
	a, _ := newTestApp(t, false)
	out, err := exec(t, a, "", "tui")
	if err == nil {
		t.Fatal("recado tui succeeded without a terminal")
	}
	if !strings.Contains(err.Error(), "terminal") {
		t.Errorf("error = %q, want it to mention a terminal", err)
	}
	if out != "" {
		t.Errorf("output = %q, want nothing drawn", out)
	}
}

func TestTuiHelpNamesTheDetailKeys(t *testing.T) {
	a, _ := newTestApp(t, false)
	out, err := exec(t, a, "", "tui", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"d opens", "detail", "esc", "ctrl+c", "Enter"} {
		if !strings.Contains(out, want) {
			t.Errorf("tui help missing %q:\n%s", want, out)
		}
	}
}

func TestTuiHelpSaysItOnlyChangesRexApp(t *testing.T) {
	a, _ := newTestApp(t, false)
	out, err := exec(t, a, "", "tui", "--help")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "changes nothing except what the Rex app shows") {
		t.Errorf("tui help does not say what the view changes:\n%s", out)
	}
	if strings.Contains(out, "read-only") {
		t.Errorf("tui help still calls the view read-only:\n%s", out)
	}
}

func TestTuiJumpUsesTheSharedFocusJump(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	var calls [][]string
	a.focusRex = successfulJumpRex(&calls)
	jump := a.tuiJump(context.Background())
	if err := jump("recado://local/worker"); err != nil {
		t.Fatalf("tui jump: %v", err)
	}
	if len(calls) != 4 {
		t.Errorf("rex calls = %q, want the four focus jump calls", calls)
	}

	writeAgent(t, a, "plain", liveAgent("plain", "plain", ""))
	before := len(calls)
	err := jump("recado://local/plain")
	if err == nil || !strings.Contains(err.Error(), "no recorded Rex block") {
		t.Errorf("tui jump without block = %v, want no recorded Rex block", err)
	}
	if len(calls) != before {
		t.Errorf("tui jump without block called rex: %q", calls[before:])
	}

	writeAgent(t, a, "gone", fmt.Sprintf(`{"harness":"fake","pid":%d,"name":"old","rex_block":"block-old"}`, deadPID))
	err = jump("recado://local/gone")
	if err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("tui jump to gone agent = %v, want gone", err)
	}
	if len(calls) != before {
		t.Errorf("tui jump to gone agent called rex: %q", calls[before:])
	}
}

func TestTuiSourcesDoesNotCreateTheInstallationID(t *testing.T) {
	a, _ := newTestApp(t, false)
	if err := os.MkdirAll(filepath.Dir(a.Machines.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	toml := "[machines.rpi]\nkind = 'ssh'\ntarget = 'rpi'\n"
	if err := os.WriteFile(a.Machines.Path, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := a.tuiSources(context.Background()); err != nil {
		t.Fatalf("tuiSources: %v", err)
	}
	data, err := os.ReadFile(a.Machines.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != toml {
		t.Errorf("tuiSources changed machines.toml: %q, want %q", data, toml)
	}
}

func TestTuiRecordsWithoutDirectoryDoesNotCreateIt(t *testing.T) {
	xdg := filepath.Join(t.TempDir(), "xdg")
	t.Setenv("XDG_STATE_HOME", xdg)
	recs, err := tuiRecords()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Errorf("records = %+v, want none", recs)
	}
	if _, err := os.Stat(xdg); !os.IsNotExist(err) {
		t.Errorf("reading launch records created %s: %v", xdg, err)
	}
}

func TestTuiRecordsMapsLaunchRecordsAndReportsReadErrors(t *testing.T) {
	xdg := filepath.Join(t.TempDir(), "xdg")
	t.Setenv("XDG_STATE_HOME", xdg)
	launched := time.Date(2026, 8, 1, 11, 30, 0, 0, time.UTC)
	rec := state.Record{
		Window: "w", Name: "worker", Host: "pi",
		Stage: "review", Axis: "quality", Item: "widget",
		Caller: "recado://local/manager", CWD: "/work/widget", Report: "/repo/report.md",
		LaunchTime: launched,
	}
	if err := state.Open().Write(rec); err != nil {
		t.Fatal(err)
	}
	got, err := tuiRecords()
	if err != nil {
		t.Fatal(err)
	}
	want := tui.LaunchRecord{
		Host: "pi", Name: "worker", Stage: "review", Axis: "quality",
		Item: "widget", Caller: "recado://local/manager", CWD: "/work/widget",
		Report: "/repo/report.md", LaunchTime: launched,
	}
	if len(got) != 1 || got[0] != want {
		t.Errorf("records = %+v, want [%+v]", got, want)
	}

	windows := filepath.Join(xdg, "subagent", "windows")
	if err := os.RemoveAll(windows); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(windows, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tuiRecords(); err == nil {
		t.Error("tuiRecords read a broken records path without error")
	}
}

func TestTuiQuitEndsRunningJump(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  string
	}{
		{"q", "q"},
		{"escape", "\x1b"},
		{"ctrl+c", "\x03"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(dir, "rex.pid")
			rex := fmt.Sprintf("#!/bin/sh\necho $$ > '%s'\nexec sleep 30\n", marker)
			if err := os.WriteFile(filepath.Join(bin, "rex"), []byte(rex), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
			t.Setenv("HOME", filepath.Join(dir, "home"))
			t.Setenv("TERM", "xterm-256color")

			a, _ := newTestApp(t, false)
			writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
			master, slave := openTestPTY(t)
			defer master.Close()
			defer slave.Close()

			root := newRootCmd(a)
			root.SetArgs([]string{"tui"})
			root.SetIn(slave)
			root.SetOut(slave)
			root.SetErr(slave)
			done := make(chan error, 1)
			go func() { done <- root.ExecuteContext(context.Background()) }()

			chunks := make(chan string, 64)
			go func() {
				buf := make([]byte, 4096)
				for {
					n, err := master.Read(buf)
					if n > 0 {
						chunks <- string(buf[:n])
					}
					if err != nil {
						close(chunks)
						return
					}
				}
			}()
			var seen strings.Builder
			waitForTuiText(t, chunks, &seen, "work/worker")

			if _, err := master.WriteString("\r"); err != nil {
				t.Fatalf("send Enter: %v", err)
			}
			pid := waitForPidFile(t, marker)
			defer func() {
				if processAlive(pid) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}()

			if _, err := master.WriteString(tc.key); err != nil {
				t.Fatalf("send %s: %v", tc.name, err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("tui exited with %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("tui did not exit after %s", tc.name)
			}
			deadline := time.Now().Add(2 * time.Second)
			for processAlive(pid) {
				if time.Now().After(deadline) {
					t.Fatalf("rex pid %d still running after leaving the TUI (output:\n%s)", pid, seen.String())
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func waitForTuiText(t *testing.T, chunks <-chan string, seen *strings.Builder, want string) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		if strings.Contains(seen.String(), want) {
			return
		}
		select {
		case chunk, ok := <-chunks:
			if !ok {
				t.Fatalf("TUI output ended before %q:\n%s", want, seen.String())
			}
			seen.WriteString(chunk)
		case <-timer.C:
			t.Fatalf("timed out waiting for %q in TUI output:\n%s", want, seen.String())
		}
	}
}

func waitForPidFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			if s := strings.TrimSpace(string(data)); s != "" {
				pid, err := strconv.Atoi(s)
				if err != nil {
					t.Fatalf("parse rex pid %q: %v", s, err)
				}
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for rex pid in %s (last error: %v)", path, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func TestTuiQuitStopsJumpBeforeTheCommandExits(t *testing.T) {
	bin := builtRecado(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "state")
	if err := os.MkdirAll(filepath.Join(root, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{"harness":"fake","pid":%d,"name":"worker","cwd":"/work/worker","rex_block":"block-1"}`, os.Getpid())
	if err := os.WriteFile(filepath.Join(root, "agents", "worker.json"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "rex.pid")
	rex := fmt.Sprintf("#!/bin/sh\necho $$ > '%s'\nexec sleep 30\n", marker)
	if err := os.WriteFile(filepath.Join(binDir, "rex"), []byte(rex), 0o700); err != nil {
		t.Fatal(err)
	}
	master, slave := openTestPTY(t)
	defer master.Close()

	cmd := osExec.Command(bin, "tui")
	cmd.Env = envWith(hermeticEnv(), map[string]string{
		"RECADO_STATE_DIR": root,
		"XDG_STATE_HOME":   filepath.Join(dir, "xdg"),
		"HOME":             filepath.Join(dir, "home"),
		"PATH":             binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"TERM":             "xterm-256color",
		"RECADO_HARNESS":   "",
		"RECADO_ADDR":      "",
	})
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	if err := cmd.Start(); err != nil {
		slave.Close()
		t.Fatal(err)
	}
	slave.Close()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			<-exited
		}
	}()

	chunks := make(chan string, 64)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			if n > 0 {
				chunks <- string(buf[:n])
			}
			if err != nil {
				close(chunks)
				return
			}
		}
	}()
	var seen strings.Builder
	waitForTuiText(t, chunks, &seen, "work/worker")
	if _, err := master.WriteString("\r"); err != nil {
		t.Fatalf("send Enter: %v", err)
	}
	pid := waitForPidFile(t, marker)
	defer func() {
		if processAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}()
	if _, err := master.WriteString("q"); err != nil {
		t.Fatalf("send q: %v", err)
	}
	select {
	case err := <-exited:
		waited = true
		if err != nil {
			t.Fatalf("tui exited with %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("tui did not exit after q")
	}
	if processAlive(pid) {
		t.Fatalf("rex pid %d outlived the tui command", pid)
	}
}

func TestTuiSkipsEndpointCapture(t *testing.T) {
	a, _ := newTestApp(t, false)
	root := newRootCmd(a)
	cmd, _, err := root.Find([]string{"tui"})
	if err != nil {
		t.Fatal(err)
	}
	if cmd == nil || cmd.Name() != "tui" {
		t.Fatalf("tui command not found: %v", cmd)
	}
	if !skipEndpointCapture(cmd) {
		t.Error("skipEndpointCapture(tui) = false, want true")
	}
}
