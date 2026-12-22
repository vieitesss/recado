package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestRewritingAnEntryKeepsItsProcessStart(t *testing.T) {
	rewrites := map[string]func(*Store) error{
		"SetState":     func(s *Store) error { return s.SetState("sub-1", AgentBusy) },
		"RetireOthers": func(s *Store) error { return s.RetireOthers(os.Getpid(), "fake", "newer") },
	}
	for name, rewrite := range rewrites {
		// A re-read would adopt this process: for the first entry it would
		// replace the value, and for an older entry it would invent one.
		for _, stored := range []string{`"an-earlier-process"`, ""} {
			t.Run(name+"/"+stored, func(t *testing.T) {
				s, root := open(t)
				field := ""
				if stored != "" {
					field = `,"proc_start":` + stored
				}
				path := filepath.Join(root, "agents", "sub-1.json")
				if err := os.MkdirAll(filepath.Dir(path), DirMode); err != nil {
					t.Fatal(err)
				}
				record := fmt.Sprintf(`{"harness":"fake","pid":%d%s}`, os.Getpid(), field)
				if err := os.WriteFile(path, []byte(record), FileMode); err != nil {
					t.Fatal(err)
				}

				if err := rewrite(s); err != nil {
					t.Fatal(err)
				}

				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(data, &fields); err != nil {
					t.Fatal(err)
				}
				if string(data) == record {
					t.Fatal("the entry was not rewritten")
				}
				if got := string(fields["proc_start"]); got != stored {
					t.Errorf("proc_start = %s after %s, want %q", got, name, stored)
				}
			})
		}
	}
}
