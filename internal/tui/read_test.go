package tui

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[rel+"/"] = ""
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReadLeavesMailboxesAndRegistryUnchanged(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.Register(store.Agent{
		ID: "live", Harness: "claude", PID: os.Getpid(), CWD: "/work/live",
		State: store.AgentIdle, StateTS: envelope.FormatTime(now), Started: now.Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{
		ID: "gone", Harness: "pi", PID: 1 << 22, CWD: "/work/gone",
		State: store.AgentBusy, StateTS: envelope.FormatTime(now), Started: now.Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("sender"), addr.Local("live"), "message", "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("live", env, false); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(root, "agents", "broken.json")
	if err := os.WriteFile(corrupt, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	before := snapshotTree(t, root)
	rexCalled := false
	list, damaged, err := Read(agents.Lister{
		Root: root,
		Rex: func(...string) ([]byte, error) {
			rexCalled = true
			return nil, nil
		},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if rexCalled {
		t.Error("Read ran rex")
	}
	if len(damaged) != 1 {
		t.Errorf("damaged = %v, want the corrupt entry", damaged)
	}
	if len(list) != 1 || list[0].ID != "live" {
		t.Errorf("list = %+v, want only the live agent", list)
	}
	after := snapshotTree(t, root)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("listing changed state:\nbefore %v\nafter  %v", before, after)
	}
}
