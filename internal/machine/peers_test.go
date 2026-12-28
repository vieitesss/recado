package machine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var testKey = "sha256:" + strings.Repeat("ab", 32)

func peerKey(c byte) string {
	return "sha256:" + strings.Repeat(string(c), 64)
}

func TestPeersRoundTrip(t *testing.T) {
	r := newRegistry(t)
	if got, err := r.ListPeers(); err != nil || len(got) != 0 {
		t.Fatalf("ListPeers() without a file = %+v, %v; want empty", got, err)
	}
	if got, err := r.SelfListen(); err != nil || got != "" {
		t.Fatalf("SelfListen() without listen = %q, %v; want empty", got, err)
	}

	p1 := Peer{Name: "rpi", ID: "id-rpi", Address: "rpi.lan", Key: peerKey('a')}
	p2 := Peer{Name: "nas", ID: "id-nas", Address: "100.64.0.2:2200", Key: peerKey('b')}
	for _, p := range []Peer{p1, p2} {
		if err := r.SetPeer(p); err != nil {
			t.Fatalf("SetPeer(%+v): %v", p, err)
		}
	}
	wantP1 := p1
	wantP1.Address = "rpi.lan:17236"
	got, err := r.ListPeers()
	if err != nil {
		t.Fatal(err)
	}
	want := []Peer{p2, wantP1}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ListPeers() = %+v, want %+v (sorted by name)", got, want)
	}
	if p, err := r.LookupPeer("rpi"); err != nil || p != wantP1 {
		t.Errorf("LookupPeer(rpi) = %+v, %v; want %+v", p, err, wantP1)
	}
	if p, err := r.LookupPeerByID("id-nas"); err != nil || p != p2 {
		t.Errorf("LookupPeerByID(id-nas) = %+v, %v; want %+v", p, err, p2)
	}
	if _, err := r.LookupPeer("nope"); !errors.Is(err, ErrUnknownPeer) || !strings.Contains(err.Error(), "nas, rpi") {
		t.Errorf("LookupPeer(unknown) = %v, want ErrUnknownPeer listing nas, rpi", err)
	}
	if _, err := r.LookupPeerByID("nope"); !errors.Is(err, ErrUnknownPeer) || !strings.Contains(err.Error(), "id-nas, id-rpi") {
		t.Errorf("LookupPeerByID(unknown) = %v, want ErrUnknownPeer listing ids", err)
	}

	replacement := Peer{Name: "rpi", ID: "id-rpi2", Address: "rpi2.lan:17237", Key: peerKey('c')}
	if err := r.SetPeer(replacement); err != nil {
		t.Fatalf("SetPeer(replacement): %v", err)
	}
	got, err = r.ListPeers()
	if err != nil || len(got) != 2 {
		t.Fatalf("ListPeers() after replace = %+v, %v", got, err)
	}
	if got[1] != replacement {
		t.Errorf("replaced peer = %+v, want %+v", got[1], replacement)
	}
	if _, err := r.LookupPeerByID("id-rpi"); !errors.Is(err, ErrUnknownPeer) {
		t.Errorf("LookupPeerByID(old id) = %v, want ErrUnknownPeer", err)
	}
	info, err := os.Stat(r.Path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("registry file = %v, %v; want mode 0600", info, err)
	}
}

