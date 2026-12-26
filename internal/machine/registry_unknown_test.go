package machine

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

// newer is content a later recado might write, around two machines, with each
// kind of TOML value.
const (
	newerHead = `# written by a newer recado
version = 2
beta = true
ratio = -1.5e3
since = 1979-05-27 07:32:00Z
names = ["a", "b # not a comment", ']']
"odd = key" = 'x'
owner.name = "me"
kind = "top level, not a machine's"
matrix = [
  [1, 2], # ] a bracket in a comment
  ["[machines.ghost]"],
]
banner = """
[machines.ghost]
kind = "ssh"
quote \""" still inside
ends with a quote""""
raw = '''
[machines.ghost]
target = 'x\'''

[self] # before the machines
id = "01ABC"
opts = { a = 1, b = ["}", '{'], c = { d = "]" } }

`
	newerPi = `[machines.pi]
kind = "ssh"
port = 22
tags = [
  "[machines.ghost]",
  "kind = 'docker'",
]
note = """
kind = "podman"
[machines.ghost]
"""
target = "pi@rpi.lan"

`
	newerPiNested = `[machines.pi.extra]
kind = "nested, not the machine's"
target = 7

[[machines.pi.jumps]]
target = "a"

[[machines.pi.jumps]]
target = "b"

`
	newerMiddle = `# between the machines
[[pins]]
target = "one"

[[pins]]
target = "two"

[ 'quoted ] table' . "[machines.ghost]" ]
kind = 1

[machines] # settings, not machines
default = "pi"
retry.count = 3
kind = "not dotted, so not a machine's"
order = [{ kind = "ssh" }]

`
	newerWeb = `[ machines . web ] # spaced header
kind = 'docker'
"target" = 'web'
extra.nested = { kind = 1 }

`
	newerTail = `[listen]
addrs = [
  "[::]:1",
]
`
	newer = newerHead + newerPi + newerPiNested + newerMiddle + newerWeb + newerTail
)

var newerMachines = []Machine{{"pi", "ssh", "pi@rpi.lan"}, {"web", "docker", "web"}}

func assertList(t *testing.T, r *Registry, want []Machine) {
	t.Helper()
	got, err := r.List()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("List() = %+v, want %+v", got, want)
	}
}

func assertFile(t *testing.T, r *Registry, want string) {
	t.Helper()
	got, err := os.ReadFile(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("registry file:\n%s\nwant:\n%s", got, want)
	}
}

func TestListIgnoresUnknownTablesAndKeys(t *testing.T) {
	r := newRegistry(t)
	writeFile(t, r, newer)
	assertList(t, r, newerMachines)
}

func TestAddPreservesUnknownContent(t *testing.T) {
	r := newRegistry(t)
	writeFile(t, r, newer)
	if err := r.Add("db", "podman", "db"); err != nil {
		t.Fatal(err)
	}
	assertFile(t, r, newer+"\n[machines.db]\nkind = \"podman\"\ntarget = \"db\"\n")
	assertList(t, r, append([]Machine{{"db", "podman", "db"}}, newerMachines...))
}

func TestRemovePreservesUnknownContent(t *testing.T) {
	cases := map[string]string{
		// The blank line and the comment that trail a removed table stay.
		"pi":  newerHead + "\n\n\n\n" + newerMiddle + newerWeb + newerTail,
		"web": newerHead + newerPi + newerPiNested + newerMiddle + "\n" + newerTail,
	}
	for name, want := range cases {
		r := newRegistry(t)
		writeFile(t, r, newer)
		if err := r.Remove(name); err != nil {
			t.Fatalf("Remove(%s): %v", name, err)
		}
		assertFile(t, r, want)
	}
}

