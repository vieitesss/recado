package main

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/peer"
)

// checkBed is two Peers, alpha and beta. Alpha's command prefix for beta runs
// the built recado as beta; neither listens until a test says so.
type checkBed struct {
	t           *testing.T
	alpha, beta *listenerNode
	a           *app
}

func newCheckBed(t *testing.T) *checkBed {
	t.Helper()
	bin := builtRecado(t)
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", alpha.configDir)
	t.Setenv("RECADO_STATE_DIR", alpha.state)
	t.Setenv("RECADO_ADDR", "")
	a := newApp()
	a.Root, a.Machines = alpha.state, alpha.reg
	b := &checkBed{t: t, alpha: alpha, beta: beta, a: a}
	b.prefix(`shift; exec env HOME=` + shellQuote(filepath.Join(beta.dir, "home")) +
		` XDG_CONFIG_HOME=` + shellQuote(beta.configDir) +
		` RECADO_STATE_DIR=` + shellQuote(beta.state) +
		` ` + shellQuote(bin) + ` "$@"`)
	return b
}

// prefix makes script alpha's command prefix for beta; it gets the command as
// its arguments.
func (b *checkBed) prefix(script string) {
	b.t.Helper()
	b.alpha.reg.Kinds["fake"] = func(string) []string { return []string{"sh", "-c", script, "sh"} }
	if err := ensureMachine(b.alpha.reg, "beta", "fake", "beta-box"); err != nil {
		b.t.Fatal(err)
	}
}

// serve runs n's listener in this process.
func (b *checkBed) serve(n *listenerNode) {
	b.t.Helper()
	ln, err := net.Listen("tcp", n.listen)
	if err != nil {
		b.t.Fatal(err)
	}
	server := (&peer.Server{Machines: n.reg, Key: n.key}).HTTPServer()
	server.ErrorLog = log.New(io.Discard, "", 0)
	go func() { _ = server.ServeTLS(ln, "", "") }()
	b.t.Cleanup(func() { _ = server.Close() })
}

// mute accepts connections on n's address and never says anything.
func (b *checkBed) mute(n *listenerNode) {
	b.t.Helper()
	ln, err := net.Listen("tcp", n.listen)
	if err != nil {
		b.t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		var conns []net.Conn
		defer func() {
			for _, c := range conns {
				_ = c.Close()
			}
			close(done)
		}()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns = append(conns, c)
		}
	}()
	b.t.Cleanup(func() {
		_ = ln.Close()
		<-done
	})
}

func (b *checkBed) check(args ...string) (string, error) {
	b.t.Helper()
	out, _, err := execStreams(b.t, b.a, "", append([]string{"machine", "check"}, args...)...)
	return out, err
}

func portOf(t *testing.T, address string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func wantLines(t *testing.T, out string, want ...string) {
	t.Helper()
	got := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d:\n%s", len(got), len(want), out)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %q\nwant      %q", i+1, got[i], want[i])
		}
	}
}

