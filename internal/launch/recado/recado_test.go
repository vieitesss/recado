package recado_test

import (
	"context"
	"errors"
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
		{"short":"old1","envelope":{"id":"01MA00000000000000000000OLD1","from":"recado://local/sub","kind":"complete","meta":{"report":"/r"}}},
		{"short":"msg1","envelope":{"id":"01MA00000000000000000000MSG1","from":"recado://local/sub","kind":"message","meta":{}}},
		{"short":"old2","envelope":{"id":"01MA00000000000000000000OLD2","from":"recado://local/sub","kind":"complete","meta":{"report":"/r"}}},
		{"short":"other3","envelope":{"id":"01MA0000000000000000000OTHER3","from":"recado://local/other","kind":"complete","meta":{"report":"/r"}}},
		{"short":"later3","envelope":{"id":"01MA000000000000000000LATER3","from":"recado://local/sub","kind":"complete","meta":{"report":"/r"}}}
	]}`)
	installRecadoStub(t, `printf '%s\n' "$RECADO_INBOX_JSON"`+"\n")
	ctx := context.Background()

	anchorID, err := recado.ResolveCompletion(ctx, "recado://local/manager", "sub", "/r", "old2")
	if err != nil || anchorID != "01MA00000000000000000000OLD2" {
		t.Fatalf("ResolveCompletion(old2) = %q, %v; want full anchor id", anchorID, err)
	}
	for _, query := range []string{"0000OLD2", "0000old2"} {
		id, err := recado.ResolveCompletion(ctx, "recado://local/manager", "sub", "/r", query)
		if err != nil || id != anchorID {
			t.Fatalf("ResolveCompletion(%s) = %q, %v; want %q", query, id, err, anchorID)
		}
	}

	id, ok := recado.CompletedAfter(ctx, "recado://local/manager", "sub", "/r", anchorID)
	if !ok || id != "later3" {
		t.Fatalf("CompletedAfter(anchor) = %q, %v; want later3, true", id, ok)
	}
	if id, ok := recado.CompletedAfter(ctx, "recado://local/manager", "sub", "/r", "01MA000000000000000000LATER3"); ok || id != "" {
		t.Fatalf("CompletedAfter(later3) = %q, %v; want no later completion", id, ok)
	}
	if id, ok := recado.Completed(ctx, "recado://local/manager", "sub", "/r"); !ok || id != "later3" {
		t.Fatalf("Completed = %q, %v; want later3, true", id, ok)
	}
	for _, query := range []string{"msg1", "other3", "missing"} {
		if _, err := recado.ResolveCompletion(ctx, "recado://local/manager", "sub", "/r", query); !errors.Is(err, recado.ErrNoMatchingCompletion) {
			t.Fatalf("ResolveCompletion(%s) error = %v, want ErrNoMatchingCompletion", query, err)
		}
	}
	if _, err := recado.ResolveCompletion(ctx, "recado://local/manager", "sub", "/r", "3"); !errors.Is(err, recado.ErrAmbiguousCompletion) {
		t.Fatalf("ResolveCompletion(3) error = %v, want ErrAmbiguousCompletion", err)
	}
}
