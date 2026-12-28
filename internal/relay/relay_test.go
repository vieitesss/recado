package relay

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

func TestEnrollRepairsSendersBeforeDeduplication(t *testing.T) {
	for _, tc := range []struct{ initial, want string }{
		{"manager", "manager\n"},
		{"other\nman", "other\nmanager\n"},
		{"other\nmanager\nmanager", "other\nmanager\n"},
	} {
		t.Run(strings.ReplaceAll(tc.initial, "\n", "/"), func(t *testing.T) {
			root := t.TempDir()
			st, err := store.Open(root)
			if err != nil {
				t.Fatal(err)
			}
			senders := filepath.Join(root, "relay", "rpi.senders")
			if err := os.MkdirAll(filepath.Dir(senders), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(senders, []byte(tc.initial), 0600); err != nil {
				t.Fatal(err)
			}
			r := Relay{Delivery: &deliver.Service{Store: st}, Start: func(string) error { return nil }}
			if err := r.Enroll("rpi", "manager"); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(senders)
			if err != nil || string(data) != tc.want {
				t.Fatalf("senders = %q, %v; want %q", data, err, tc.want)
			}
		})
	}
}

func TestEnrollGivesUpWhenTheSendersLockStaysHeld(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	senders := filepath.Join(root, "relay", "rpi.senders")
	if err := os.MkdirAll(filepath.Dir(senders), 0700); err != nil {
		t.Fatal(err)
	}
	held, err := store.LockFile(senders, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if held != nil {
			store.Unlock(held)
		}
	}()
	r := Relay{Delivery: &deliver.Service{Store: st}, Start: func(string) error { return nil }}
	done := make(chan error, 1)
	go func() { done <- r.Enroll("rpi", "manager") }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), senders) {
			t.Fatalf("Enroll with senders locked = %v, want an error naming %s", err, senders)
		}
	case <-time.After(10 * time.Second):
		store.Unlock(held)
		held = nil
		<-done
		t.Fatal("Enroll waited unbounded on the senders lock")
	}
}

func TestEnrollWaitsForAShortSendersLock(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	senders := filepath.Join(root, "relay", "rpi.senders")
	if err := os.MkdirAll(filepath.Dir(senders), 0700); err != nil {
		t.Fatal(err)
	}
	held, err := store.LockFile(senders, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	r := Relay{Delivery: &deliver.Service{Store: st}, Start: func(string) error { return nil }}
	done := make(chan error, 1)
	go func() { done <- r.Enroll("rpi", "manager") }()
	time.Sleep(100 * time.Millisecond)
	store.Unlock(held)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Enroll after a short wait: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Enroll did not finish after the senders lock was released")
	}
	data, err := os.ReadFile(senders)
	if err != nil || string(data) != "manager\n" {
		t.Fatalf("senders = %q, %v; want manager", data, err)
	}
}

// EnrollConfigured and EnrollLive discard Enroll's error, so they must keep
// waiting for the senders lock instead of giving up and losing the Sender.
func TestEnrollCallersThatDiscardErrorsWaitForTheSendersLock(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, st *store.Store) Relay
		call  func(r Relay)
	}{
		{
			name: "EnrollConfigured",
			setup: func(t *testing.T, st *store.Store) Relay {
				reg := &machine.Registry{Path: filepath.Join(t.TempDir(), "machines.toml"), Kinds: machine.DefaultKinds()}
				if err := reg.Add("rpi", "ssh", "rpi"); err != nil {
					t.Fatal(err)
				}
				return Relay{Delivery: &deliver.Service{Store: st, Machines: reg}, Start: func(string) error { return nil }}
			},
			call: func(r Relay) { r.EnrollConfigured("manager") },
		},
		{
			name: "EnrollLive",
			setup: func(t *testing.T, st *store.Store) Relay {
				if err := st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
					t.Fatal(err)
				}
				return Relay{Delivery: &deliver.Service{Store: st}, Start: func(string) error { return nil }}
			},
			call: func(r Relay) { r.EnrollLive("rpi", addr.Local("manager")) },
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			st, err := store.Open(root)
			if err != nil {
				t.Fatal(err)
			}
			senders := filepath.Join(root, "relay", "rpi.senders")
			if err := os.MkdirAll(filepath.Dir(senders), 0700); err != nil {
				t.Fatal(err)
			}
			held, err := store.LockFile(senders, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
			if err != nil {
				t.Fatal(err)
			}
			released := false
			release := func() {
				if !released {
					released = true
					store.Unlock(held)
				}
			}
			defer release()
			r := tc.setup(t, st)
			done := make(chan struct{})
			go func() {
				tc.call(r)
				close(done)
			}()
			// Hold the lock longer than Enroll's 5 s bound.
			time.Sleep(6 * time.Second)
			release()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("enrollment did not finish after the senders lock was released")
			}
			data, err := os.ReadFile(senders)
			if err != nil || string(data) != "manager\n" {
				t.Fatalf("senders = %q, %v; want manager", data, err)
			}
		})
	}
}

func TestEnrollRecognisesACRLFLine(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	senders := filepath.Join(root, "relay", "rpi.senders")
	if err := os.MkdirAll(filepath.Dir(senders), 0700); err != nil {
		t.Fatal(err)
	}
	initial := "other\r\nmanager\r\n"
	if err := os.WriteFile(senders, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	r := Relay{Delivery: &deliver.Service{Store: st}, Start: func(string) error { return nil }}
	if err := r.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(senders)
	if err != nil || string(data) != initial {
		t.Fatalf("senders = %q, %v; want %q", data, err, initial)
	}
}
