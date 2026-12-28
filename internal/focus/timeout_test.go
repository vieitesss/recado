package focus

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJumpTimeoutIsAPlainSentence(t *testing.T) {
	old := rexTimeout
	t.Cleanup(func() { rexTimeout = old })
	rexTimeout = 100 * time.Millisecond

	dir := t.TempDir()
	script := filepath.Join(dir, "rex")
	body := `#!/bin/sh
case "$*" in
*"block inspect"*) echo '{"session_id":"session:abc","block":{}}';;
*"client ls"*) echo '{"clients":[{"client_id":"app-1","info":{"kind":"app"}}]}';;
*"session.select"*) exit 0;;
*"block focus"*) exec sleep 30;;
*) exec sleep 30;;
esac
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, err := Jump(context.Background(), Target{ID: "worker", Name: "build", Block: "block-1"}, "", nil)
	if err == nil {
		t.Fatal("Jump with a hanging rex succeeded, want a timeout")
	}
	if !strings.Contains(err.Error(), "did not answer within the time limit") {
		t.Errorf("err = %v, want it to say rex did not answer within the time limit", err)
	}
	if !strings.Contains(err.Error(), "Rex app now shows the agent's session") {
		t.Errorf("err = %v, want it to say the app now shows the session", err)
	}
	for _, bad := range []string{"signal: killed", "exit status"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("err = %v, want no %q", err, bad)
		}
	}
}