func TestSelfTableAnywhereAmongMachines(t *testing.T) {
	const (
		self = "[self]\nid = \"01ABC\" # me\n"
		pi   = "[machines.pi]\nkind = \"ssh\"\ntarget = \"pi\"\n"
		web  = "[machines.web]\nkind = \"docker\"\ntarget = \"web\"\n"
		db   = "\n[machines.db]\nkind = \"podman\"\ntarget = \"db\"\n"
	)
	cases := map[string]struct{ file, withoutPi, withoutWeb string }{
		"before":  {self + pi + web, self + web, self + pi},
		"between": {pi + self + web, self + web, pi + self},
		"after":   {pi + web + self, web + self, pi + self},
	}
	for position, c := range cases {
		t.Run(position, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, c.file)
			assertList(t, r, []Machine{{"pi", "ssh", "pi"}, {"web", "docker", "web"}})
			if err := r.Add("db", "podman", "db"); err != nil {
				t.Fatal(err)
			}
			assertFile(t, r, c.file+db)
			for name, want := range map[string]string{"pi": c.withoutPi, "web": c.withoutWeb} {
				writeFile(t, r, c.file)
				if err := r.Remove(name); err != nil {
					t.Fatal(err)
				}
				assertFile(t, r, want)
			}
		})
	}
}

func TestBOMAtStartIsAcceptedAndKept(t *testing.T) {
	const bom = "\ufeff"
	const pi = "[machines.pi]\nkind = \"ssh\"\ntarget = \"pi\"\n"
	r := newRegistry(t)
	writeFile(t, r, bom+pi)
	assertList(t, r, []Machine{{"pi", "ssh", "pi"}})
	if err := r.Add("web", "docker", "web"); err != nil {
		t.Fatal(err)
	}
	assertFile(t, r, bom+pi+"\n[machines.web]\nkind = \"docker\"\ntarget = \"web\"\n")
	if err := r.Remove("pi"); err != nil {
		t.Fatal(err)
	}
	assertFile(t, r, bom+"\n[machines.web]\nkind = \"docker\"\ntarget = \"web\"\n")

	self := newRegistry(t)
	writeFile(t, self, bom+"# mine\n")
	id, err := self.SelfID()
	if err != nil {
		t.Fatal(err)
	}
	assertFile(t, self, bom+"# mine\n\n[self]\nid = \""+id+"\"\n")
}

func TestAddingKeepsCRLFLineEndings(t *testing.T) {
	const file = "# mine\r\n[machines.pi]\r\nkind = \"ssh\"\r\ntarget = \"pi\"\r\n"
	r := newRegistry(t)
	writeFile(t, r, file)
	assertList(t, r, []Machine{{"pi", "ssh", "pi"}})
	if err := r.Add("web", "docker", "web"); err != nil {
		t.Fatal(err)
	}
	assertFile(t, r, file+"\r\n[machines.web]\r\nkind = \"docker\"\r\ntarget = \"web\"\r\n")

	self := newRegistry(t)
	writeFile(t, self, "# mine\r\n")
	id, err := self.SelfID()
	if err != nil {
		t.Fatal(err)
	}
	assertFile(t, self, "# mine\r\n\r\n[self]\r\nid = \""+id+"\"\r\n")
}

func TestMachinesDefinedUnderTheMachinesTableAreRefused(t *testing.T) {
	cases := map[string]struct {
		file string
		line int
	}{
		"inline table":  {"[machines]\npi = { kind = \"ssh\", target = \"h\" }\n", 2},
		"dotted kind":   {"[machines]\npi.kind = \"ssh\"\n", 2},
		"dotted target": {"[machines] # mine\n\n\"pi\" . \"target\" = \"h\"\n", 3},
		"array table":   {"[[machines]]\n", 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, c.file)
			want := fmt.Sprintf("%s:%d: ", r.Path, c.line)
			if got, err := r.List(); err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("List() = %+v, %v; want error prefix %q", got, err, want)
			}
			if err := r.Add("pi", "ssh", "h2"); err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("Add() error = %v, want prefix %q", err, want)
			}
			assertFile(t, r, c.file)
		})
	}
}

