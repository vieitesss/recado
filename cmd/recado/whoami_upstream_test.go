package main

import (
	"strings"
	"testing"
)

func TestWhoamiPrintsTheUpstreamAddress(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "asker")
	id, err := a.Machines.SelfID()
	if err != nil {
		t.Fatal(err)
	}
	want := "recado+upstream://" + id + "/asker"
	if got := strings.TrimSpace(mustExec(t, a, "", "whoami", "--upstream")); got != want {
		t.Errorf("whoami --upstream = %q, want %q", got, want)
	}
	got := decode[struct {
		Address  string `json:"address"`
		Upstream string `json:"upstream"`
	}](t, mustExec(t, a, "", "whoami", "--json"))
	if got.Address != "recado://local/asker" || got.Upstream != want {
		t.Errorf("whoami --json = %+v, want upstream %q", got, want)
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/asker" {
		t.Errorf("whoami = %q, want the plain address", got)
	}
}

func TestWhoamiUpstreamDoesNotDependOnTheHostname(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "asker")
	a.hostname = func() (string, error) { return "old-host", nil }
	before := mustExec(t, a, "", "whoami", "--upstream")
	a.hostname = func() (string, error) { return "new-host", nil }
	if after := mustExec(t, a, "", "whoami", "--upstream"); after != before || strings.Contains(after, "host") {
		t.Fatalf("upstream address changed with the hostname: %q then %q", before, after)
	}
}