func TestListenRoundTripAndValidation(t *testing.T) {
	cases := map[string]struct {
		value, want string
	}{
		"IPv4 without port": {`"100.64.0.1"`, "100.64.0.1:17236"},
		"IPv4 with port":    {`"100.64.0.1:17240"`, "100.64.0.1:17240"},
		"IPv6 without port": {`"fd7a:115c::1"`, "[fd7a:115c::1]:17236"},
		"IPv6 with port":    {`"[fd7a:115c::1]:17240"`, "[fd7a:115c::1]:17240"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, "[self]\nid = \"me\"\nlisten = "+tc.value+" # mine\n")
			got, err := r.SelfListen()
			if err != nil || got != tc.want {
				t.Fatalf("SelfListen() = %q, %v; want %q", got, err, tc.want)
			}
			if id, err := r.SelfID(); err != nil || id != "me" {
				t.Fatalf("SelfID() = %q, %v", id, err)
			}
		})
	}

	for name, value := range map[string]string{
		"IPv4 wildcard":                  `"0.0.0.0"`,
		"IPv4 wildcard port":             `"0.0.0.0:17236"`,
		"IPv6 wildcard":                  `"::"`,
		"IPv6 wildcard port":             `"[::]:17236"`,
		"IPv4-mapped IPv6 wildcard":      `"::ffff:0.0.0.0"`,
		"IPv4-mapped IPv6 wildcard port": `"[::ffff:0.0.0.0]:5"`,
		"zoned IPv6 wildcard":            `"::%eth0"`,
		"zoned IPv6 wildcard port":       `"[::%eth0]:5"`,
		"empty host":                     `":17236"`,
		"empty address":                  `""`,
		"hostname not an IP":             `"rpi.lan"`,
		"address with spaces":            `"100.64.0.1 17236"`,
		"bad port":                       `"100.64.0.1:99999"`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, "[self]\nlisten = "+value+"\n")
			if got, err := r.SelfListen(); err == nil {
				t.Fatalf("SelfListen() = %q, want wildcard refusal", got)
			} else if !strings.HasPrefix(err.Error(), r.Path+":2: ") {
				t.Errorf("error = %q, want file and line prefix %q", err, r.Path+":2: ")
			}
		})
	}
}

func TestPeerAddressForms(t *testing.T) {
	cases := map[string]string{
		"host":           "rpi.lan:17236",
		"host with port": "rpi.lan:2200",
		"IPv4":           "100.64.0.1:17236",
		"IPv6":           "[fd7a::1]:17236",
		"bracketed IPv6": "[fd7a::1]:17236",
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			addr := map[string]string{
				"host":           "rpi.lan",
				"host with port": "rpi.lan:2200",
				"IPv4":           "100.64.0.1",
				"IPv6":           "fd7a::1",
				"bracketed IPv6": "[fd7a::1]:17236",
			}[name]
			r := newRegistry(t)
			if err := r.SetPeer(Peer{Name: "rpi", ID: "id-rpi", Address: addr, Key: testKey}); err != nil {
				t.Fatal(err)
			}
			p, err := r.LookupPeer("rpi")
			if err != nil || p.Address != want {
				t.Errorf("LookupPeer().Address = %q, %v; want %q", p.Address, err, want)
			}
		})
	}
}

