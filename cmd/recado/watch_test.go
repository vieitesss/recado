package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	osExec "os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

type watchSnapshot struct {
	V        int            `json:"v"`
	Waiting  int            `json:"waiting"`
	Asking   int            `json:"asking"`
	Machines []watchMachine `json:"machines"`
}

type watchMachine struct {
	Name   string       `json:"name"`
	Status string       `json:"status"`
	Error  string       `json:"error,omitempty"`
	AsOf   string       `json:"as_of,omitempty"`
	Agents []watchAgent `json:"agents"`
}

type watchAgent struct {
	ID       string `json:"id"`
	Address  string `json:"address"`
	Upstream string `json:"upstream,omitempty"`
	Name     string `json:"name,omitempty"`
	Depth    int    `json:"depth"`
	State    string `json:"state,omitempty"`
	Waiting  bool   `json:"waiting,omitempty"`
	Dir      string `json:"dir,omitempty"`
	Harness  string `json:"harness,omitempty"`
	Model    string `json:"model,omitempty"`
	Since    string `json:"since,omitempty"`
}

type watchOut struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *watchOut) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *watchOut) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func waitForWatch(t *testing.T, deadline time.Duration, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(deadline)
	for {
		if cond() {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAgentsWatchUsageErrors(t *testing.T) {
	cases := [][]string{
		{"agents", "--watch"},
		{"agents", "--watch", "--json", "--all"},
		{"agents", "--watch", "--json", "--state", "idle"},
		{"agents", "--watch", "--json", "--machine", "rpi"},
		{"agents", "--watch", "--json", "--rex-session", "login"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			a, _ := newTestApp(t, false)
			out, err := exec(t, a, "", args...)
			if err == nil || exitCode(err) != 2 {
				t.Fatalf("recado %v = %v (exit %d), want usage error exit 2", args, err, exitCode(err))
			}
			if out != "" {
				t.Errorf("recado %v printed %q, want no snapshot", args, out)
			}
		})
	}
}

func TestAgentsWatchStreamsSnapshotsWithoutWritingState(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("XDG_STATE_HOME", filepath.Join(t.TempDir(), "xdg"))
	pid := strconv.Itoa(os.Getpid())
	started := envelope.FormatTime(time.Now())
	writeAgent(t, a, "worker", `{"harness":"claude","pid":`+pid+`,"name":"work",`+
		`"cwd":"/work/here","model":"claude-sonnet-4-5",`+
		`"started":"`+started+`","state":"busy","state_ts":"2026-08-01T10:00:00.000Z"}`)
	st, err := store.Open(a.Root)
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("sender"), addr.Local("worker"), "message", "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("worker", env, false); err != nil {
		t.Fatal(err)
	}
	before := stateTree(t, a.Root)

	ctx, cancel := context.WithCancel(context.Background())
	root := newRootCmd(a)
	root.SetContext(ctx)
	out, errOut := &watchOut{}, &watchOut{}
	root.SetOut(out)
	root.SetErr(errOut)
	root.SetIn(strings.NewReader("not a remote line\n"))
	root.SetArgs([]string{"agents", "--watch", "--json"})
	done := make(chan error, 1)
	go func() { done <- root.Execute() }()
	waitForWatch(t, 3*time.Second, "worker snapshot", func() bool {
		return strings.Contains(out.String(), `"id":"worker"`)
	})
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("agents --watch: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("agents --watch did not stop when its context ended")
	}

	if after := stateTree(t, a.Root); !reflect.DeepEqual(before, after) {
		t.Errorf("watch changed the state directory:\nbefore=%v\nafter=%v", before, after)
	}
	if !strings.Contains(errOut.String(), "warning:") || !strings.Contains(errOut.String(), "not a remote line") {
		t.Errorf("stderr = %q, want a warning about the unusable stdin line", errOut.String())
	}

	var snap watchSnapshot
	found := false
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" || !strings.Contains(line, `"id":"worker"`) {
			continue
		}
		if err := json.Unmarshal([]byte(line), &snap); err != nil {
			t.Fatalf("snapshot %q: %v", line, err)
		}
		found = true
	}
	if !found {
		t.Fatalf("no snapshot with worker in %q", out.String())
	}
	if snap.V != 1 || snap.Waiting != 0 || snap.Asking != 0 || len(snap.Machines) != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}
	m := snap.Machines[0]
	if m.Name != "local" || m.Status != "ok" || m.AsOf == "" || len(m.Agents) != 1 {
		t.Fatalf("machine = %+v, want local ok with worker", m)
	}
	want := watchAgent{
		ID: "worker", Address: "recado://local/worker", Name: "work", Depth: 0,
		State: "busy", Dir: "/work/here", Harness: "claude", Model: "claude-sonnet-4-5",
		Since: "2026-08-01T10:00:00.000Z",
	}
	if m.Agents[0] != want {
		t.Errorf("worker = %+v, want %+v", m.Agents[0], want)
	}
}

