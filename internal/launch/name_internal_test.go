package launch

import (
	"bytes"
	"crypto/rand"
	"testing"

	"github.com/vieitesss/recado/internal/launch/state"
)

func TestLaunchNameSkipsRecordedLaunchStateNames(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	oldReader := rand.Reader
	rand.Reader = bytes.NewReader(append(bytes.Repeat([]byte{0}, 6), bytes.Repeat([]byte{1}, 6)...))
	t.Cleanup(func() { rand.Reader = oldReader })

	first := launchName("build")
	if first != "subagent-build-aaaaaa" {
		t.Fatalf("first name = %q, want subagent-build-aaaaaa", first)
	}
	store := state.Open()
	if err := store.Write(state.Record{Window: "win-1", Name: first}); err != nil {
		t.Fatalf("write state record: %v", err)
	}

	second := launchName("build")
	if second == first {
		t.Fatalf("launchName reused recorded state name %q", first)
	}
	if second != "subagent-build-bbbbbb" {
		t.Fatalf("second name = %q, want next random name subagent-build-bbbbbb", second)
	}
}

func TestLaunchNameSkipsSuffixUsedByAnotherStage(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	oldReader := rand.Reader
	rand.Reader = bytes.NewReader(append(bytes.Repeat([]byte{0}, 6), bytes.Repeat([]byte{1}, 6)...))
	t.Cleanup(func() { rand.Reader = oldReader })

	store := state.Open()
	if err := store.Write(state.Record{Window: "win-1", Name: "subagent-review-aaaaaa"}); err != nil {
		t.Fatalf("write state record: %v", err)
	}
	got := launchName("build")
	if got != "subagent-build-bbbbbb" {
		t.Fatalf("launchName = %q, want subagent-build-bbbbbb after suffix aaaaaa was taken", got)
	}
}
