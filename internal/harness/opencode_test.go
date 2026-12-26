package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/store"
)

type frame struct {
	Agent string `json:"agent"`
	Text  string `json:"text"`
}

func TestOpenCodePushNamesTheSessionItIsFor(t *testing.T) {
	sock := filepath.Join(socketDir(t), "opencode.sock")
	lines := collect(t, sock)
	agent := store.Agent{ID: "ses_abc", Harness: "opencode", Endpoint: sock}
	want := "[recado] from asker · message (id v6t7)\nhello"
	if err := (&OpenCode{}).Push(agent, Outgoing{Text: want}); err != nil {
		t.Fatal(err)
	}

	got := <-lines
	if len(got) != 1 {
		t.Fatalf("socket received %d lines, want one per push: %q", len(got), got)
	}
	var f frame
	if err := json.Unmarshal([]byte(got[0]), &f); err != nil {
		t.Fatalf("socket line %q is not JSON: %v", got[0], err)
	}
	if f.Agent != agent.ID || f.Text != want {
		t.Errorf("frame = %+v, want agent %q and the rendered text", f, agent.ID)
	}
}

func TestOpenCodePushFailsInsteadOfDropping(t *testing.T) {
	oc := &OpenCode{}
	if err := oc.Push(store.Agent{ID: "ses_abc", Harness: "opencode"}, Outgoing{Text: "hi"}); err == nil {
		t.Fatal("Push without an endpoint succeeded")
	}
	gone := store.Agent{ID: "ses_abc", Harness: "opencode", Endpoint: filepath.Join(socketDir(t), "gone.sock")}
	if err := oc.Push(gone, Outgoing{Text: "hi"}); err == nil {
		t.Fatal("Push to a socket nobody listens on succeeded")
	}
}

func TestOpenCodeShims(t *testing.T) {
	home := t.TempDir()
	shims, err := (&OpenCode{Home: home}).Shims()
	if err != nil || len(shims) != 1 {
		t.Fatalf("Shims() = %d files, %v; want one plugin", len(shims), err)
	}
	s := shims[0]
	want := filepath.Join(home, ".config", "opencode", "plugins", "recado.js")
	if s.Path != want {
		t.Errorf("shim path = %s, want %s", s.Path, want)
	}
	if s.Mode != 0o644 {
		t.Errorf("shim mode = %v, want 0644", s.Mode)
	}
	body := string(s.Content)
	for _, part := range []string{
		`// recado-shim: "12"`,
		`hook", "opencode"`,
		`delivery: "queue"`,
		`RECADO_ADDR`,
		`RECADO_HARNESS: "opencode"`,
		`ctx.session.prompt`,
		`JSON.stringify(ok ? { ok: true }`,
	} {
		if !strings.Contains(body, part) {
			t.Errorf("plugin does not mention %q", part)
		}
	}
	if strings.Contains(body, `"steer"`) {
		t.Error("plugin can steer a running turn; recado never wants that")
	}
}

