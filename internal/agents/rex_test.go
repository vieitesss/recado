package agents

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRunRexGivesUpWaitingForStdoutAfterTimeout(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "rex")
	body := "#!/bin/sh\nsleep 10 &\necho '{\"session_id\":\"session:abc\"}'\nwait\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var rex Rex
	start := time.Now()
	if _, err := rex.run("session", "inspect", "block-1", "--json"); err == nil {
		t.Error("run = nil, want the timeout to fail it")
	}
	if waited := time.Since(start); waited > rexTimeout+2*time.Second {
		t.Errorf("run waited %s for stdout, want it to give up near rexTimeout=%s", waited, rexTimeout)
	}
}
