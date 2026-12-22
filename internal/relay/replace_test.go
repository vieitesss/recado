package relay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

// A notice is in flight once its message is past the grace period, recorded
// undeliverable and still listed as failing.
func TestNoticeInFlight(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	r := Relay{Now: func() time.Time { return now }}
	env, err := envelope.New(addr.Local("manager"), addr.Address{Machine: "host", Agent: "ghost", Upstream: true}, envelope.KindMessage, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		failing string
		age     time.Duration
		want    bool
	}{
		"being sent":             {env.ID, undeliverableGrace, true},
		"still within its grace": {env.ID, undeliverableGrace - time.Second, false},
		"another message":        {"other", undeliverableGrace, false},
	} {
		base := filepath.Join(t.TempDir(), "rpi")
		state, err := json.Marshal(map[string]time.Time{tc.failing: now.Add(-tc.age)})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(base+".undeliverable-state", state, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := appendUndeliverable(base+".undeliverable", undeliverableRecord{Envelope: env}); err != nil {
			t.Fatal(err)
		}
		if got, err := r.noticeInFlight(base); err != nil || got != tc.want {
			t.Errorf("%s: noticeInFlight = %t, %v; want %t", name, got, err, tc.want)
		}
	}
}

// Only the Relay resets a corrupt state file: setup just reads it.
func TestNoticeInFlightLeavesCorruptState(t *testing.T) {
	base := filepath.Join(t.TempDir(), "rpi")
	if err := os.WriteFile(base+".undeliverable-state", []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := (Relay{}).noticeInFlight(base); err != nil || got {
		t.Errorf("noticeInFlight = %t, %v; want false", got, err)
	}
	if data, err := os.ReadFile(base + ".undeliverable-state"); err != nil || string(data) != "{" {
		t.Errorf("state = %q, %v; want it unchanged", data, err)
	}
}
