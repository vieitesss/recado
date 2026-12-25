package main

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
)

func TestAgentsJSONCarriesSessionDataAndOmitsItWhenAbsent(t *testing.T) {
	a, _ := newTestApp(t, false)
	pid := strconv.Itoa(os.Getpid())
	started := envelope.FormatTime(time.Now())
	writeAgent(t, a, "new", `{"harness":"claude","pid":`+pid+`,"started":"`+started+`","state":"busy","state_ts":"2026-08-01T10:03:00.000Z","launched_by":"recado://local/manager","model":"claude-sonnet-4-5"}`)
	writeAgent(t, a, "old", `{"harness":"fake","pid":`+pid+`,"cwd":"/work"}`)
	writeAgent(t, a, "gone", `{"harness":"fake","pid":4194304,"started":"`+started+`","state":"busy","state_ts":"2026-08-01T10:03:00.000Z","launched_by":"recado://local/manager","model":"claude-sonnet-4-5"}`)

	byID := agentsByID(t, a)
	for key, want := range map[string]string{
		"launched_by": `"recado://local/manager"`,
		"model":       `"claude-sonnet-4-5"`,
		"started":     `"` + started + `"`,
		"state_ts":    `"2026-08-01T10:03:00.000Z"`,
	} {
		if got := string(byID["new"][key]); got != want {
			t.Errorf("new %s = %s, want %s", key, got, want)
		}
	}
	for _, key := range []string{"launched_by", "model", "started", "state_ts"} {
		if got, ok := byID["old"][key]; ok {
			t.Errorf("old record has %s = %s, want the key absent", key, got)
		}
	}
	if got, ok := byID["gone"]["state_ts"]; ok {
		t.Errorf("gone record has state_ts = %s, want no state_ts", got)
	}
	if got := string(byID["gone"]["launched_by"]); got != `"recado://local/manager"` {
		t.Errorf("gone launched_by = %s, want its recorded creator kept", got)
	}
}
