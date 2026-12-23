package machine

import (
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
)

func TestSelfIDIsGeneratedOnceAndKept(t *testing.T) {
	r := newRegistry(t)
	writeFile(t, r, "# hosts\n[machines.rpi]\nkind = 'ssh'\ntarget = 'pi'\n")
	id, err := r.SelfID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := addr.Parse("recado+upstream://" + id + "/agent"); err != nil {
		t.Fatalf("id %q is not usable in an upstream address: %v", id, err)
	}
	again, err := (&Registry{Path: r.Path, Kinds: DefaultKinds()}).SelfID()
	if err != nil || again != id {
		t.Fatalf("second SelfID = %q, %v; want %q", again, err, id)
	}
	data, err := os.ReadFile(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# hosts", "kind = 'ssh'", "[self]\nid = \"" + id + "\"\n"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("machines.toml lacks %q: %s", want, data)
		}
	}
	if m, err := r.Lookup("rpi"); err != nil || m.Target != "pi" {
		t.Fatalf("Lookup after SelfID = %+v, %v", m, err)
	}
}

func TestSelfIDCreatesTheFile(t *testing.T) {
	r := newRegistry(t)
	id, err := r.SelfID()
	if err != nil || id == "" {
		t.Fatalf("SelfID = %q, %v", id, err)
	}
	list, err := r.List()
	if err != nil || len(list) != 0 {
		t.Fatalf("List = %+v, %v", list, err)
	}
}

func TestSelfIDReadsAHandEditedTable(t *testing.T) {
	r := newRegistry(t)
	writeFile(t, r, "[self] # this installation\nid = 'studio-1' # never change\n\n[machines.rpi]\nkind = 'ssh'\ntarget = 'pi'\n")
	if id, err := r.SelfID(); err != nil || id != "studio-1" {
		t.Fatalf("SelfID = %q, %v", id, err)
	}
	if list, err := r.List(); err != nil || len(list) != 1 || list[0].Name != "rpi" {
		t.Fatalf("List = %+v, %v", list, err)
	}
}

func TestSelfIDRejectsBrokenTables(t *testing.T) {
	for name, content := range map[string]string{
		"bad id":        "[self]\nid = 'no/slash'\n",
		"not a string":  "[self]\nid = 5\n",
		"empty id":      "[self]\nid = ''\n",
		"array table":   "[[self]]\nid = 'a'\n",
		"duplicate key": "[self]\nid = 'a'\nid = 'b'\n",
		"duplicate":     "[self]\nid = 'a'\n[self]\nid = 'a'\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, content)
			if id, err := r.SelfID(); err == nil {
				t.Fatalf("SelfID = %q, want an error", id)
			}
			if _, err := r.List(); err == nil {
				t.Fatal("List accepted a broken [self] table")
			}
		})
	}
}

// A newer recado may add keys to self, so they stop nothing but the generation
// of an id, which would have to define [self] a second time.
func TestSelfWithoutAnIDIsLeftAlone(t *testing.T) {
	for name, content := range map[string]string{
		"empty table":  "[self]\n",
		"unknown key":  "[self]\nname = 'x'\n",
		"dotted key":   "self.name = 'x'\n",
		"inline table": "self = { name = 'x' }\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, content)
			assertList(t, r, []Machine{})
			if id, err := r.SelfID(); err == nil {
				t.Fatalf("SelfID = %q, want an error", id)
			}
			assertFile(t, r, content)
		})
	}
}

func TestSelfIDAmongUnknownContent(t *testing.T) {
	r := newRegistry(t)
	writeFile(t, r, newer)
	if id, err := r.SelfID(); err != nil || id != "01ABC" {
		t.Fatalf("SelfID = %q, %v", id, err)
	}
	assertFile(t, r, newer)
}

func TestAddAndRemoveKeepSelf(t *testing.T) {
	r := newRegistry(t)
	if err := r.Add("rpi", "ssh", "pi"); err != nil {
		t.Fatal(err)
	}
	id, err := r.SelfID()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Add("web", "docker", "web"); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove("rpi"); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove("web"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.SelfID(); err != nil || got != id {
		t.Fatalf("SelfID after changes = %q, %v; want %q", got, err, id)
	}
}

func TestConcurrentSelfIDAgree(t *testing.T) {
	r := newRegistry(t)
	ids := make([]string, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id, err := (&Registry{Path: r.Path, Kinds: DefaultKinds()}).SelfID()
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		}(i)
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] || id == "" {
			t.Fatalf("ids = %v", ids)
		}
	}
}
