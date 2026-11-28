package harness

import "testing"

func TestSetLookupAndDetect(t *testing.T) {
	echo := &Fake{Dir: t.TempDir()}
	set := Set{echo}
	if h, ok := set.Lookup("fake"); !ok || h != echo {
		t.Fatalf("Lookup(fake) = %v, %v", h, ok)
	}
	if _, ok := set.Lookup("pi"); ok {
		t.Error("Lookup(pi) found a harness that is not registered")
	}

	if h, id, ok := set.Detect([]string{"HOME=/tmp"}); ok || h != nil || id != "" {
		t.Errorf("Detect(no harness env) = %v, %q, %v; want nil", h, id, ok)
	}
	if h, id, ok := set.Detect([]string{"FAKE_AGENT_ID=sub-1"}); !ok || h != echo || id != "sub-1" {
		t.Errorf("Detect(fake env) = %v, %q, %v; want the fake harness and sub-1", h, id, ok)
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

// ancestorChain is a process table where names[i] is closer to the calling
// process than names[i+1]: the caller sits at pid 400 and each file up the
// chain is 100 lower.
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

// TestDetectPrefersTheInnermostHarness pins the tie-break ADR 0006 needs: when
// two harnesses recognise the environment, the one hosting the calling process
// is the answer, because an inherited identity is not yours.
func TestDetectPrefersTheInnermostHarness(t *testing.T) {
	const (
		// Both ids are the ones the symptom exported; each harness names a
		// session by its own convention: agy keeps the first 8 hex digits,
		// Codex the last 8.
		codexID    = "01a22336-0000-7000-8000-969a76713fa4"
		codexShort = "76713fa4"
		agyID      = "11111111-1111-1111-1111-111111111111"
		agyShort   = "11111111"
	)
	both := []string{
		"ANTIGRAVITY_CONVERSATION_ID=" + agyID,
		"CODEX_THREAD_ID=" + codexID,
	}

	for _, tc := range []struct {
		name   string
		chain  map[int]process
		except string
		want   string
		wantID string
	}{
		{
			name:   "codex inside agy keeps the codex id",
			chain:  ancestorChain("recado", "sh", "codex", "agy"),
			want:   "codex",
			wantID: codexShort,
		},
		{
			name:   "agy inside codex keeps the agy id",
			chain:  ancestorChain("recado", "sh", "agy", "codex"),
			want:   "agy",
			wantID: agyShort,
		},
		{
			name:   "no harness ancestor falls back to Default order",
			chain:  ancestorChain("recado", "sh", "launchd"),
			want:   "agy",
			wantID: agyShort,
		},
		{
			// Codex is the innermost harness, so the tie-break would pick it if
			// except were ignored; leaving it out hands the answer to agy.
			name:   "except still leaves out the named harness",
			chain:  ancestorChain("recado", "sh", "codex", "launchd"),
			except: "codex",
			want:   "agy",
			wantID: agyShort,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ps := 0
			h, id, ok := Default().detectOther(both, tc.except, 400, func() map[int]process {
				ps++
				return tc.chain
			})
			if !ok || h == nil {
				t.Fatalf("detectOther(%v, %q) found no harness; want %s", both, tc.except, tc.want)
			}
			if h.Name() != tc.want || id != tc.wantID {
				t.Errorf("detectOther(%v, %q) = %s %q; want %s %q", both, tc.except, h.Name(), id, tc.want, tc.wantID)
			}
			if ps > 1 {
				t.Errorf("detecting read the process table %d times; want at most one", ps)
			}
		})
	}
}

// TestDetectReadsNoProcessTableForOneHarness keeps the common case free of the
// ps(1) call: a tie-break that is never needed must not be paid for.
func TestDetectReadsNoProcessTableForOneHarness(t *testing.T) {
	ps := 0
	h, id, ok := Default().detectOther(
		[]string{"CODEX_THREAD_ID=01a22336-0000-7000-8000-969a76713fa4"}, "", 400,
		func() map[int]process {
			ps++
			return nil
		},
	)
	if !ok || h.Name() != "codex" || id != "76713fa4" {
		t.Fatalf("detectOther(codex only) = %v %q %v; want codex 76713fa4", h, id, ok)
	}
	if ps != 0 {
		t.Errorf("detecting one harness read the process table %d times; want none", ps)
	}
}
