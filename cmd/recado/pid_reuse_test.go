package main

import (
	"encoding/json"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// startProcess returns the pid of a process that runs until the test ends.
func startProcess(t *testing.T) int {
	t.Helper()
	cmd := osexec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

func registryFields(t *testing.T, a *app, id string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(a.Root, "agents", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return decode[map[string]json.RawMessage](t, string(data))
}

func requireLive(t *testing.T, a *app, id, want string) {
	t.Helper()
	if got := string(agentsByID(t, a)[id]["live"]); got != want {
		t.Errorf("agents --json %s live = %s, want %s", id, got, want)
	}
}

func TestAgentWhosePIDWasReusedIsGone(t *testing.T) {
	a, _ := newTestApp(t, false)
	pid := startProcess(t)
	// The process holding the pid did not start when the entry says its did.
	writeAgent(t, a, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d,"proc_start":"an-earlier-process"}`, pid))

	requireLive(t, a, "worker", "false")
	t.Setenv("RECADO_ADDR", "asker")
	_, stderr, err := execStreams(t, a, "", "send", "worker", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if want := "note: recado://local/worker is gone; the message waits for a new session\n"; stderr != want {
		t.Errorf("send stderr = %q, want %q", stderr, want)
	}

	// The session resumes in that process, and registering it records its start.
	t.Setenv("RECADO_PID", strconv.Itoa(pid))
	startSession(t, a, "worker")
	requireLive(t, a, "worker", "true")
}

func TestEntryWithoutProcessStartIsJudgedByWhenItRegistered(t *testing.T) {
	a, _ := newTestApp(t, false)
	pid := startProcess(t)
	entry := func(id string, started time.Time) {
		writeAgent(t, a, id, fmt.Sprintf(`{"harness":"fake","pid":%d,"started":%q}`, pid, started.UTC().Format(time.RFC3339Nano)))
	}
	entry("before", time.Now().Add(-time.Hour))
	entry("after", time.Now())
	// Wall-clock times are only good to a few seconds.
	entry("close", time.Now().Add(-2*time.Second))
	writeAgent(t, a, "undated", fmt.Sprintf(`{"harness":"fake","pid":%d}`, pid))

	requireLive(t, a, "before", "false")
	requireLive(t, a, "after", "true")
	requireLive(t, a, "close", "true")
	requireLive(t, a, "undated", "true")
}

func TestEndpointRefreshKeepsTheStoredProcessStart(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("RECADO_PID", strconv.Itoa(startProcess(t)))
	startSession(t, a, "worker")
	want := string(registryFields(t, a, "worker")["proc_start"])
	if want == "" {
		t.Fatal("registering a session recorded no proc_start")
	}
	writeAgent(t, a, "older", fmt.Sprintf(`{"harness":"fake","pid":%d}`, startProcess(t)))

	a.updateSessionEndpoint("fake", "worker", "/tmp/new.sock", "token")
	a.updateSessionEndpoint("fake", "older", "/tmp/new.sock", "token")

	for id, want := range map[string]string{"worker": want, "older": ""} {
		fields := registryFields(t, a, id)
		if got := string(fields["endpoint"]); got != `"/tmp/new.sock"` {
			t.Errorf("%s endpoint = %s, want the refreshed one", id, got)
		}
		if got := string(fields["proc_start"]); got != want {
			t.Errorf("%s proc_start = %s, want %q kept", id, got, want)
		}
	}
}
