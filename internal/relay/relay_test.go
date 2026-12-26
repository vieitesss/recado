package relay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/deliver"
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
