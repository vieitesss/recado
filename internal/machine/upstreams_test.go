package machine

import (
	"errors"
	"strings"
	"testing"
)

func mustUpstream(t *testing.T, r *Registry, name, id string) {
	t.Helper()
	got, err := r.LookupUpstream(name)
	if err != nil || got != (Upstream{Name: name, ID: id}) {
		t.Fatalf("LookupUpstream(%q) = %+v, %v; want id %q", name, got, err, id)
	}
}

func mustNoUpstream(t *testing.T, r *Registry, name string) {
	t.Helper()
	if got, err := r.LookupUpstream(name); !errors.Is(err, ErrUnknownPeer) {
		t.Fatalf("LookupUpstream(%q) = %+v, %v; want none", name, got, err)
	}
}

func pinned(t *testing.T, name, id string) *Registry {
	t.Helper()
	r := newRegistry(t)
	if err := r.SetPeer(Peer{Name: name, ID: id, Address: "10.0.0.1", Key: peerKey('a')}); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestUnpinKeepsTheNameWhereThereIsNoMachine(t *testing.T) {
	r := pinned(t, "lap.top", "id-laptop")
	if err := r.Unpin("lap.top"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.LookupPeer("lap.top"); !errors.Is(err, ErrUnknownPeer) {
		t.Fatalf("LookupPeer = %v, want none", err)
	}
	mustUpstream(t, r, "lap.top", "id-laptop")
}

func TestUnpinKeepsNoNameBesideAMachine(t *testing.T) {
	r := pinned(t, "rpi", "id-rpi")
	if err := r.Add("rpi", "ssh", "rpi"); err != nil {
		t.Fatal(err)
	}
	if err := r.Unpin("rpi"); err != nil {
		t.Fatal(err)
	}
	mustNoUpstream(t, r, "rpi")
	if strings.Contains(readFile(t, r), "upstreams") {
		t.Fatalf("machines.toml = %s", readFile(t, r))
	}
	if _, err := r.Lookup("rpi"); err != nil {
		t.Fatal(err)
	}
}

func TestAPinOrMachineReplacesTheKeptName(t *testing.T) {
	for what, replace := range map[string]func(*Registry) error{
		"a pin of the name": func(r *Registry) error {
			return r.SetPeer(Peer{Name: "laptop", ID: "id-new", Address: "10.0.0.2", Key: peerKey('b')})
		},
		"a pin of the id under another name": func(r *Registry) error {
			return r.PinPeer(Peer{Name: "other", ID: "id-laptop", Address: "10.0.0.2", Key: peerKey('b')})
		},
		"machine add": func(r *Registry) error { return r.Add("laptop", "ssh", "laptop") },
		"machine rm":  func(r *Registry) error { return r.Remove("laptop") },
	} {
		t.Run(what, func(t *testing.T) {
			r := pinned(t, "laptop", "id-laptop")
			if err := r.Unpin("laptop"); err != nil {
				t.Fatal(err)
			}
			if err := replace(r); err != nil {
				t.Fatal(err)
			}
			mustNoUpstream(t, r, "laptop")
			if strings.Contains(readFile(t, r), "upstreams") {
				t.Fatalf("machines.toml = %s", readFile(t, r))
			}
		})
	}
}

func TestAMachineOrPeerWinsOverAHandWrittenUpstream(t *testing.T) {
	r := newRegistry(t)
	writeFile(t, r, "[upstreams.a]\nid = \"id-a\"\n\n[machines.a]\nkind = \"ssh\"\ntarget = \"a\"\n")
	mustNoUpstream(t, r, "a")
}

func TestAPeerOrMachineWinsOverAnUpstreamInTheListing(t *testing.T) {
	for what, table := range map[string]string{
		"peer":    "[peers.a]\nid = \"id-new\"\naddress = \"10.0.0.1:1\"\nkey = \"" + peerKey('a') + "\"\n",
		"machine": "[machines.a]\nkind = \"ssh\"\ntarget = \"a\"\n",
	} {
		t.Run(what, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, "[upstreams.a]\nid = \"id-a\"\n\n"+table)
			got, err := r.ListUpstreams()
			if err != nil || len(got) != 0 {
				t.Fatalf("ListUpstreams = %+v, %v; want none", got, err)
			}
		})
	}
}
