package main

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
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

func TestAgentsJSONCarriesUnreadAndLastMessage(t *testing.T) {
	a, _ := newTestApp(t, false)
	pid := strconv.Itoa(os.Getpid())
	writeAgent(t, a, "worker", `{"harness":"fake","pid":`+pid+`}`)
	writeAgent(t, a, "quiet", `{"harness":"fake","pid":`+pid+`}`)
	st, err := store.Open(a.Root)
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("manager"), addr.Local("worker"), "message", "hello\nsecond", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("worker", env, false); err != nil {
		t.Fatal(err)
	}

	byID := agentsByID(t, a)
	if got := string(byID["worker"]["unread"]); got != "1" {
		t.Errorf("worker unread = %s, want 1", got)
	}
	last := decode[struct {
		From string `json:"from"`
		Time string `json:"time"`
		Text string `json:"text"`
	}](t, string(byID["worker"]["last_message"]))
	if last.From != addr.Local("manager").String() || last.Time != envelope.FormatTime(env.TS) || last.Text != "hello" {
		t.Errorf("worker last_message = %+v, want sender, time and first line", last)
	}
	if got := string(byID["quiet"]["unread"]); got != "0" {
		t.Errorf("quiet unread = %s, want 0", got)
	}
	if got, ok := byID["quiet"]["last_message"]; ok {
		t.Errorf("quiet last_message = %s, want the key absent", got)
	}
}
