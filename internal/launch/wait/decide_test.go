package wait

import (
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/launch/rex"
)

func TestDecideHarnessErrorGrace(t *testing.T) {
	base := time.Unix(1000, 0)
	cfg := Config{Name: "subagent-build-widget", Window: "win-1", Report: "/tmp/report.md", ErrorGraceTimeout: 30 * time.Second}
	obs := Observation{Process: rex.StatusRunning, ErrorLine: "API Error: 429 rate limit exceeded"}

	t.Run("unregistered agent ends immediately", func(t *testing.T) {
		dec, _ := Decide(base, obs, State{}, cfg)
		if !dec.Done || dec.Reason != "harness-error" || dec.Line != obs.ErrorLine {
			t.Fatalf("Decide = %+v, want harness-error", dec)
		}
	})

	t.Run("registered idle agent waits the grace", func(t *testing.T) {
		obs := obs
		obs.ErrorAgentRegistered = true
		dec, st := Decide(base, obs, State{}, cfg)
		if dec.Done {
			t.Fatalf("Decide at start = %+v, want still waiting", dec)
		}
		dec, st = Decide(base.Add(29*time.Second), obs, st, cfg)
		if dec.Done {
			t.Fatalf("Decide before grace = %+v, want still waiting", dec)
		}
		dec, _ = Decide(base.Add(30*time.Second), obs, st, cfg)
		if !dec.Done || dec.Reason != "harness-error" || dec.Line != obs.ErrorLine {
			t.Fatalf("Decide at grace = %+v, want harness-error", dec)
		}
	})

	t.Run("immediate quota error ignores busy state and grace", func(t *testing.T) {
		quota := obs
		quota.ErrorLine = "Quota limit reached  (Google AI Pro)"
		quota.ErrorImmediate = true
		quota.ErrorAgentRegistered = true
		quota.ErrorAgentBusy = true
		dec, _ := Decide(base, quota, State{}, cfg)
		if !dec.Done || dec.Reason != "harness-error" || dec.Line != quota.ErrorLine {
			t.Fatalf("Decide = %+v, want immediate harness-error", dec)
		}
	})

	t.Run("busy agent resets the grace and delays the error", func(t *testing.T) {
		registered := obs
		registered.ErrorAgentRegistered = true
		busy := registered
		busy.ErrorAgentBusy = true

		dec, st := Decide(base, registered, State{}, cfg)
		if dec.Done {
			t.Fatalf("Decide idle start = %+v, want waiting", dec)
		}
		dec, st = Decide(base.Add(20*time.Second), registered, st, cfg)
		if dec.Done {
			t.Fatalf("Decide idle before grace = %+v, want waiting", dec)
		}
		dec, st = Decide(base.Add(25*time.Second), busy, st, cfg)
		if dec.Done {
			t.Fatalf("Decide busy = %+v, want waiting", dec)
		}
		dec, st = Decide(base.Add(60*time.Second), registered, st, cfg)
		if dec.Done {
			t.Fatalf("Decide after busy, first idle poll = %+v, want fresh grace", dec)
		}
		dec, st = Decide(base.Add(89*time.Second), registered, st, cfg)
		if dec.Done {
			t.Fatalf("Decide one second before grace = %+v, want waiting", dec)
		}
		dec, _ = Decide(base.Add(90*time.Second), registered, st, cfg)
		if !dec.Done || dec.Reason != "harness-error" {
			t.Fatalf("Decide at grace = %+v, want harness-error", dec)
		}
	})
}