func TestPeerRefusalsNameTheFileAndLine(t *testing.T) {
	long := strings.Repeat("a", 64)
	cases := map[string]struct {
		file string
		line int
	}{
		"missing id": {
			"[peers.rpi]\naddress = \"rpi.lan\"\nkey = \"" + testKey + "\"\n", 3,
		},
		"missing address": {
			"[peers.rpi]\nid = \"id-rpi\"\nkey = \"" + testKey + "\"\n", 3,
		},
		"missing key": {
			"[peers.rpi]\nid = \"id-rpi\"\naddress = \"rpi.lan\"\n", 3,
		},
		"empty id": {
			"[peers.rpi]\nid = \"\"\naddress = \"rpi.lan\"\nkey = \"" + testKey + "\"\n", 2,
		},
		"bad id": {
			"[peers.rpi]\nid = \"no/slash\"\naddress = \"rpi.lan\"\nkey = \"" + testKey + "\"\n", 2,
		},
		"bad address": {
			"[peers.rpi]\nid = \"id-rpi\"\naddress = \"rpi.lan:99999\"\nkey = \"" + testKey + "\"\n", 3,
		},
		"address host starts with dash": {
			"[peers.rpi]\nid = \"id-rpi\"\naddress = \"-oProxyCommand=x\"\nkey = \"" + testKey + "\"\n", 3,
		},
		"bad key": {
			"[peers.rpi]\nid = \"id-rpi\"\naddress = \"rpi.lan\"\nkey = \"sha256:" + strings.Repeat("A", 64) + "\"\n", 4,
		},
		"empty key": {
			"[peers.rpi]\nid = \"id-rpi\"\naddress = \"rpi.lan\"\nkey = \"\"\n", 4,
		},
		"shorter key": {
			"[peers.rpi]\nid = \"id-rpi\"\naddress = \"rpi.lan\"\nkey = \"" + long + "\"\n", 4,
		},
		"duplicate key in table": {
			"[peers.rpi]\nid = \"id-rpi\"\nid = \"id-other\"\naddress = \"rpi.lan\"\nkey = \"" + testKey + "\"\n", 3,
		},
		"duplicate table": {
			"[peers.rpi]\nid = \"id-rpi\"\naddress = \"rpi.lan\"\nkey = \"" + testKey + "\"\n[peers.rpi]\nid = \"id-other\"\naddress = \"rpi2.lan\"\nkey = \"" + testKey + "\"\n", 5,
		},
		"array table": {
			"[[peers.rpi]]\nid = \"id-rpi\"\n", 1,
		},
		"peers table as key": {
			"[peers]\nrpi = { id = \"id-rpi\", address = \"rpi.lan\", key = \"" + testKey + "\" }\n", 2,
		},
		"dotted peer field": {
			"[peers]\nrpi.id = \"id-rpi\"\n", 2,
		},
		"top level peers": {
			"peers.rpi.id = \"id-rpi\"\n", 1,
		},
		"unknown trailing text": {
			"[peers.rpi]\nid = \"id-rpi\" nope\naddress = \"rpi.lan\"\nkey = \"" + testKey + "\"\n", 2,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, tc.file)
			got, err := r.ListPeers()
			if err == nil {
				t.Fatalf("ListPeers() = %+v, want an error", got)
			}
			want := fmt.Sprintf("%s:%d: ", r.Path, tc.line)
			if !strings.HasPrefix(err.Error(), want) {
				t.Errorf("error = %q, want prefix %q", err, want)
			}
			if _, err := r.List(); err == nil {
				t.Error("List() accepted a broken [peers] table")
			}
		})
	}
}

func TestPeerNamesAndIDsDoNotCollide(t *testing.T) {
	cases := map[string]string{
		"peer name equals self id": `[self]
id = "me"
[peers.me]
id = "id-me"
address = "me.lan"
key = "` + testKey + `"
`,
		"peer id equals self id": `[self]
id = "me"
[peers.rpi]
id = "me"
address = "rpi.lan"
key = "` + testKey + `"
`,
		"peer id equals another peer name": `[peers.rpi]
id = "id-rpi"
address = "rpi.lan"
key = "` + testKey + `"
[peers.nas]
id = "rpi"
address = "nas.lan"
key = "` + testKey + `"
`,
		"peer name equals another peer id": `[peers.rpi]
id = "id-rpi"
address = "rpi.lan"
key = "` + testKey + `"
[peers.id-rpi]
id = "id-nas"
address = "nas.lan"
key = "` + testKey + `"
`,
		"peer id equals a machine name": `[machines.rpi]
kind = "ssh"
target = "rpi"
[peers.nas]
id = "rpi"
address = "nas.lan"
key = "` + testKey + `"
`,
		"two peers share an id": `[peers.rpi]
id = "same"
address = "rpi.lan"
key = "` + testKey + `"
[peers.nas]
id = "same"
address = "nas.lan"
key = "` + testKey + `"
`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, content)
			if _, err := r.ListPeers(); err == nil {
				t.Fatalf("ListPeers() accepted %s", name)
			} else if !strings.Contains(err.Error(), r.Path+":") {
				t.Errorf("error %q does not name the file and line", err)
			}
			if _, err := r.List(); err == nil {
				t.Errorf("List() accepted %s", name)
			}
		})
	}
}