// snapshot is every file under the nodes' directories, with its contents.
func snapshot(t *testing.T, nodes ...*listenerNode) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, n := range nodes {
		err := filepath.WalkDir(n.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				files[path] = "dir"
				return nil
			}
			data, err := os.ReadFile(path)
			files[path] = string(data)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func TestMachineCheckBothDirectionsWork(t *testing.T) {
	b := newCheckBed(t)
	b.serve(b.alpha)
	b.serve(b.beta)
	before := snapshot(t, b.alpha, b.beta)

	out, err := b.check("beta")
	if err != nil {
		t.Fatalf("check = %v:\n%s", err, out)
	}
	wantLines(t, out,
		"local -> beta ("+b.beta.listen+"): ok",
		"beta -> local ("+b.alpha.listen+"): ok",
	)
	assertUnchanged(t, before, snapshot(t, b.alpha, b.beta))
}

func assertUnchanged(t *testing.T, before, after map[string]string) {
	t.Helper()
	for path, data := range after {
		if old, ok := before[path]; !ok {
			t.Errorf("check created %s", path)
		} else if old != data {
			t.Errorf("check changed %s", path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			t.Errorf("check removed %s", path)
		}
	}
}

func TestMachineCheckRefusedSaysWhatStartsTheListener(t *testing.T) {
	b := newCheckBed(t)
	before := snapshot(t, b.alpha, b.beta)

	out, err := b.check("beta")
	if exitCode(err) != 1 {
		t.Fatalf("check = %v, want exit 1:\n%s", err, out)
	}
	wantLines(t, out,
		"local -> beta ("+b.beta.listen+"): connection refused",
		"  nothing listens on TCP port "+portOf(t, b.beta.listen)+" on beta; start an agent session there, as recado listens only while one is live",
		"beta -> local ("+b.alpha.listen+"): connection refused",
		"  nothing listens on TCP port "+portOf(t, b.alpha.listen)+" on this machine; start an agent session here, as recado listens only while one is live",
	)
	assertUnchanged(t, before, snapshot(t, b.alpha, b.beta))
}

func TestMachineCheckGivesUpOnASideThatAcceptsAndSaysNothing(t *testing.T) {
	b := newCheckBed(t)
	b.mute(b.alpha)
	b.mute(b.beta)
	before := snapshot(t, b.alpha, b.beta)

	start := time.Now()
	out, err := b.check("beta")
	// Five seconds for each direction.
	if elapsed := time.Since(start); elapsed < 9*time.Second || elapsed > 20*time.Second {
		t.Errorf("check took %s, want about 10s", elapsed)
	}
	if exitCode(err) != 1 {
		t.Fatalf("check = %v, want exit 1:\n%s", err, out)
	}
	wantLines(t, out,
		"local -> beta ("+b.beta.listen+"): no answer in time",
		"  something drops the connection: allow incoming TCP port "+portOf(t, b.beta.listen)+" on beta, in its firewall and in Tailscale's access rules",
		"beta -> local ("+b.alpha.listen+"): no answer in time",
		"  something drops the connection: allow incoming TCP port "+portOf(t, b.alpha.listen)+" on this machine, in its firewall and in Tailscale's access rules",
	)
	assertUnchanged(t, before, snapshot(t, b.alpha, b.beta))
}

const pairAgainBeta = "  pair again: run recado machine add beta fake beta-box in a terminal"

func TestMachineCheckKeyThatIsNotThePinnedOne(t *testing.T) {
	b := newCheckBed(t)
	b.serve(b.alpha)
	// beta answers with a key other than the one alpha pinned.
	other := newListenerNode(t, "other", "other1111", b.beta.listen)
	b.serve(&listenerNode{listen: b.beta.listen, reg: b.beta.reg, key: other.key})

	out, err := b.check("beta")
	if exitCode(err) != 1 {
		t.Fatalf("check = %v, want exit 1:\n%s", err, out)
	}
	wantLines(t, out,
		"local -> beta ("+b.beta.listen+"): key rejected or not the pinned one",
		pairAgainBeta,
		"beta -> local ("+b.alpha.listen+"): ok",
	)
}

func TestMachineCheckKeyRejectedByTheOtherSide(t *testing.T) {
	b := newCheckBed(t)
	b.serve(b.alpha)
	b.serve(b.beta)
	// beta pinned alpha under a key that is not alpha's.
	other := newListenerNode(t, "other", "other1111", b.alpha.listen)
	b.beta.pin(&listenerNode{name: "alpha", id: b.alpha.id, listen: b.alpha.listen, key: other.key})

	out, err := b.check("beta")
	if exitCode(err) != 1 {
		t.Fatalf("check = %v, want exit 1:\n%s", err, out)
	}
	// alpha's listener is fine; it is beta that expects another key there.
	wantLines(t, out,
		"local -> beta ("+b.beta.listen+"): key rejected or not the pinned one",
		pairAgainBeta,
		"beta -> local ("+b.alpha.listen+"): key rejected or not the pinned one",
		pairAgainBeta,
	)
}

func TestMachineCheckOtherSideHasNotPairedThisMachine(t *testing.T) {
	b := newCheckBed(t)
	b.serve(b.beta)
	if err := b.beta.reg.RemovePeer("alpha"); err != nil {
		t.Fatal(err)
	}

	out, err := b.check("beta")
	if exitCode(err) != 1 {
		t.Fatalf("check = %v, want exit 1:\n%s", err, out)
	}
	wantLines(t, out,
		"local -> beta ("+b.beta.listen+"): key rejected or not the pinned one",
		pairAgainBeta,
		"beta -> local ("+b.alpha.listen+"): beta has not paired this machine",
		pairAgainBeta,
	)
}

func TestMachineCheckNameThatIsNotPaired(t *testing.T) {
	b := newCheckBed(t)
	if err := b.alpha.reg.RemovePeer("beta"); err != nil {
		t.Fatal(err)
	}
	for name, advice := range map[string]string{
		"beta":  "  pair it: run recado machine add beta fake beta-box in a terminal",
		"gamma": "  pair it: run recado machine add gamma KIND TARGET in a terminal",
	} {
		out, err := b.check(name)
		if exitCode(err) != 1 {
			t.Fatalf("check %s = %v, want exit 1:\n%s", name, err, out)
		}
		wantLines(t, out, "local -> "+name+": "+name+" is not paired", advice)
	}
}

func TestMachineCheckWithoutAListenAddressHere(t *testing.T) {
	b := newCheckBed(t)
	b.serve(b.beta)
	writeMachinesFile(t, b.alpha.machinesPath, strings.Replace(
		readFile(t, b.alpha.machinesPath), "listen = ", "# listen = ", 1))

	out, err := b.check("beta")
	if exitCode(err) != 1 {
		t.Fatalf("check = %v, want exit 1:\n%s", err, out)
	}
	wantLines(t, out,
		"local -> beta ("+b.beta.listen+"): ok",
		"beta -> local: this machine has no listen address",
		"  set listen under [self] in "+b.alpha.machinesPath+" to this machine's IP address on the network the two machines share",
	)
}

func TestMachineCheckLeavesADirectionUntested(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*checkBed)
		why   string
	}{
		{"no command route", func(b *checkBed) {
			if err := b.alpha.reg.Remove("beta"); err != nil {
				b.t.Fatal(err)
			}
			b.alpha.pin(b.beta)
		}, "no command route to beta"},
		{"recado there is too old", func(b *checkBed) {
			b.prefix(`echo 'Error: unknown flag: --asked' >&2; exit 2`)
		}, "the recado on beta is too old; update it there"},
		{"command route is down", func(b *checkBed) {
			b.prefix(`echo 'ssh: connect to host beta port 22: Connection refused' >&2; exit 255`)
		}, `machine "beta" transport failed: exit status 255: ssh: connect to host beta port 22: Connection refused`},
		{"command reaches another machine", func(b *checkBed) {
			b.prefix(`echo '{"name":"alpha1111","id":"gamma1111","directions":[{"result":"ok"}]}'`)
		}, "the command for beta reaches a different machine"},
		{"command hangs", func(b *checkBed) {
			b.a.checkTimeout = time.Second
			b.prefix(`exec sleep 120`)
		}, "no answer over the command route within 1s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newCheckBed(t)
			b.serve(b.beta)
			tc.setup(b)
			before := snapshot(t, b.alpha, b.beta)

			start := time.Now()
			out, err := b.check("beta")
			// Far above what a busy machine takes, and below the hung
			// command's sleep, so it isn't waited out.
			if elapsed := time.Since(start); elapsed > time.Minute {
				t.Errorf("check took %s, want the wait bounded", elapsed)
			}
			if err != nil {
				t.Fatalf("check = %v, want exit 0:\n%s", err, out)
			}
			wantLines(t, out,
				"local -> beta ("+b.beta.listen+"): ok",
				"beta -> local ("+b.alpha.listen+"): not tested: "+tc.why,
				"  to test it, run on beta: recado machine check alpha1111",
			)
			assertUnchanged(t, before, snapshot(t, b.alpha, b.beta))
		})
	}
}