func TestAgentsWatchAddsUpstreamAndNeverCreatesTheInstallationID(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("XDG_STATE_HOME", filepath.Join(t.TempDir(), "xdg"))
	writeAgent(t, a, "worker", `{"harness":"claude","pid":`+strconv.Itoa(os.Getpid())+`,"name":"work"}`)
	if _, err := os.Stat(a.Machines.Path); !os.IsNotExist(err) {
		t.Fatalf("config exists before run: %v", err)
	}
	run := func(t *testing.T) []watchSnapshot {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		root := newRootCmd(a)
		root.SetContext(ctx)
		out, errOut := &watchOut{}, &watchOut{}
		root.SetOut(out)
		root.SetErr(errOut)
		root.SetIn(strings.NewReader(""))
		root.SetArgs([]string{"agents", "--watch", "--json"})
		done := make(chan error, 1)
		go func() { done <- root.Execute() }()
		waitForWatch(t, 3*time.Second, "worker snapshot", func() bool {
			return strings.Contains(out.String(), `"id":"worker"`)
		})
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("agents --watch: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("agents --watch did not stop")
		}
		var snaps []watchSnapshot
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if line == "" {
				continue
			}
			var snap watchSnapshot
			if err := json.Unmarshal([]byte(line), &snap); err != nil {
				t.Fatalf("snapshot %q: %v", line, err)
			}
			snaps = append(snaps, snap)
		}
		return snaps
	}

	for _, snap := range run(t) {
		for _, machine := range snap.Machines {
			for _, agent := range machine.Agents {
				if agent.ID == "worker" && agent.Upstream != "" {
					t.Errorf("upstream = %q without an installation id", agent.Upstream)
				}
			}
		}
	}
	if _, err := os.Stat(a.Machines.Path); !os.IsNotExist(err) {
		t.Fatalf("agents --watch created %s: %v", a.Machines.Path, err)
	}

	if err := os.MkdirAll(filepath.Dir(a.Machines.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.Machines.Path, []byte("[self]\nid = 'inst-1'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, snap := range run(t) {
		for _, machine := range snap.Machines {
			for _, agent := range machine.Agents {
				if agent.ID != "worker" {
					continue
				}
				found = true
				if agent.Upstream != "recado+upstream://inst-1/worker" {
					t.Errorf("upstream = %q, want recado+upstream://inst-1/worker", agent.Upstream)
				}
			}
		}
	}
	if !found {
		t.Fatal("no snapshot with worker after installation id existed")
	}
}

func TestAgentsWatchPicksUpAndKeepsUpstreamWhileRunning(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("XDG_STATE_HOME", filepath.Join(t.TempDir(), "xdg"))
	pid := strconv.Itoa(os.Getpid())
	writeAgent(t, a, "worker", `{"harness":"claude","pid":`+pid+`,"name":"work"}`)

	ctx, cancel := context.WithCancel(context.Background())
	root := newRootCmd(a)
	root.SetContext(ctx)
	out, errOut := &watchOut{}, &watchOut{}
	root.SetOut(out)
	root.SetErr(errOut)
	root.SetIn(strings.NewReader(""))
	root.SetArgs([]string{"agents", "--watch", "--json"})
	done := make(chan error, 1)
	go func() { done <- root.Execute() }()
	var stopOnce sync.Once
	var stopErr error
	stop := func() error {
		stopOnce.Do(func() {
			cancel()
			select {
			case stopErr = <-done:
			case <-time.After(3 * time.Second):
				stopErr = errors.New("agents --watch did not stop")
			}
		})
		return stopErr
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("agents --watch: %v", err)
		}
	})

	waitForWatch(t, 3*time.Second, "initial worker snapshot", func() bool {
		return strings.Contains(out.String(), `"id":"worker"`)
	})
	if strings.Contains(out.String(), `"upstream"`) {
		t.Fatalf("snapshot has upstream before the installation id exists: %s", out.String())
	}
	if _, err := os.Stat(a.Machines.Path); !os.IsNotExist(err) {
		t.Fatalf("agents --watch created %s: %v", a.Machines.Path, err)
	}

	if err := os.MkdirAll(filepath.Dir(a.Machines.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.Machines.Path, []byte("[self]\nid = 'inst-1'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, 5*time.Second, "upstream once the installation id exists", func() bool {
		return strings.Contains(out.String(), `"upstream":"recado+upstream://inst-1/worker"`)
	})

	backup := a.Machines.Path + ".bak"
	if err := os.Rename(a.Machines.Path, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(a.Machines.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.RemoveAll(a.Machines.Path)
		_ = os.Rename(backup, a.Machines.Path)
	}()
	writeAgent(t, a, "worker", `{"harness":"claude","pid":`+pid+`,"name":"work2"}`)

	waitForWatch(t, 5*time.Second, "snapshot while machines.toml is unreadable", func() bool {
		return strings.Contains(out.String(), `"name":"work2"`)
	})
	found := false
	for _, line := range strings.Split(out.String(), "\n") {
		if !strings.Contains(line, `"name":"work2"`) {
			continue
		}
		var snap watchSnapshot
		if err := json.Unmarshal([]byte(line), &snap); err != nil {
			t.Fatalf("snapshot %q: %v", line, err)
		}
		for _, machine := range snap.Machines {
			for _, agent := range machine.Agents {
				if agent.ID != "worker" {
					continue
				}
				found = true
				if agent.Upstream != "recado+upstream://inst-1/worker" {
					t.Errorf("upstream while machines.toml is unreadable = %q, want recado+upstream://inst-1/worker", agent.Upstream)
				}
			}
		}
	}
	if !found {
		t.Fatalf("no snapshot with the updated worker while machines.toml was unreadable: %s", out.String())
	}
	if err := stop(); err != nil {
		t.Fatalf("agents --watch ended: %v", err)
	}
}

func stateTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && path == root {
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[rel+"/"] = "dir"
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[rel] = fmt.Sprintf("%o:%x", info.Mode().Perm(), data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func watchEnv(t *testing.T, withMachine bool) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	config := filepath.Join(dir, "config")
	if withMachine {
		if err := os.MkdirAll(filepath.Join(config, "recado"), 0o700); err != nil {
			t.Fatal(err)
		}
		toml := "\n[machines.rpi]\nkind = \"ssh\"\ntarget = \"rpi\"\n"
		if err := os.WriteFile(filepath.Join(config, "recado", "machines.toml"), []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf("#!/bin/sh\necho $$ > %q\nexec sleep 300\n", filepath.Join(dir, "ssh.pid"))
		if err := writeExecutable(filepath.Join(dir, "ssh"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(hermeticEnv(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+filepath.Join(dir, "home"),
		"XDG_CONFIG_HOME="+config,
		"XDG_STATE_HOME="+filepath.Join(dir, "xdg-state"),
		"RECADO_STATE_DIR="+state,
		"RECADO_ADDR=manager",
	)
	return dir, env
}

func TestAgentsWatchEndsOnSignalsAndLeavesNoSSH(t *testing.T) {
	bin := builtRecado(t)
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			dir, env := watchEnv(t, true)
			cmd := osExec.Command(bin, "agents", "--watch", "--json")
			cmd.Env = env
			var out, errOut bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &errOut
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitForFile(t, filepath.Join(dir, "ssh.pid"))
			sshPID := readFilePID(t, filepath.Join(dir, "ssh.pid"))
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("exit after %s = %v, stderr = %q", sig, err, errOut.String())
				}
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				t.Fatalf("recado did not stop after %s", sig)
			}
			waitForPIDGone(t, sshPID)
			if !strings.Contains(out.String(), `"v":1`) {
				t.Errorf("stdout = %q, want at least one snapshot", out.String())
			}
		})
	}
}

func TestAgentsWatchClosedStdoutExitsQuietly(t *testing.T) {
	bin := builtRecado(t)
	_, env := watchEnv(t, false)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := osExec.Command(bin, "agents", "--watch", "--json")
	cmd.Env = env
	cmd.Stdout = w
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close() // only the child keeps stdout now
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("closed stdout exit = %v, stderr = %q", err, errOut.String())
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("recado did not stop when stdout closed")
	}
	if errOut.String() != "" {
		t.Errorf("stderr = %q, want quiet", errOut.String())
	}
}
