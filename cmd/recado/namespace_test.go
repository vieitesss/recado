package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestForeignNamespaceEntryIsGoneAndAcceptsStoredSend(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "foreign", fmt.Sprintf(`{"harness":"fake","pid":%d,"pid_namespace":"pid:[foreign]"}`, os.Getpid()))

	var liveList struct {
		Agents []json.RawMessage `json:"agents"`
	}
	if err := json.Unmarshal([]byte(mustExec(t, a, "", "agents", "--json")), &liveList); err != nil {
		t.Fatal(err)
	}
	if len(liveList.Agents) != 0 {
		t.Errorf("agents --json = %s, want no live agent", liveList.Agents)
	}
	byID := agentsByID(t, a)
	if got := string(byID["foreign"]["live"]); got != "false" {
		t.Errorf("agents --all live = %s, want false", got)
	}

	t.Setenv("RECADO_ADDR", "asker")
	if out := mustExec(t, a, "", "send", "foreign", "hello"); out == "" {
		t.Error("send to foreign entry printed nothing")
	}
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := st.Messages("foreign")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Envelope.Body != "hello" || msgs[0].Envelope.From.String() != "recado://local/asker" {
		t.Fatalf("messages = %+v, want one stored message from asker", msgs)
	}

	startSession(t, a, "local")
	if _, err := os.Stat(filepath.Join(a.Root, "agents", "foreign.json")); err != nil {
		t.Errorf("foreign entry left active: %v", err)
	}
	if _, err := os.Stat(filepath.Join(a.Root, "agents", "gone", "foreign.json")); !os.IsNotExist(err) {
		t.Errorf("foreign entry was archived: %v", err)
	}
}
