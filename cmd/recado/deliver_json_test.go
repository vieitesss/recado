package main

import (
	"fmt"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

func envelopeLine(t *testing.T, to string) string {
	t.Helper()
	env, err := envelope.New(addr.Local("asker"), addr.Local(to), envelope.KindMessage, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
	line, err := env.Line()
	if err != nil {
		t.Fatal(err)
	}
	return string(line)
}

// Machines run different versions, so the bytes `deliver --json` prints are an
// interface.
func TestDeliverJSONBytes(t *testing.T) {
	t.Run("live recipient", func(t *testing.T) {
		a, _ := newTestApp(t, true)
		startSession(t, a, "worker")
		want := `{
  "delivered": [
    {
      "id": "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7",
      "short": "v6t7",
      "to": "recado://local/worker",
      "pushed": true
    }
  ]
}
`
		if got := mustExec(t, a, envelopeLine(t, "worker"), "deliver", "--json"); got != want {
			t.Errorf("deliver --json = %q, want %q", got, want)
		}
	})
	t.Run("gone recipient", func(t *testing.T) {
		a, _ := newTestApp(t, false)
		writeAgent(t, a, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d}`, deadPID))
		want := `{
  "delivered": [
    {
      "id": "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7",
      "short": "v6t7",
      "to": "recado://local/worker",
      "pushed": false,
      "gone": true
    }
  ]
}
`
		if got := mustExec(t, a, envelopeLine(t, "worker"), "deliver", "--json"); got != want {
			t.Errorf("deliver --json = %q, want %q", got, want)
		}
	})
	t.Run("no envelopes", func(t *testing.T) {
		a, _ := newTestApp(t, false)
		want := "{\n  \"delivered\": []\n}\n"
		if got := mustExec(t, a, "", "deliver", "--json"); got != want {
			t.Errorf("deliver --json = %q, want %q", got, want)
		}
	})
}
