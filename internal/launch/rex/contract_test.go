package rex_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/launch/rex"
	"github.com/vieitesss/recado/internal/skill"
	"github.com/vieitesss/recado/internal/testenv"
)

const (
	missingSession = "session:00000000-0000-0000-0000-000000000000"
	missingBlock   = "block:00000000-0000-0000-0000-000000000000"
)

// The rex calls of rex.Client, against the installed rex.
func TestContractLaunch(t *testing.T) {
	testenv.RexServer(t)
	ctx := context.Background()
	cwd := t.TempDir()
	client, err := rex.Find()
	if err != nil {
		t.Fatal(err)
	}

	session, err := client.EnsureSession(ctx, "local", "contract", cwd)
	if err != nil {
		t.Fatalf("rex ls --json, then rex new contract -c DIR --json: want a sessions list and a session_id: %v", err)
	}
	again, err := client.EnsureSession(ctx, "local", "contract", cwd)
	if err != nil || again != session {
		t.Errorf("rex ls --json: want the existing session found by its label and session_id %s, got %q, %v", session, again, err)
	}

	open := func(name, command string) (window, block string) {
		t.Helper()
		window, block, err := client.WindowNew(ctx, "local", session, name, cwd, []string{"sh", "-c", command})
		if err != nil {
			t.Fatalf("rex window new -s %s %s --json: want exit 0 with window_id and block_ids: %v", session, name, err)
		}
		return window, block
	}
	const name = "subagent-contract-running"
	window, running := open(name, "echo contract-ready; exec sleep 300")
	_, exited := open("subagent-contract-exited", "exit 7")

	t.Run("windows", func(t *testing.T) {
		if found, err := client.WindowExists(ctx, "local", session, name); err != nil || !found {
			t.Errorf("rex window ls --json -s %s: want windows[].label to hold %s, got %v, %v", session, name, found, err)
		}
		if found, err := client.WindowExists(ctx, "local", session, "subagent-nobody"); err != nil || found {
			t.Errorf("rex window ls --json -s %s: want no window subagent-nobody, got %v, %v", session, found, err)
		}
		if _, err := client.WindowExists(ctx, "local", missingSession, name); err == nil {
			t.Errorf("rex window ls --json -s %s: want a failing exit for a session that isn't there", missingSession)
		}
		if windows := client.SubagentWindows(ctx, "local"); !slices.Contains(windows, rex.Window{Label: name, ID: window}) {
			t.Errorf("rex ls -q, then rex window ls --json -s ID: want one session ID per line and windows[] with label %s and window_id %s, got %v", name, window, windows)
		}
		_, _, err := client.WindowNew(ctx, "local", missingSession, "subagent-contract-lost", cwd, []string{"true"})
		if err == nil || errors.Is(err, rex.ErrWindowNewOutput) {
			t.Errorf("rex window new -s %s: want a failing exit for a session that isn't there, got %v", missingSession, err)
		}
	})

	t.Run("running block", func(t *testing.T) {
		testenv.Eventually(t, "rex block call -b "+running+" process: want a null last_exit (running) and a child.pid", func() (bool, string) {
			status, pid := client.Alive(ctx, "local", running)
			return status == rex.StatusRunning && pid > 0, fmt.Sprintf("status %d, pid %d", status, pid)
		})
		testenv.Eventually(t, "rex capture -b "+running+" --trim --unwrap: want exit 0 with the terminal's text", func() (bool, string) {
			text := client.CaptureTail(ctx, "local", running, 15)
			return strings.Contains(text, "contract-ready"), fmt.Sprintf("%q", text)
		})
	})

	t.Run("exited block", func(t *testing.T) {
		testenv.Eventually(t, "rex block call -b "+exited+" process: want a non-null last_exit once the program ended", func() (bool, string) {
			status, pid := client.Alive(ctx, "local", exited)
			return status == rex.StatusExited, fmt.Sprintf("status %d, pid %d", status, pid)
		})
	})

	t.Run("block that isn't there", func(t *testing.T) {
		if status, _ := client.Alive(ctx, "local", missingBlock); status != rex.StatusExited {
			t.Errorf(`rex block call -b %s process: want a failing exit saying "block target ... not found" (exited), got status %d`, missingBlock, status)
		}
		if text := client.CaptureTail(ctx, "local", missingBlock, 15); text != "" {
			t.Errorf("rex capture -b %s: want a failing exit, got text %q", missingBlock, text)
		}
	})

	t.Run("whoami", func(t *testing.T) {
		t.Setenv("REX_BLOCK", running)
		if got, err := client.WhoamiSession(ctx); err != nil || got != session {
			t.Errorf("rex whoami --json: want session_id %s for REX_BLOCK=%s, got %q, %v", session, running, got, err)
		}
	})

	t.Run("close", func(t *testing.T) {
		if out, code, err := client.CloseWindow(ctx, "local", window); code != 0 || err != nil {
			t.Fatalf("rex window close %s: want exit 0, got %d, %v: %s", window, code, err, out)
		}
		out, code, err := client.CloseWindow(ctx, "local", window)
		if err != nil || !rex.WindowGone(out, code) {
			t.Errorf(`rex window close %s again: want exit 3 saying "window target ... not found", got %d, %v: %s`, window, code, err, out)
		}
		if status, _ := client.Alive(ctx, "local", running); status != rex.StatusExited {
			t.Errorf(`rex block call -b %s process after its window closed: want "block target ... not found" (exited), got status %d`, running, status)
		}
	})
}

