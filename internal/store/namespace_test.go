package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestRegisterRecordsPIDNamespace(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no PID namespace reader on this OS")
	}
	s, root := open(t)
	register(t, s, "sub-1", os.Getpid())

	got, err := s.Lookup("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	want := pidNamespace()
	if runtime.GOOS == "linux" {
		if want == "" {
			t.Fatal("Linux has no PID namespace")
		}
		if got.PIDNamespace != want {
			t.Errorf("PIDNamespace = %q, want %q", got.PIDNamespace, want)
		}
		data, err := os.ReadFile(filepath.Join(root, "agents", "sub-1.json"))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["pid_namespace"]) != `"`+want+`"` {
			t.Errorf("registry pid_namespace = %s, want %q", fields["pid_namespace"], want)
		}
	} else if got.PIDNamespace != "" {
		t.Errorf("PIDNamespace = %q on %s, want empty", got.PIDNamespace, runtime.GOOS)
	}
}

func TestEntryFromAnotherPIDNamespace(t *testing.T) {
	s, root := open(t)
	if err := s.Register(Agent{
		ID:      "foreign",
		Harness: "fake",
		PID:     os.Getpid(),
		Started: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	a, err := s.Lookup("foreign")
	if err != nil {
		t.Fatal(err)
	}
	a.PIDNamespace = "pid:[foreign-namespace]"
	if err := s.Rewrite(a); err != nil {
		t.Fatal(err)
	}

	if a.Live() {
		t.Error("a foreign-namespace entry is live here")
	}
	if err := s.RetireOthers(os.Getpid(), "fake", "keep"); err != nil {
		t.Fatal(err)
	}
	if after, err := s.Lookup("foreign"); err != nil || after.Retired {
		t.Errorf("foreign entry after RetireOthers = retired %v, %v; want untouched", after.Retired, err)
	}

	a, err = s.Lookup("foreign")
	if err != nil {
		t.Fatal(err)
	}
	a.PID = deadPID
	if err := s.Rewrite(a); err != nil {
		t.Fatal(err)
	}
	archiveGone(t, s, "")
	if _, err := os.Stat(filepath.Join(root, "agents", "foreign.json")); err != nil {
		t.Errorf("foreign entry was moved out of active: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "agents", "gone", "foreign.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("foreign entry was archived: %v", err)
	}

	a, err = s.Lookup("foreign")
	if err != nil {
		t.Fatal(err)
	}
	a.PIDNamespace = ""
	if err := s.Rewrite(a); err != nil {
		t.Fatal(err)
	}
	archiveGone(t, s, "")
	if _, err := os.Stat(filepath.Join(root, "agents", "gone", "foreign.json")); err != nil {
		t.Errorf("entry without a namespace was not archived: %v", err)
	}
}
