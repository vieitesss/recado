package main

import (
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

func TestTuiHeldCountsByThePinnedID(t *testing.T) {
	a, _ := newTestApp(t, false)
	pin := func(id string) {
		t.Helper()
		if err := a.Machines.SetPeer(machine.Peer{Name: "pi", ID: id, Address: "127.0.0.1:1", Key: "sha256:" + strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
	}
	count := func() map[string]int {
		t.Helper()
		got, err := a.tuiHeld()()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	pin("old-id")
	if got := count(); got["pi"] != 0 {
		t.Errorf("counts with nothing held = %v", got)
	}
	if _, err := os.Stat(a.Root); !os.IsNotExist(err) {
		t.Fatalf("counting created the state folder: %v", err)
	}

	st, err := store.Open(a.Root)
	if err != nil {
		t.Fatal(err)
	}
	to, err := addr.Parse("recado://pi/worker")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("asker"), to, envelope.KindMessage, "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EnqueueHeld("old-id", env, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, want := count(), (map[string]int{"pi": 1}); !maps.Equal(got, want) {
		t.Errorf("counts = %v, want %v", got, want)
	}

	pin("new-id")
	if got := count(); got["pi"] != 0 {
		t.Errorf("counts after pi was pinned under a new id = %v", got)
	}
}
