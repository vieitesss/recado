package deliver

import (
	"errors"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

func TestRecordedNoticeReasonKeepsAnOldDamagedRecordSafe(t *testing.T) {
	env := envelope.Envelope{To: addr.Address{Machine: "host", Agent: "broken-77", Upstream: true}}
	reason := "damaged registry entry: /home/private/agents/broken-77.json: invalid character"
	got := RecordedNoticeReason(env, reason)
	want := `the registry entry for agent "broken-77" is damaged`
	if got != want {
		t.Fatalf("RecordedNoticeReason = %q, want %q", got, want)
	}
	if strings.Contains(got, "/home/private") || strings.Contains(got, "broken-77.json") {
		t.Fatalf("safe reason leaks local state: %q", got)
	}
}

func TestRecordReasonWritesWhatRecordedNoticeReasonMatches(t *testing.T) {
	env := envelope.Envelope{To: addr.Address{Machine: "host", Agent: "broken-77", Upstream: true}}
	cause := &store.DamagedError{Err: errors.New("agents/broken-77.json: invalid character")}
	recorded := RecordReason(cause)
	if !strings.HasPrefix(recorded, "damaged registry entry: ") || !strings.Contains(recorded, cause.Error()) {
		t.Fatalf("RecordReason = %q, want the damaged prefix and the raw cause", recorded)
	}
	want := `the registry entry for agent "broken-77" is damaged`
	if got := RecordedNoticeReason(env, recorded); got != want {
		t.Fatalf("RecordedNoticeReason = %q, want %q", got, want)
	}
	if got := RecordReason(cause); got != recorded {
		t.Fatalf("RecordReason is not stable: %q then %q", recorded, got)
	}
}
