package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// logBound is the most a Machine's log may take on disk.
const logBound = 1 << 20

// logRig runs a Relay whose transport is a shell script.
type logRig struct {
	relay     Relay
	st        *store.Store
	dir, base string
}

// newLogRig scripts what each connection to the outbox does. script sees the
// rig's directory as $dir, the state directory as $root and the number of this
// connection, from 1, as $n.
func newLogRig(t *testing.T, script string) *logRig {
	t.Helper()
	dir := t.TempDir()
	st := streamStore(t)
	rig := &logRig{st: st, dir: dir, base: filepath.Join(st.Root(), "relay", "rpi")}
	path := filepath.Join(dir, "fake-ssh.sh")
	body := fmt.Sprintf(`#!/bin/sh
[ "$2" = outbox ] || exit 0
dir='%s'
root='%s'
n=$(($(cat "$dir/tries" 2>/dev/null || echo 0)+1))
echo $n > "$dir/tries"
%s
`, dir, st.Root(), script)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	reg := &machine.Registry{
		Path:  filepath.Join(dir, "machines.toml"),
		Kinds: map[string]machine.Kind{"fake": func(string) []string { return []string{path} }},
	}
	if err := reg.Add("rpi", "fake", "rpi"); err != nil {
		t.Fatal(err)
	}
	rig.relay = Relay{Delivery: &deliver.Service{Store: st, Machines: reg}, Start: func(string) error { return nil }}
	if err := os.MkdirAll(filepath.Dir(rig.base), 0o700); err != nil {
		t.Fatal(err)
	}
	return rig
}

// run runs the Relay until it exits by itself.
func (rig *logRig) run(t *testing.T) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err := rig.relay.Run(ctx, "rpi")
	if ctx.Err() != nil {
		t.Fatalf("relay did not exit; log: %.2000s", rig.read(t))
	}
	return err
}

func (rig *logRig) read(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(rig.base + ".log")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

var timestamp = regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\dT[0-9:]{8}Z: `)

func TestRelayLogsAFailureOnceUntilItWorksAgain(t *testing.T) {
	rig := newLogRig(t, `case $n in
1|2) echo 'ssh: refused' >&2; exit 255 ;;
3) echo 'ssh: denied' >&2; exit 255 ;;
4) echo '{"offset":1,"caught_up":true}'; echo 'ssh: refused' >&2; exit 255 ;;
*) rm "$root/agents/manager.json"; echo '{"offset":2,"caught_up":true}' ;;
esac`)
	if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if err := rig.relay.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	if err := rig.run(t); err != nil {
		t.Fatal(err)
	}
	want := `ssh: refused
