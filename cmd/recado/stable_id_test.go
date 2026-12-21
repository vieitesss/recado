package main

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

func TestRelayLosesNothingWhenTheHostnameChanges(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	var host atomic.Value
	host.Store("old-host")
	local.hostname = func() (string, error) { return host.Load().(string), nil }
	localStore, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := localStore.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	remoteStore, err := remote.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := remoteStore.Register(store.Agent{ID: "worker"}); err != nil {
		t.Fatal(err)
	}
	id, err := local.Machines.SelfID()
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("RECADO_ADDR", "manager")
	mustExec(t, local, "", "send", "rpi/worker", "first question")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		cmd := newRootCmd(local)
		cmd.SetArgs([]string{"relay", "rpi"})
		done <- cmd.ExecuteContext(ctx)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("relay did not stop after cancellation")
		}
	}()
	waitFor := func(want ...string) {
		t.Helper()
		sort.Strings(want)
		deadline := time.Now().Add(8 * time.Second)
		for {
			messages, err := localStore.Messages("manager")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, m := range messages {
				got = append(got, m.Envelope.Body)
			}
			sort.Strings(got)
			if strings.Join(got, "|") == strings.Join(want, "|") {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("relay exited: %v", err)
			default:
			}
			if time.Now().After(deadline) {
				log, _ := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.log"))
				t.Fatalf("manager has %q, want %q; relay log: %s", got, want, log)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	// An agent started under the old hostname replies to that name.
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, remote, "", "send", "recado+upstream://old-host/manager", "legacy before")
	waitFor("legacy before")

	host.Store("new-host")

	t.Setenv("RECADO_ADDR", "manager")
	mustExec(t, local, "", "send", "rpi/worker", "second question")
	worker, err := remoteStore.Messages("worker")
	if err != nil || len(worker) != 2 {
		t.Fatalf("worker mailbox = %+v, %v", worker, err)
	}
	for _, m := range worker {
		if got, want := m.Envelope.From.String(), "recado+upstream://"+id+"/manager"; got != want {
			t.Fatalf("sent from %q, want %q", got, want)
		}
	}

	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, remote, "", "send", "recado+upstream://new-host/manager", "built from the new hostname")
	mustExec(t, remote, "", "reply", worker[1].Envelope.ID, "answer by id")
	mustExec(t, remote, "", "send", "recado+upstream://old-host/manager", "legacy after")
	mustExec(t, remote, "", "send", "recado+upstream://stranger/manager", "not for this installation")
	waitFor("legacy before", "built from the new hostname", "answer by id", "legacy after")

	deadline := time.Now().Add(8 * time.Second)
	for {
		log, _ := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.log"))
		if strings.Contains(string(log), `warning: outbox on machine "rpi" holds 1 message for upstream "stranger"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no warning for the stranger's message; relay log: %s", log)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