func TestPeerMayShareANameWithAMachine(t *testing.T) {
	r := newRegistry(t)
	if err := r.Add("rpi", "ssh", "pi@rpi.lan"); err != nil {
		t.Fatal(err)
	}
	p := Peer{Name: "rpi", ID: "id-rpi", Address: "rpi.lan", Key: testKey}
	if err := r.SetPeer(p); err != nil {
		t.Fatalf("SetPeer on a machine name: %v", err)
	}
	p.Address = "rpi.lan:17236"
	got, err := r.ListPeers()
	if err != nil || !reflect.DeepEqual(got, []Peer{p}) {
		t.Fatalf("ListPeers() = %+v, %v; want %+v", got, err, p)
	}
	if m, err := r.Lookup("rpi"); err != nil || m.Kind != "ssh" {
		t.Fatalf("Lookup(rpi) = %+v, %v; want the machine unchanged", m, err)
	}
	if err := r.RemovePeer("rpi"); err != nil {
		t.Fatal(err)
	}
	if m, err := r.Lookup("rpi"); err != nil || m.Kind != "ssh" {
		t.Errorf("RemovePeer removed the machine: %+v, %v", m, err)
	}
}

func TestSetPeerValidatesAndRefusesCollisions(t *testing.T) {
	r := newRegistry(t)
	if err := r.Add("rpi", "ssh", "rpi"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, r, `[self]
id = "me"
`+readFile(t, r))
	if err := r.SetPeer(Peer{Name: "nas", ID: "id-nas", Address: "nas.lan", Key: testKey}); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, r)
	bad := []Peer{
		{Name: "me", ID: "id-new", Address: "x.lan", Key: testKey},
		{Name: "new", ID: "me", Address: "x.lan", Key: testKey},
		{Name: "id-nas", ID: "id-new", Address: "x.lan", Key: testKey},
		{Name: "new", ID: "rpi", Address: "x.lan", Key: testKey},
		{Name: "new", ID: "nas", Address: "x.lan", Key: testKey},
		{Name: "new", ID: "id-nas", Address: "x.lan", Key: testKey},
		{Name: "new", ID: "id-new", Address: "", Key: testKey},
		{Name: "new", ID: "id-new", Address: "x.lan:bad", Key: testKey},
		{Name: "new", ID: "id-new", Address: "x.lan", Key: "no"},
		{Name: "local", ID: "id-new", Address: "x.lan", Key: testKey},
	}
	for _, p := range bad {
		if err := r.SetPeer(p); !errors.Is(err, ErrInvalidPeer) {
			t.Errorf("SetPeer(%+v) = %v, want ErrInvalidPeer", p, err)
		}
	}
	if got := readFile(t, r); got != before {
		t.Errorf("failed SetPeer changed the registry:\n%s\nwant:\n%s", got, before)
	}
	if err := r.Add("id-nas", "ssh", "x"); !errors.Is(err, ErrInvalidMachine) {
		t.Errorf("Add with a peer id as name = %v, want ErrInvalidMachine", err)
	}
	if err := r.Add("me", "ssh", "x"); !errors.Is(err, ErrInvalidMachine) {
		t.Errorf("Add with the self id as name = %v, want ErrInvalidMachine", err)
	}
	// A machine name is not a peer id, so a peer can still use it.
	if err := r.SetPeer(Peer{Name: "new", ID: "id-new", Address: "x.lan", Key: testKey}); err != nil {
		t.Fatalf("SetPeer valid: %v", err)
	}
}

func TestPeerNameMayEqualItsOwnID(t *testing.T) {
	for name, content := range map[string]string{
		"peer only": `[peers.pi]
id = "pi"
address = "pi.lan"
key = "` + testKey + `"
`,
		"with a machine of the same name": `[machines.pi]
kind = "ssh"
target = "pi"
[peers.pi]
id = "pi"
address = "pi.lan"
key = "` + testKey + `"
`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, content)
			peers, err := r.ListPeers()
			if err != nil || len(peers) != 1 || peers[0].Name != "pi" || peers[0].ID != "pi" {
				t.Fatalf("ListPeers() = %+v, %v; want peer pi with id pi", peers, err)
			}
			if _, err := r.List(); err != nil {
				t.Fatalf("List() = %v, want the file to load", err)
			}
		})
	}

	t.Run("SetPeer", func(t *testing.T) {
		r := newRegistry(t)
		if err := r.Add("pi", "ssh", "pi"); err != nil {
			t.Fatal(err)
		}
		p := Peer{Name: "pi", ID: "pi", Address: "pi.lan", Key: testKey}
		if err := r.SetPeer(p); err != nil {
			t.Fatalf("SetPeer(name=id) = %v, want accepted", err)
		}
		p.Address = "pi.lan:17236"
		if got, err := r.LookupPeer("pi"); err != nil || got != p {
			t.Fatalf("LookupPeer(pi) = %+v, %v; want %+v", got, err, p)
		}
	})

	t.Run("Add a machine with a peer's own id as name", func(t *testing.T) {
		r := newRegistry(t)
		if err := r.SetPeer(Peer{Name: "pi", ID: "pi", Address: "pi.lan", Key: testKey}); err != nil {
			t.Fatal(err)
		}
		if err := r.Add("pi", "ssh", "pi"); err != nil {
			t.Fatalf("Add(pi) = %v, want accepted", err)
		}
		if _, err := r.Lookup("pi"); err != nil {
			t.Fatalf("Lookup(pi) = %v, want the machine", err)
		}
	})
}