func TestInlineMachineKeyEndsAtLineBreak(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		line int
	}{
		"kind":   {"[machines]\nbox = {\nkind\n= \"ssh\"\n}\n", 2},
		"target": {"[machines]\nbox = {\ntarget\n= \"h\"\n}\n", 2},
		"CRLF":   {"[machines]\r\nbox = {\r\nkind\r\n= \"ssh\"\r\n}\r\n", 2},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRegistry(t)
			writeFile(t, r, tc.file)
			want := fmt.Sprintf("%s:%d: ", r.Path, tc.line)
			if got, err := r.List(); err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("List() = %+v, %v; want error prefix %q", got, err, want)
			}
			assertFile(t, r, tc.file)
		})
	}
}

func TestInlineSettingsUnderMachinesAreUnknown(t *testing.T) {
	const file = "[machines]\nlimits = { retry = 3, nested = { kind = \"ssh\" } }\nother = {\nretry\n= 3\n}\n"
	r := newRegistry(t)
	writeFile(t, r, file)
	assertList(t, r, []Machine{})
	if err := r.Add("pi", "ssh", "pi"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	assertFile(t, r, file+"\n[machines.pi]\nkind = \"ssh\"\ntarget = \"pi\"\n")
}

func TestAddRefusesAKeyUnderTheMachinesTable(t *testing.T) {
	const file = "[machines]\ndefault = \"pi\"\nretry.count = 3\n\"old.lan\" = 1\n"
	r := newRegistry(t)
	writeFile(t, r, file)
	for _, name := range []string{"default", "retry", "old.lan"} {
		if err := r.Add(name, "ssh", "x"); !errors.Is(err, ErrInvalidMachine) {
			t.Errorf("Add(%q) error = %v, want ErrInvalidMachine", name, err)
		}
	}
	assertFile(t, r, file)
}

func TestListStaysStrictAfterUnknownContent(t *testing.T) {
	// Seven lines of unknown content, so each broken part starts on line 8.
	const unknown = "[self]\nx = [\n  1,\n]\ny = \"\"\"\n[machines.pi]\n\"\"\"\n"
	const pi = "[machines.pi]\nkind = \"ssh\"\ntarget = \"a\"\n"
	cases := map[string]struct {
		broken string
		line   int
	}{
		"duplicate kind":      {"[machines.pi]\nkind = \"ssh\"\nkind = \"ssh\"\ntarget = \"a\"\n", 10},
		"duplicate target":    {"[machines.pi]\ntarget = \"a\"\n\"target\" = \"a\"\nkind = \"ssh\"\n", 10},
		"dotted kind":         {"[machines.pi]\nkind.x = \"ssh\"\ntarget = \"a\"\n", 9},
		"bad kind":            {"[machines.pi]\nkind = \"telnet\"\ntarget = \"a\"\n", 10},
		"bad target":          {"[machines.pi]\nkind = \"ssh\"\ntarget = [\n  \"a\",\n]\n", 10},
		"duplicate machine":   {pi + "[self.x]\n[machines.\"pi\"]\n", 12},
		"invalid name":        {"[machines.a/b]\nkind = \"ssh\"\ntarget = \"a\"\n[self.x]\n", 11},
		"machine as array":    {"[[machines.pi]]\nkind = \"ssh\"\ntarget = \"a\"\n", 8},
		"text after a header": {"[machines.pi] junk\nkind = \"ssh\"\ntarget = \"a\"\n", 8},
		"unterminated array":  {"z = [\n" + pi, 8},
		"unterminated string": {"z = \"\"\"\n" + pi, 8},
		"unterminated quote":  {"z = \"abc\n\"\n" + pi, 8},
		"stray bracket":       {"z = ]\n" + pi, 8},
		"unterminated table":  {"[pins\n" + pi, 8},
	}
	for name, c := range cases {
		r := newRegistry(t)
		writeFile(t, r, unknown+c.broken)
		_, err := r.List()
		if want := fmt.Sprintf("%s:%d: ", r.Path, c.line); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: List() error = %v, want prefix %q", name, err, want)
		}
	}
}
