package recado_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/launch/recado"
	"github.com/vieitesss/recado/internal/relay"
	"github.com/vieitesss/recado/internal/store"
)

func TestEnrollReturnRouteEnrollsCallerAndStartsRelay(t *testing.T) {
	root := setRecadoStateDir(t)
	st, err := store.Open(root)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	var started []string
	r := relay.Relay{
		Delivery: &deliver.Service{Store: st},
		Start: func(machine string) error {
			started = append(started, machine)
			return nil
		},
	}
	if err := recado.EnrollReturnRoute(r, "rpi", addr.Local("manager")); err != nil {
		t.Fatalf("enroll return route: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, "relay", "rpi.senders"))
	if err != nil {
		t.Fatalf("read relay senders: %v", err)
	}
	if got, want := string(data), "manager\n"; got != want {
		t.Fatalf("relay senders = %q, want %q", got, want)
	}
	if len(started) != 1 || started[0] != "rpi" {
		t.Fatalf("relays started = %v, want [rpi]", started)
	}
}
