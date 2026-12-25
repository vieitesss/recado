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