func TestMachineCheckWithoutASelfIDHereStoresNone(t *testing.T) {
	b := newCheckBed(t)
	b.serve(b.beta)
	writeMachinesFile(t, b.alpha.machinesPath, strings.Replace(
		readFile(t, b.alpha.machinesPath), "id = \""+b.alpha.id+"\"", "", 1))
	// beta can't have paired a machine that has no id, so it isn't asked.
	asked := filepath.Join(t.TempDir(), "asked")
	b.prefix(`touch ` + shellQuote(asked) + `; exit 1`)
	before := snapshot(t, b.alpha, b.beta)

	out, err := b.check("beta")
	if exitCode(err) != 1 {
		t.Fatalf("check = %v, want exit 1:\n%s", err, out)
	}
	wantLines(t, out,
		"local -> beta ("+b.beta.listen+"): ok",
		"beta -> local ("+b.alpha.listen+"): beta has not paired this machine",
		pairAgainBeta,
	)
	assertUnchanged(t, before, snapshot(t, b.alpha, b.beta))
	if _, err := os.Stat(asked); err == nil {
		t.Error("check asked the other side")
	}
}

func TestMachineCheckCreatesNoKey(t *testing.T) {
	b := newCheckBed(t)
	b.serve(b.beta)
	if err := os.Remove(peer.KeyPath(b.alpha.machinesPath)); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, b.alpha, b.beta)

	out, err := b.check("beta")
	if exitCode(err) != 1 {
		t.Fatalf("check = %v, want exit 1:\n%s", err, out)
	}
	assertUnchanged(t, before, snapshot(t, b.alpha, b.beta))
}

func TestMachineCheckJSON(t *testing.T) {
	b := newCheckBed(t)
	b.serve(b.beta)

	out, err := b.check("beta", "--json")
	if exitCode(err) != 1 {
		t.Fatalf("check = %v, want exit 1:\n%s", err, out)
	}
	want := `{"name":"beta","directions":[` +
		`{"from":"local","to":"beta","address":"` + b.beta.listen + `","result":"ok"},` +
		`{"from":"beta","to":"local","address":"` + b.alpha.listen + `","result":"refused",` +
		`"error":"peer unreachable: dial tcp ` + b.alpha.listen + `: connect: connection refused",` +
		`"advice":"nothing listens on TCP port ` + portOf(t, b.alpha.listen) + ` on this machine; start an agent session here, as recado listens only while one is live"}]}`
	if got := compactJSON(t, out); got != want {
		t.Errorf("json =\n%s\nwant\n%s", got, want)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func compactJSON(t *testing.T, s string) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, []byte(s)); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	return out.String()
}
