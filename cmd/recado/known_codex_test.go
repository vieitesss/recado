package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestKnownCodexThreadWinsWhoamiAndSender(t *testing.T) {
	const thread = "01a22336-0000-7000-8000-969a76713fa4"
	const id = "76713fa4"
	a, _ := newForeignApp(t)
	t.Setenv("RECADO_ADDR", "outer")
	t.Setenv("CODEX_THREAD_ID", thread)

	if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/outer" {
		t.Fatalf("whoami without a registry entry = %q, want the launcher's address", got)
	}

	writeAgent(t, a, id, fmt.Sprintf(`{"harness":"codex","pid":%d}`, os.Getpid()))
	if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/"+id {
		t.Fatalf("whoami with a registry entry = %q, want the Codex thread's agent", got)
	}

	writeAgent(t, a, "target", fmt.Sprintf(`{"harness":"codex","pid":%d}`, deadPID))
	mustExec(t, a, "", "send", "target", "hello")
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := st.Messages("target")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Envelope.From.String() != "recado://local/"+id {
		t.Fatalf("sent messages = %+v, want one from the Codex thread's agent", msgs)
	}
}