func fakeOpenCode(t *testing.T, version string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\necho " + version + "\n"
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func TestOpenCodeCheck(t *testing.T) {
	t.Run("opencode not on PATH", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		err := (&OpenCode{Home: t.TempDir()}).Check()
		if err == nil || !strings.Contains(err.Error(), "PATH") {
			t.Fatalf("Check = %v, want a missing-binary error", err)
		}
	})

	t.Run("opencode too old", func(t *testing.T) {
		fakeOpenCode(t, "opencode v1.9.9")
		err := (&OpenCode{Home: t.TempDir()}).Check()
		if err == nil || !strings.Contains(err.Error(), "older than 2.0.0") {
			t.Fatalf("Check = %v, want a too-old error", err)
		}
	})

	t.Run("plugin missing, outdated, then current", func(t *testing.T) {
		home := t.TempDir()
		fakeOpenCode(t, "opencode v2.0.1")
		oc := &OpenCode{Home: home}
		if err := oc.Check(); err == nil || !strings.Contains(err.Error(), "recado skill setup") {
			t.Fatalf("Check with no plugin = %v, want an install hint", err)
		}

		shims, err := oc.Shims()
		if err != nil || len(shims) != 1 {
			t.Fatalf("Shims() = %d files, %v; want one plugin", len(shims), err)
		}
		shim := shims[0]
		if err := os.MkdirAll(filepath.Dir(shim.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(shim.Path, []byte("// recado-shim: \"0\"\nold\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := oc.Check(); err == nil || !strings.Contains(err.Error(), "outdated") {
			t.Fatalf("Check with an outdated plugin = %v, want an outdated error", err)
		}

		if err := os.WriteFile(shim.Path, shim.Content, shim.Mode); err != nil {
			t.Fatal(err)
		}
		if err := oc.Check(); err != nil {
			t.Fatalf("Check with a current plugin = %v, want nil", err)
		}
	})
}

func TestDefaultRegistersOpenCode(t *testing.T) {
	h, ok := Default().Lookup("opencode")
	if !ok {
		t.Fatal("Default does not register opencode")
	}
	if !h.QueuesWhileBusy() {
		t.Error("OpenCode must be pushed to mid-turn: delivery \"queue\" parks the prompt")
	}
}

func TestOpenCodePrepareHookReadsDirectory(t *testing.T) {
	dir := t.TempDir()
	plan, err := (&OpenCode{}).PrepareHook(HookRequest{Event: "session-start", CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	var agent store.Agent
	if plan.Configure != nil {
		if err := plan.Configure(&agent); err != nil {
			t.Fatal(err)
		}
	}
	if agent.CWD != dir || agent.Name != store.DeriveName(dir) {
		t.Errorf("configured = cwd %q name %q, want %q / %q", agent.CWD, agent.Name, dir, store.DeriveName(dir))
	}
}

func TestOpenCodePrepareHookIgnoresFileCWD(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	withFile, err := (&OpenCode{}).PrepareHook(HookRequest{Event: "session-start", CWD: file})
	if err != nil {
		t.Fatal(err)
	}
	without, err := (&OpenCode{}).PrepareHook(HookRequest{Event: "session-start"})
	if err != nil {
		t.Fatal(err)
	}
	var got, want store.Agent
	if withFile.Configure != nil {
		if err := withFile.Configure(&got); err != nil {
			t.Fatal(err)
		}
	}
	if without.Configure != nil {
		if err := without.Configure(&want); err != nil {
			t.Fatal(err)
		}
	}
	if got.CWD != want.CWD || got.Name != want.Name {
		t.Errorf("file cwd configured = cwd %q name %q, want cwd %q name %q without it", got.CWD, got.Name, want.CWD, want.Name)
	}
}

func TestOpenCodePrepareHookMovedKeepsSession(t *testing.T) {
	dir := t.TempDir()
	plan, err := (&OpenCode{}).PrepareHook(HookRequest{Event: "session-start", CWD: dir, Moved: true})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.KeepSession {
		t.Error("a moved session start must keep the session")
	}
}

func TestOpenCodeTurnHooksIgnoreSessionStartFlags(t *testing.T) {
	dir := t.TempDir()
	for _, event := range []string{"turn-start", "turn-end"} {
		plan, err := (&OpenCode{}).PrepareHook(HookRequest{Event: event, CWD: dir, Moved: true})
		if err != nil {
			t.Fatal(err)
		}
		if plan.KeepSession {
			t.Errorf("%s kept the session", event)
		}
		if plan.Configure != nil {
			var agent store.Agent
			if err := plan.Configure(&agent); err != nil {
				t.Fatal(err)
			}
			if agent.CWD != "" {
				t.Errorf("%s configured cwd %q", event, agent.CWD)
			}
		}
	}
}

func TestOpenCodeShimsReportNoHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if shims, err := (&OpenCode{}).Shims(); err == nil || len(shims) != 0 {
		t.Fatalf("Shims() = %d files, %v; want the missing-home error", len(shims), err)
	}
}

func TestOpenCodeShimFollowsXDGConfigHome(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	shims, err := (&OpenCode{}).Shims()
	if err != nil || len(shims) != 1 {
		t.Fatalf("Shims() = %d files, %v; want one plugin", len(shims), err)
	}
	want := filepath.Join(dir, "opencode", "plugins", "recado.js")
	if shims[0].Path != want {
		t.Errorf("shim path = %s, want %s", shims[0].Path, want)
	}
}
