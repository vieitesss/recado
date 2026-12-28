package main

import (
	"bytes"
	"context"
	osExec "os/exec"
	"testing"
	"time"
)

// The old OpenCode plugin leaves the hook's stdin pipe open. The binary must
// answer lifecycle hooks without reading it.
func TestOpenCodeHooksAnswerWithStdinLeftOpen(t *testing.T) {
	bin := builtRecado(t)
	state := t.TempDir()
	// The config is the test's own, so the hook starts no Relay or Peer listener
	// for the user's Machines.
	env := append(hermeticEnv(), "RECADO_STATE_DIR="+state, "XDG_CONFIG_HOME="+t.TempDir(), "RECADO_HARNESS=opencode", "RECADO_ADDR=ses_open")
	for _, event := range []string{"session-start", "turn-start", "turn-end"} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := osExec.CommandContext(ctx, bin, "hook", "opencode", event, "--json")
		cmd.Env = env
		stdin, err := cmd.StdinPipe()
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			_ = stdin.Close()
			cancel()
			t.Fatal(err)
		}
		err = cmd.Wait()
		if ctx.Err() == context.DeadlineExceeded {
			_ = stdin.Close()
			cancel()
			t.Fatalf("hook opencode %s waited 30 s with stdin left open; output: %s", event, out.String())
		}
		_ = stdin.Close()
		cancel()
		if err != nil {
			t.Fatalf("hook opencode %s: %v\n%s", event, err, out.String())
		}
	}
}