func TestMachineNameMayEqualSelfID(t *testing.T) {
	r := newRegistry(t)
	writeFile(t, r, `[self]
id = "far"

[machines.far]
kind = "ssh"
target = "far"
`)
	got, err := r.List()
	if err != nil || len(got) != 1 || got[0].Name != "far" {
		t.Fatalf("List() = %+v, %v; want machine far", got, err)
	}
	if m, err := r.Lookup("far"); err != nil || m.Target != "far" {
		t.Fatalf("Lookup(far) = %+v, %v; want the machine", m, err)
	}
	if err := r.Remove("far"); err != nil {
		t.Fatalf("Remove(far) = %v, want accepted", err)
	}
}

func TestSetPeerRefusesANameTooLongForItsRelayStateFiles(t *testing.T) {
	r := newRegistry(t)
	fit := strings.Repeat("p", maxNameLen)
	if err := r.SetPeer(Peer{Name: fit, ID: "id-fit", Address: "fit.lan", Key: testKey}); err != nil {
		t.Fatalf("SetPeer(%d-byte name) = %v, want accepted", len(fit), err)
	}
	tooLong := strings.Repeat("p", maxNameLen+1)
	err := r.SetPeer(Peer{Name: tooLong, ID: "id-long", Address: "long.lan", Key: testKey})
	if !errors.Is(err, ErrInvalidPeer) || !strings.Contains(err.Error(), "235") {
		t.Fatalf("SetPeer(%d-byte name) = %v, want ErrInvalidPeer stating limit 235", len(tooLong), err)
	}
	if got, err := r.ListPeers(); err != nil || len(got) != 1 || got[0].Name != fit {
		t.Fatalf("ListPeers() = %+v, %v; want only the 235-byte peer", got, err)
	}
}

func TestSetPeerQuotesADottedName(t *testing.T) {
	r := newRegistry(t)
	p := Peer{Name: "a.b", ID: "id-ab", Address: "ab.lan", Key: testKey}
	if err := r.SetPeer(p); err != nil {
		t.Fatalf("SetPeer(dotted name) = %v", err)
	}
	want := p
	want.Address = "ab.lan:17236"
	got, err := r.LookupPeer("a.b")
	if err != nil || got != want {
		t.Fatalf("LookupPeer(a.b) = %+v, %v; want %+v", got, err, want)
	}
	if raw := readFile(t, r); !strings.Contains(raw, `[peers."a.b"]`) {
		t.Errorf("SetPeer did not quote the dotted name as one key:\n%s", raw)
	}
}

