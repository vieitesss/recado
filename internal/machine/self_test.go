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

func TestSelfIDIfSetNeverCreatesTheID(t *testing.T) {
	r := newRegistry(t)
	if id, err := r.SelfIDIfSet(); err != nil || id != "" {
		t.Fatalf("SelfIDIfSet on a missing file = %q, %v; want empty, nil", id, err)
	}
	if _, err := os.Stat(r.Path); !os.IsNotExist(err) {
		t.Fatalf("SelfIDIfSet created %s: %v", r.Path, err)
	}
	writeFile(t, r, "# hosts\n[machines.rpi]\nkind = 'ssh'\ntarget = 'pi'\n")
	before, err := os.ReadFile(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := r.SelfIDIfSet(); err != nil || id != "" {
		t.Fatalf("SelfIDIfSet without [self] = %q, %v; want empty, nil", id, err)
	}
	after, err := os.ReadFile(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("SelfIDIfSet changed the file:\nbefore=%q\nafter=%q", before, after)
	}
	writeFile(t, r, "[self]\nid = 'studio-1'\n")
	if id, err := r.SelfIDIfSet(); err != nil || id != "studio-1" {
		t.Errorf("SelfIDIfSet with id = %q, %v; want studio-1, nil", id, err)
	}
	writeFile(t, r, "[self]\nid = 'no/slash'\n")
	if id, err := r.SelfIDIfSet(); err == nil || id != "" {
		t.Errorf("SelfIDIfSet on a broken file = %q, %v; want an error", id, err)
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

// The id goes into the table the owner already wrote, as its first line, and
// every other byte stays.
func TestSelfIDIsWrittenIntoATableWithoutOne(t *testing.T) {
	for name, tc := range map[string]struct{ before, head, tail string }{
		"empty table":        {"[self]\n", "[self]\n", ""},
		"listen":             {"# mine\n\n[self]\nlisten = '192.0.2.10' # tailnet\n\n[machines.rpi]\nkind = 'ssh'\ntarget = 'pi'\n", "# mine\n\n[self]\n", "listen = '192.0.2.10' # tailnet\n\n[machines.rpi]\nkind = 'ssh'\ntarget = 'pi'\n"},
		"unknown key":        {"[self]\nname = 'x'\n", "[self]\n", "name = 'x'\n"},
		"CRLF":               {"# a\r\n[self]\r\nlisten = '192.0.2.10'\r\n", "# a\r\n[self]\r\n", "listen = '192.0.2.10'\r\n"},
		"no final newline":   {"[self]\nlisten = '192.0.2.10'", "[self]\n", "listen = '192.0.2.10'"},
		"last line":          {"a = 1\n[self]", "a = 1\n[self]", ""},
		"last line, CRLF":    {"a = 1\r\n[self]", "a = 1\r\n[self]", ""},
		"comment":            {"[self] # this installation\nlisten = '192.0.2.10'\n", "[self] # this installation\n", "listen = '192.0.2.10'\n"},
		"spaced header":      {"  [ self ]  \n", "  [ self ]  \n", ""},
		"quoted header":      {"[\"self\"]\n", "[\"self\"]\n", ""},
		"literal header":     {"['self']\n", "['self']\n", ""},
		"byte order mark":    {"\ufeff[self]\n", "\ufeff[self]\n", ""},
		"header in a string": {"a = \"\"\"\n[self]\n\"\"\"\n[self]\n", "a = \"\"\"\n[self]\n\"\"\"\n[self]\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, tc.before)
			id, err := r.SelfID()
			if err != nil || id == "" {
				t.Fatalf("SelfID = %q, %v", id, err)
			}
			nl := "\n"
			if strings.Contains(tc.before, "\r\n") {
				nl = "\r\n"
			}
			line := `id = "` + id + `"`
			// A header without a line end gets one before the id, and the file
			// still ends without one.
			if strings.HasSuffix(tc.head, "\n") {
				line += nl
			} else {
				line = nl + line
			}
			assertFile(t, r, tc.head+line+tc.tail)
			if again, err := r.SelfID(); err != nil || again != id {
				t.Fatalf("second SelfID = %q, %v; want %q", again, err, id)
			}
			assertFile(t, r, tc.head+line+tc.tail)
		})
	}
}

// Without a [self] table there is nowhere to write the id, and adding the table
// would define self a second time.
func TestSelfWrittenAsAKeyIsLeftAlone(t *testing.T) {
	for name, content := range map[string]string{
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
	for name, content := range map[string]string{"no file": "", "table without an id": "[self]\n"} {
		t.Run(name, func(t *testing.T) {
			r := newRegistry(t)
			if content != "" {
				writeFile(t, r, content)
			}
			assertConcurrentSelfID(t, r)
		})
	}
}

func assertConcurrentSelfID(t *testing.T, r *Registry) {
	t.Helper()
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
	data, err := os.ReadFile(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "id = "); n != 1 {
		t.Fatalf("id written %d times: %s", n, data)
	}
}
