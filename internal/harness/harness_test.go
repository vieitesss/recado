package harness

import (
	"regexp"
	"slices"
	"testing"
)

func TestSetLookup(t *testing.T) {
	echo := &Fake{Dir: t.TempDir()}
	set := Set{echo}
	if h, ok := set.Lookup("fake"); !ok || h != echo {
		t.Fatalf("Lookup(fake) = %v, %v", h, ok)
	}
	if _, ok := set.Lookup("pi"); ok {
		t.Error("Lookup(pi) found a harness that is not registered")
	}
}

func TestSingleSessionIsAPerHarnessCapability(t *testing.T) {
	for _, name := range []string{"claude", "pi"} {
		h, ok := Default().Lookup(name)
		if !ok {
			t.Fatalf("Default() has no %s harness", name)
		}
		single, ok := h.(SingleSession)
		if !ok || !single.SingleSession() {
			t.Errorf("%s does not report one session per process, so /clear leaves its old ids live", name)
		}
	}
	for _, name := range []string{"opencode", "agy"} {
		h, ok := Default().Lookup(name)
		if !ok {
			t.Fatalf("Default() has no %s harness", name)
		}
		if single, ok := h.(SingleSession); !ok || single.SingleSession() {
			t.Errorf("%s reports one session per process, though its server can host several conversations", name)
		}
	}
}

func TestDefaultHarnessFacts(t *testing.T) {
	want := map[string]struct {
		vars     []string
		asking   bool
		resumed  bool
		failOpen bool
	}{
		"pi":       {},
		"claude":   {vars: []string{"CLAUDECODE"}, asking: true, resumed: true, failOpen: true},
		"opencode": {},
		"agy":      {vars: []string{"ANTIGRAVITY_CONVERSATION_ID", "ANTIGRAVITY_LS_ADDRESS", "ANTIGRAVITY_CSRF_TOKEN"}, failOpen: true},
		"codex":    {vars: []string{"CODEX_THREAD_ID", "CODEX_SESSION_ID"}, asking: true, resumed: true, failOpen: true},
	}
	namePattern := regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	seen := map[string]bool{}
	for _, h := range Default() {
		seen[h.Name()] = true
		w, ok := want[h.Name()]
		if !ok {
			t.Errorf("Default() includes %q without an entry in TestDefaultHarnessFacts", h.Name())
			continue
		}
		var vars []string
		if env, ok := h.(SessionVars); ok {
			vars = env.SessionVars()
		}
		gotVars, wantVars := slices.Clone(vars), slices.Clone(w.vars)
		slices.Sort(gotVars)
		slices.Sort(wantVars)
		if !slices.Equal(gotVars, wantVars) {
			t.Errorf("%s session variables = %v, want %v", h.Name(), gotVars, wantVars)
		}
		for _, name := range vars {
			if !namePattern.MatchString(name) {
				t.Errorf("%s session variable %q is not a plain variable name", h.Name(), name)
			}
		}
		var asking, resumed, failOpen bool
		if policy, ok := h.(HookFailurePolicy); ok {
			asking = policy.IgnoreFailure("asking")
			resumed = policy.IgnoreFailure("resumed")
			if policy.IgnoreFailure("turn-end") {
				t.Errorf("%s ignores a failed turn-end hook", h.Name())
			}
		}
		if hooks, ok := h.(Hooks); ok {
			failOpen = hooks.FailOpen()
		}
		if asking != w.asking || resumed != w.resumed || failOpen != w.failOpen {
			t.Errorf("%s ignores asking/resumed = %v/%v and fails open = %v, want %v/%v and %v", h.Name(), asking, resumed, failOpen, w.asking, w.resumed, w.failOpen)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("Default() has no %s harness, which TestDefaultHarnessFacts pins", name)
		}
	}
}

func ancestorChain(names ...string) map[int]process {
	table := make(map[int]process)
	for i, name := range names {
		pid := 400 - 100*i
		parent := 1
		if i+1 < len(names) {
			parent = 400 - 100*(i+1)
		}
		table[pid] = process{parent: parent, command: "/usr/local/bin/" + name}
	}
	return table
}

func TestLookupEnvUsesFirstOccurrence(t *testing.T) {
	env := []string{"RECADO_STATE_DIR=/first", "HOME=/home/u", "RECADO_STATE_DIR=/second"}
	if got, ok := LookupEnv(env, "RECADO_STATE_DIR"); got != "/first" || !ok {
		t.Errorf("LookupEnv = %q, %v; want the first occurrence /first, true", got, ok)
	}
	if got, ok := LookupEnv(env, "MISSING"); got != "" || ok {
		t.Errorf("LookupEnv missing = %q, %v; want empty, false", got, ok)
	}
	if got, ok := LookupEnv([]string{"RECADO_STATE_DIR=", "RECADO_STATE_DIR=/second"}, "RECADO_STATE_DIR"); got != "" || ok {
		t.Errorf("LookupEnv empty first = %q, %v; want empty, false", got, ok)
	}
}