outbox connection: EOF
ssh: denied
outbox connection: EOF
working again; repeats left out: 1
ssh: refused
outbox connection: EOF
working again; repeats left out: 0
`
	if got := timestamp.ReplaceAllString(rig.read(t), ""); got != want {
		t.Errorf("log =\n%swant\n%s", got, want)
	}
}

func TestRelayDoesNotRepeatAnUndeliverableAsItAges(t *testing.T) {
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	to, err := addr.Parse("recado+upstream://" + host + "/ghost")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("worker"), to, envelope.KindMessage, "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	rig := newLogRig(t, `printf '{"offset":1,"envelope":%s}\n' "$(cat "$dir/envelope")"
echo '{"offset":1,"caught_up":true}'`)
	if err := os.WriteFile(filepath.Join(rig.dir, "envelope"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// Each connection is 30s after the one before, as the Relay sees it.
	start := time.Now()
	rig.relay.Now = func() time.Time {
		data, _ := os.ReadFile(filepath.Join(rig.dir, "tries"))
		n, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		return start.Add(time.Duration(n) * 30 * time.Second)
	}
	if err := rig.run(t); err != nil {
		t.Fatal(err)
	}
	log := rig.read(t)
	if strings.Count(log, "(age ") != 1 || !strings.Contains(log, "working again; repeats left out: 3\n") {
		t.Errorf("log = %q, want the failure once and 3 repeats left out", log)
	}
}

// oldLog is a log of at least size bytes, as an older recado left it.
func oldLog(size int) []byte {
	var b strings.Builder
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, "old line %08d\n", i)
	}
	return []byte(b.String())
}

// lastLine is the last line of an old log.
func lastLine(log []byte) string {
	lines := strings.Split(strings.TrimSuffix(string(log), "\n"), "\n")
	return lines[len(lines)-1] + "\n"
}

func (rig *logRig) checkLog(t *testing.T) string {
	t.Helper()
	info, err := os.Stat(rig.base + ".log")
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > logBound || info.Mode().Perm() != 0o600 {
		t.Errorf("log has %d bytes and mode %v, want at most %d and 0600", info.Size(), info.Mode().Perm(), logBound)
	}
	entries, err := filepath.Glob(filepath.Join(filepath.Dir(rig.base), "*log*"))
	if err != nil || len(entries) != 1 {
		t.Errorf("log files = %q, %v; want only rpi.log", entries, err)
	}
	return rig.read(t)
}

func TestRelayTrimsAnOversizedLogWhenItStarts(t *testing.T) {
	rig := newLogRig(t, `echo '{"offset":1,"caught_up":true}'`)
	old := oldLog(3 * logBound)
	if err := os.WriteFile(rig.base+".log", old, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := rig.run(t); err != nil {
		t.Fatal(err)
	}
	log := rig.checkLog(t)
	if !strings.HasPrefix(log, "old line ") || !strings.HasSuffix(log, lastLine(old)) {
		t.Errorf("log from %.40q does not keep the newest whole lines", log)
	}
}

func TestRelayKeepsItsLogWithinTheBoundAsItWrites(t *testing.T) {
	rig := newLogRig(t, `[ $n = 1 ] && { echo 'ssh: refused' >&2; exit 255; }
echo '{"offset":1,"caught_up":true}'`)
	old := oldLog(logBound - 40)
	if len(old) > logBound {
		t.Fatalf("old log has %d bytes, over the bound before the run", len(old))
	}
	if err := os.WriteFile(rig.base+".log", old, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rig.run(t); err != nil {
		t.Fatal(err)
	}
	log := rig.checkLog(t)
	for _, want := range []string{lastLine(old), "ssh: refused\n", "outbox connection: EOF\n", "working again"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lost %q", want)
		}
	}
}

func TestRelayShortensAHugeStderrAndKeepsItsReason(t *testing.T) {
	rig := newLogRig(t, `[ $n = 1 ] && { head -c 3000000 /dev/zero | tr '\0' x >&2; printf '\nssh: the reason\n' >&2; exit 255; }
echo '{"offset":1,"caught_up":true}'`)
	if err := rig.run(t); err != nil {
		t.Fatal(err)
	}
	if log := rig.checkLog(t); !strings.Contains(log, "ssh: the reason\n") {
		t.Errorf("log of %d bytes lost the reason", len(log))
	}
}

func TestRelayShortensAHugeErrorLine(t *testing.T) {
	rig := newLogRig(t, `echo '{"offset":1,"caught_up":true}'`)
	sender := strings.Repeat("!", 3*logBound)
	if err := os.WriteFile(rig.base+".senders", []byte(sender+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rig.run(t); err == nil {
		t.Fatal("relay accepted an invalid sender")
	}
	if log := rig.checkLog(t); !strings.Contains(log, `invalid sender "!!!`) || !strings.HasSuffix(log, "!!!\"\n") {
		t.Errorf("log of %d bytes = %.60q, want both ends of the error", len(log), log)
	}
}

func TestRelayDeliversWithALogItCannotWrite(t *testing.T) {
	rig := newLogRig(t, `[ $n = 1 ] && exit 255
echo '{"offset":1,"caught_up":true}'`)
	if err := os.Mkdir(rig.base+".log", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rig.run(t); err != nil {
		t.Fatal(err)
	}
}