// Inside Rex, REX_BLOCK and REX_SESSION name where the caller sits. A call
// about a block or window of another session answers as it does from outside.
func TestContractCallerInAnotherSession(t *testing.T) {
	testenv.RexServer(t)
	ctx := context.Background()
	client, err := rex.Find()
	if err != nil {
		t.Fatal(err)
	}
	callerSession, _, callerBlock := testenv.RexWindow(t, "caller", "exec sleep 300")
	session, window, block := testenv.RexWindow(t, "subagent-contract-far", "echo contract-far; exec sleep 300")

	testenv.Eventually(t, "rex capture -b "+block+": want the terminal's text", func() (bool, string) {
		text := client.CaptureTail(ctx, "local", block, 15)
		return strings.Contains(text, "contract-far"), fmt.Sprintf("%q", text)
	})

	for _, caller := range []struct{ name, value string }{
		{"REX_BLOCK", callerBlock},
		{"REX_SESSION", callerSession},
	} {
		t.Run(caller.name, func(t *testing.T) {
			t.Setenv(caller.name, caller.value)

			if status, pid := client.Alive(ctx, "local", block); status != rex.StatusRunning || pid <= 0 {
				t.Errorf("rex block call -b %s process with %s in another session: want running with a child.pid, got status %d, pid %d", block, caller.name, status, pid)
			}
			if text := client.CaptureTail(ctx, "local", block, 15); !strings.Contains(text, "contract-far") {
				t.Errorf("rex capture -b %s with %s in another session: want the terminal's text, got %q", block, caller.name, text)
			}
			if got, err := client.WhoamiSession(ctx); err != nil || got != callerSession {
				t.Errorf("rex whoami --json with %s=%s: want session_id %s, got %q, %v", caller.name, caller.value, callerSession, got, err)
			}

			closing, _, err := client.WindowNew(ctx, "local", session, "subagent-contract-"+strings.ToLower(caller.name), t.TempDir(), []string{"sleep", "300"})
			if err != nil {
				t.Fatalf("rex window new -s %s: %v", session, err)
			}
			if out, code, err := client.CloseWindow(ctx, "local", closing); code != 0 || err != nil {
				t.Errorf("rex window close %s with %s in another session: want exit 0, got %d, %v: %s", closing, caller.name, code, err, out)
			}
		})
	}

	t.Setenv("REX_BLOCK", callerBlock)
	if out, code, err := client.CloseWindow(ctx, "local", window); code != 0 || err != nil {
		t.Errorf("rex window close %s: want exit 0, got %d, %v: %s", window, code, err, out)
	}
}

// The rex commands the Subagent guide tells an agent to run on a window of its
// Subagent work as written, whichever session the agent sits in.
func TestContractSubagentGuideCommands(t *testing.T) {
	testenv.RexServer(t)
	ctx := context.Background()
	client, err := rex.Find()
	if err != nil {
		t.Fatal(err)
	}
	_, _, elsewhere := testenv.RexWindow(t, "caller", "exec sleep 300")
	session, _, beside := testenv.RexWindow(t, "subagent-contract-guide", "exec sleep 300")

	var commands []string
	for _, match := range regexp.MustCompile("`([^`]*\\brex [^`]*(?:capture|send-key|window close)[^`]*)`").FindAllStringSubmatch(skill.SubagentsGuide, -1) {
		commands = append(commands, strings.ReplaceAll(strings.Join(strings.Fields(match[1]), " "), "[-S MACHINE] ", ""))
	}
	slices.Sort(commands)
	commands = slices.Compact(commands)
	for _, verb := range []string{"capture", "send-key", "window close"} {
		if !slices.ContainsFunc(commands, func(c string) bool { return strings.Contains(c, verb) }) {
			t.Fatalf("skill subagents: want a `rex %s` command, got %q", verb, commands)
		}
	}

	for _, caller := range []struct{ name, block string }{
		{"caller in another session", elsewhere},
		{"caller in the same session", beside},
	} {
		for _, command := range commands {
			t.Run(caller.name+"/"+command, func(t *testing.T) {
				window, block, err := client.WindowNew(ctx, "local", session, "subagent-contract-target", t.TempDir(), []string{"sh", "-c", "echo contract-guide; exec sleep 300"})
				if err != nil {
					t.Fatalf("rex window new -s %s: %v", session, err)
				}
				testenv.Eventually(t, "rex capture -b "+block+": want the terminal's text", func() (bool, string) {
					text := client.CaptureTail(ctx, "local", block, 15)
					return strings.Contains(text, "contract-guide"), fmt.Sprintf("%q", text)
				})

				// The name REX_BLOCK stays; the placeholders take their ids.
				script := strings.NewReplacer("REX_BLOCK", "REX_BLOCK", "BLOCK", block, "WINDOW", window).Replace(command)
				cmd := exec.Command("sh", "-c", script)
				cmd.Env = append(os.Environ(), "REX_BLOCK="+caller.block)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s: want exit 0, got %v: %s", script, err, out)
				}
				if strings.Contains(command, "capture") && !strings.Contains(string(out), "contract-guide") {
					t.Errorf("%s: want the terminal of %s, got %q", script, block, out)
				}
			})
		}
	}
}
