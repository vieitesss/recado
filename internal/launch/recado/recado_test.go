package recado_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/launch/recado"
)

func installRecadoStub(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "recado")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+script), 0o755); err != nil {
		t.Fatalf("write recado stub: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func killPIDFile(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

func TestRegisteredAcceptsWaitDelayAfterSuccessfulExit(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	t.Cleanup(func() { killPIDFile(t, pidFile) })
	t.Setenv("RECADO_CHILD_PID_FILE", pidFile)
	installRecadoStub(t, `
sleep 30 &
printf '%s\n' "$!" > "$RECADO_CHILD_PID_FILE"
printf '%s\n' '{"agents":[{"id":"subagent-build-one","address":"recado://local/subagent-build-one","name":"subagent-build-one","state":"busy"}]}'
exit 0
`)

	start := time.Now()
	ok, err := recado.Registered(context.Background(), "subagent-build-one", "local")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Registered error = %v, want nil", err)
	}
	if !ok {
		t.Fatal("Registered = false, want true")
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("Registered took %s, want at least the 200ms WaitDelay", elapsed)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("Registered took %s, want it to stop waiting near the 200ms WaitDelay", elapsed)
	}
}

func TestIdleDoesNotTreatAskingAsIdle(t *testing.T) {
	t.Setenv("RECADO_AGENTS_JSON", `{"agents":[{"id":"sub","address":"recado://local/sub","name":"sub","state":"asking"}]}`)
	installRecadoStub(t, `printf '%s\n' "$RECADO_AGENTS_JSON"`+"\n")
	if recado.Idle(context.Background(), "sub", "local") {
		t.Fatal("Idle(asking) = true, want false")
	}
}

func TestRegisteredMatchesAddressSuffixOnlyAfterSlash(t *testing.T) {
	cases := []struct {
		name    string
		address string
		want    bool
	}{
		{name: "slash suffix matches", address: "recado://local/subagent-build-one", want: true},
		{name: "bare suffix does not match", address: "recado://local/othersubagent-build-one", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RECADO_AGENTS_JSON", `{"agents":[{"id":"other","address":"`+tc.address+`","name":"other","state":"busy"}]}`)
			installRecadoStub(t, `printf '%s\n' "$RECADO_AGENTS_JSON"`+"\n")
			ok, err := recado.Registered(context.Background(), "subagent-build-one", "local")
			if err != nil {
				t.Fatalf("Registered error = %v, want nil", err)
			}
			if ok != tc.want {
				t.Fatalf("Registered = %v, want %v", ok, tc.want)
			}
		})
	}
}

func TestCompletedAfterFiltersBySenderAndAnchor(t *testing.T) {
	t.Setenv("RECADO_INBOX_JSON", `{"messages":[
		{"short":"old1","envelope":{"from":"recado://local/sub","kind":"complete","meta":{"report":"/r"}}},
		{"short":"msg1","envelope":{"from":"recado://local/sub","kind":"message","meta":{}}},
		{"short":"old2","envelope":{"from":"recado://local/sub","kind":"complete","meta":{"report":"/r"}}},
		{"short":"other3","envelope":{"from":"recado://local/other","kind":"complete","meta":{"report":"/r"}}},
		{"short":"later3","envelope":{"from":"recado://local/sub","kind":"complete","meta":{"report":"/r"}}}
	]}`)
	installRecadoStub(t, `printf '%s\n' "$RECADO_INBOX_JSON"`+"\n")
	ctx := context.Background()

	id, ok := recado.CompletedAfter(ctx, "recado://local/manager", "sub", "/r", "old2")
	if !ok || id != "later3" {
		t.Fatalf("CompletedAfter(old2) = %q, %v; want later3, true", id, ok)
	}
	if id, ok := recado.CompletedAfter(ctx, "recado://local/manager", "sub", "/r", "later3"); ok || id != "" {
		t.Fatalf("CompletedAfter(later3) = %q, %v; want no later completion", id, ok)
	}
	if id, ok := recado.Completed(ctx, "recado://local/manager", "sub", "/r"); !ok || id != "later3" {
		t.Fatalf("Completed = %q, %v; want later3, true", id, ok)
	}
	for _, tc := range []struct {
		after string
		want  bool
	}{
		{"old2", true},
		{"old1", true},
		{"later3", true},
		{"msg1", false},
		{"other3", false},
		{"missing", false},
	} {
		known, err := recado.CompletionKnown(ctx, "recado://local/manager", "sub", "/r", tc.after)
		if err != nil {
			t.Fatalf("CompletionKnown(%s) error = %v", tc.after, err)
		}
		if known != tc.want {
			t.Fatalf("CompletionKnown(%s) = %v, want %v", tc.after, known, tc.want)
		}
	}
}
