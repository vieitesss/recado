package harness

import "testing"

func TestSetLookup(t *testing.T) {
	echo := &Fake{Dir: t.TempDir()}
	set := Set{echo}
	if h, ok := set.Lookup("fake"); !ok || h != echo {
		t.Fatalf("Lookup(fake) = %v, %v", h, ok)
	}
	if _, ok := set.Lookup("pi"); ok {
		t.Error("Lookup(pi) found a harness that is not registered")
	}
}

func TestSingleSessionIsAPerHarnessCapability(t *testing.T) {
	for _, name := range []string{"claude", "pi"} {
		h, ok := Default().Lookup(name)
		if !ok {
			t.Fatalf("Default() has no %s harness", name)
		}
		single, ok := h.(SingleSession)
		if !ok || !single.SingleSession() {
			t.Errorf("%s does not report one session per process, so /clear leaves its old ids live", name)
		}
	}
	for _, name := range []string{"opencode", "agy"} {
		h, ok := Default().Lookup(name)
		if !ok {
			t.Fatalf("Default() has no %s harness", name)
		}
		if single, ok := h.(SingleSession); !ok || single.SingleSession() {
			t.Errorf("%s reports one session per process, though its server can host several conversations", name)
		}
	}
}

func ancestorChain(names ...string) map[int]process {
	table := make(map[int]process)
	for i, name := range names {
		pid := 400 - 100*i
		parent := 1
		if i+1 < len(names) {
			parent = 400 - 100*(i+1)
		}
		table[pid] = process{parent: parent, command: "/usr/local/bin/" + name}
	}
	return table
}