func readFile(t *testing.T, r *Registry) string {
	t.Helper()
	data, err := os.ReadFile(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRemoveRemovesBothTables(t *testing.T) {
	r := newRegistry(t)
	content := `# hosts
[self]
id = "me"

# remove me too
[machines.rpi]
kind = "ssh"
target = "pi"

[peers.rpi]
id = "id-rpi"
address = "rpi.lan"
key = "` + testKey + `"

[peers.pi]
id = "id-pi"
address = "pi.lan"
key = "` + testKey + `"
`
	writeFile(t, r, content)
	if err := r.Remove("rpi"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.List(); err != nil || len(got) != 0 {
		t.Errorf("List() after rm = %+v, %v; want no machines", got, err)
	}
	got, err := r.ListPeers()
	if err != nil || len(got) != 1 || got[0].Name != "pi" {
		t.Errorf("ListPeers() after rm = %+v, %v; want only pi", got, err)
	}
	data := readFile(t, r)
	for _, lost := range []string{"[machines.rpi]", "[peers.rpi]", "id-rpi"} {
		if strings.Contains(data, lost) {
			t.Errorf("rm left %q in the file:\n%s", lost, data)
		}
	}
	for _, kept := range []string{"# hosts", "# remove me too", `[self]`, "[peers.pi]", "id-pi"} {
		if !strings.Contains(data, kept) {
			t.Errorf("rm lost %q:\n%s", kept, data)
		}
	}

	if err := r.Remove("pi"); err != nil {
		t.Fatalf("Remove(peer-only): %v", err)
	}
	if got, err := r.ListPeers(); err != nil || len(got) != 0 {
		t.Errorf("ListPeers() after removing the peer-only name = %+v, %v", got, err)
	}
	if err := r.Remove("rpi"); !errors.Is(err, ErrUnknownMachine) {
		t.Errorf("Remove(unknown) = %v, want ErrUnknownMachine", err)
	}
	if err := r.RemovePeer("pi"); !errors.Is(err, ErrUnknownPeer) {
		t.Errorf("RemovePeer(unknown) = %v, want ErrUnknownPeer", err)
	}
}

func TestUnknownPeerKeyIsIgnoredAndPreserved(t *testing.T) {
	r := newRegistry(t)
	original := `[peers.rpi]
id = "id-rpi"
address = "rpi.lan"
key = "` + testKey + `"
future = { nested = ["[peers.ghost]"] }

# not a peer
[other]
id = "not a peer"
`
	writeFile(t, r, original)
	if _, err := r.LookupPeer("rpi"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetPeer(Peer{Name: "nas", ID: "id-nas", Address: "nas.lan", Key: testKey}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, r); got != original+"\n[peers.nas]\nid = \"id-nas\"\naddress = \"nas.lan:17236\"\nkey = \""+testKey+"\"\n" {
		t.Errorf("SetPeer lost unknown content:\n%s", got)
	}
}

func TestPeerEditsKeepBOMCRLFCommentsAndLinks(t *testing.T) {
	noUmask(t)
	r := newRegistry(t)
	dir := filepath.Dir(filepath.Dir(r.Path))
	final := filepath.Join(dir, "dotfiles", "machines.toml")
	if err := os.MkdirAll(filepath.Dir(r.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(final, r.Path); err != nil {
		t.Fatal(err)
	}
	initial := "\ufeff# mine\r\n[peers.rpi]\r\nid = 'id-rpi'\r\naddress = 'rpi.lan'\r\nkey = '" + testKey + "'\r\n"
	if err := os.WriteFile(final, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := r.SetPeer(Peer{Name: "nas", ID: "id-nas", Address: "nas.lan", Key: testKey}); err != nil {
		t.Fatal(err)
	}
	want := initial + "\r\n[peers.nas]\r\nid = \"id-nas\"\r\naddress = \"nas.lan:17236\"\r\nkey = \"" + testKey + "\"\r\n"
	if got := readFile(t, r); got != want {
		t.Errorf("SetPeer file:\n%q\nwant:\n%q", got, want)
	}
	if target, err := os.Readlink(r.Path); err != nil || target != final {
		t.Errorf("machines.toml link = %q, %v; want %q", target, err, target)
	}
	wantMode(t, final, 0o600)
	if _, err := os.Stat(final + ".lock"); err != nil {
		t.Errorf("no lock beside the linked file: %v", err)
	}
	if _, err := os.Stat(r.Path + ".lock"); !os.IsNotExist(err) {
		t.Errorf("a lock beside the link: %v", err)
	}

	if err := r.RemovePeer("rpi"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, r); !strings.HasPrefix(got, "\ufeff# mine\r\n") || strings.Contains(got, "[peers.rpi]") {
		t.Errorf("RemovePeer lost the BOM/comment or left the table:\n%q", got)
	}
}
