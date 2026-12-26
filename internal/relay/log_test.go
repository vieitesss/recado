package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/atomicfile"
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

// envelopeFor writes to $dir/envelope what an Agent over there sends to the
// Agent id here.
func (rig *logRig) envelopeFor(t *testing.T, id string) {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	to, err := addr.Parse("recado+upstream://" + host + "/" + id)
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
	if err := os.WriteFile(filepath.Join(rig.dir, "envelope"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRelayDoesNotRepeatAnUndeliverableAsItAges(t *testing.T) {
	rig := newLogRig(t, `printf '{"offset":1,"envelope":%s}\n' "$(cat "$dir/envelope")"
echo '{"offset":1,"caught_up":true}'`)
	rig.envelopeFor(t, "ghost")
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
	if err := rig.run(t); err != nil {
		t.Fatalf("relay stopped for an invalid sender: %v", err)
	}
	if log := rig.checkLog(t); !strings.Contains(log, `skipping invalid sender "!!!`) || !strings.HasSuffix(log, "!!!\"\n") {
		t.Errorf("log of %d bytes = %.60q, want both ends of the note", len(log), log)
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

// start runs the Relay in the background until stop, or the end of the test.
func (rig *logRig) start(t *testing.T) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- rig.relay.Run(ctx, "rpi") }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	return stop
}

// eventually waits for what the transport or the Relay is about to do.
func eventually(t *testing.T, within time.Duration, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(within); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s after %v", what, within)
		}
	}
}

// printed waits for the script to create the file name in its directory.
func (rig *logRig) printed(t *testing.T, name string) {
	t.Helper()
	eventually(t, 30*time.Second, name+" from the transport", func() bool {
		_, err := os.Stat(filepath.Join(rig.dir, name))
		return err == nil
	})
}

// logs waits for the log to hold want.
func (rig *logRig) logs(t *testing.T, want string) {
	t.Helper()
	// The promise is about 2s; the rest is for a loaded machine.
	eventually(t, 30*time.Second, fmt.Sprintf("%.60q in the log", want), func() bool {
		data, _ := os.ReadFile(rig.base + ".log")
		return strings.Contains(string(data), want)
	})
}

func TestRelayLogsWhatAStuckConnectionPrinted(t *testing.T) {
	rig := newLogRig(t, `echo 'visit: https://login.example.test/a' >&2
: > "$dir/first"
sleep 1.8
echo 'touch your security key' >&2
: > "$dir/second"
exec sleep 30`)
	stop := rig.start(t)
	rig.printed(t, "first")
	rig.logs(t, "visit: https://login.example.test/a\n")
	rig.printed(t, "second")
	rig.logs(t, "touch your security key\n")
	stop()
	want := "visit: https://login.example.test/a\ntouch your security key\n"
	if got := rig.read(t); got != want {
		t.Errorf("log =\n%swant\n%s", got, want)
	}
}

func TestRelayLogRemembersOnlyWhatItWrote(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rpi.log")
	log := openRelayLog(path, time.Now)
	other, err := store.LockFile(path, os.O_RDWR, syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	say := func() {
		log.failed("", errors.New("refused"))
		log.noted("a note\n")
	}
	say()
	store.Unlock(other)
	say()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := timestamp.ReplaceAllString(string(data), ""), "refused\na note\n"; got != want {
		t.Errorf("log = %q, want %q", got, want)
	}
}

// enrollManager makes the live Agent "manager" a Sender: the Relay goes on until
// a script removes $root/agents/manager.json.
func (rig *logRig) enrollManager(t *testing.T) {
	t.Helper()
	if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if err := rig.relay.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
}

// holdLog locks the log, as another process would, until release or the end of
// the test.
func (rig *logRig) holdLog(t *testing.T) (release func()) {
	t.Helper()
	held, err := store.LockFile(rig.base+".log", os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { store.Unlock(held) })
	t.Cleanup(release)
	return release
}

func TestRelayLogsWhatItsNextTriesPrintOnce(t *testing.T) {
	// The second try stays open past the time its stderr would be logged.
	rig := newLogRig(t, `case $n in
1) echo 'one' >&2
	until grep -q one "$root/relay/rpi.log"; do sleep 0.05; done
	echo 'two' >&2; exit 255 ;;
2) echo 'one' >&2; sleep 1.8; echo 'two' >&2; exit 255 ;;
*) rm "$root/agents/manager.json"; echo '{"offset":1,"caught_up":true}' ;;
esac`)
	rig.enrollManager(t)
	if err := rig.run(t); err != nil {
		t.Fatal(err)
	}
	want := "one\ntwo\noutbox connection: EOF\nworking again; repeats left out: 1\n"
	if got := timestamp.ReplaceAllString(rig.read(t), ""); got != want {
		t.Errorf("log =\n%swant\n%s", got, want)
	}
}

// say is a connection printing text and staying quiet long enough for it to be
// logged.
func say(c *connStderr, text string) {
	fmt.Fprint(c, text)
	c.flush()
}

func TestRelayLogsWholeALineThatStartsLikeTheLastOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rpi.log")
	log := openRelayLog(path, time.Now)
	first := &connStderr{log: log}
	say(first, "To sign in, open https://login.example/AAA\n")
	first.settle()
	second := &connStderr{log: log}
	say(second, "To sign in, open ")
	say(second, "https://login.example/BBB\n")
	second.settle()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "To sign in, open https://login.example/AAA\nTo sign in, open https://login.example/BBB\n"
	if got := string(data); got != want {
		t.Errorf("log =\n%swant\n%s", got, want)
	}
}

func TestRelayLeavesARepeatedLineOutOfWhatFollowsIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rpi.log")
	log := openRelayLog(path, time.Now)
	first := &connStderr{log: log}
	say(first, "touch your key\ntimed out\n")
	first.settle()
	second := &connStderr{log: log}
	say(second, "touch your key\ntimed ")
	say(second, "in\n")
	second.settle()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), "touch your key\ntimed out\ntimed in\n"; got != want {
		t.Errorf("log =\n%swant\n%s", got, want)
	}
}

func TestRelayLogsNothingOfAConnectionThatCatchesUp(t *testing.T) {
	rig := newLogRig(t, `echo 'a banner' >&2
echo '{"offset":1,"caught_up":true}'
echo 'a later warning' >&2
sleep 1.8
rm "$root/agents/manager.json"
echo '{"offset":2,"caught_up":true}'`)
	rig.enrollManager(t)
	if err := rig.run(t); err != nil {
		t.Fatal(err)
	}
	if log := rig.read(t); log != "" {
		t.Errorf("log = %q, want it empty", log)
	}
}

func TestRelayKeepsItsLogWithinTheBoundWhileAConnectionIsStuck(t *testing.T) {
	rig := newLogRig(t, `head -c 3000000 /dev/zero | tr '\0' x >&2
printf ' ssh: waiting\n' >&2
exec sleep 30`)
	if err := os.WriteFile(rig.base+".log", oldLog(logBound-40), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := rig.start(t)
	rig.logs(t, "xxx ssh: waiting\n")
	rig.checkLog(t)
	stop()
}

func TestRelayLogsAStuckConnectionOnceItsLogIsFree(t *testing.T) {
	rig := newLogRig(t, `echo 'ssh: waiting' >&2
: > "$dir/first"
exec sleep 30`)
	release := rig.holdLog(t)
	rig.start(t)
	rig.printed(t, "first")
	time.Sleep(stderrDelay + 200*time.Millisecond) // the first try to log it found the log held
	release()
	rig.logs(t, "ssh: waiting\n")
}

func TestRelayDeliversWhileItsLogIsHeld(t *testing.T) {
	// The first try fails, so that there is something to log before delivering.
	rig := newLogRig(t, `[ $n = 1 ] && { echo 'ssh: refused' >&2; exit 255; }
printf '{"offset":1,"envelope":%s}\n' "$(cat "$dir/envelope")"
echo '{"offset":1,"caught_up":true}'
exec sleep 30`)
	rig.envelopeFor(t, "manager")
	rig.enrollManager(t)
	release := rig.holdLog(t)
	rig.start(t)
	// Before the Relay is stopped: one waiting for the lock would never stop.
	t.Cleanup(release)
	eventually(t, 30*time.Second, "delivery", func() bool {
		messages, err := rig.st.Messages("manager")
		return err == nil && len(messages) == 1
	})
}

func TestRelayLogRepeatsItselfAfterARecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rpi.log")
	log := openRelayLog(path, time.Now)
	for range 2 {
		log.noted("a note\n")
		log.noted("a note\n")
		for range 2 {
			stderr := &connStderr{log: log}
			fmt.Fprintln(stderr, "ssh: refused")
			stderr.settle()
			stderr.failed(errors.New("EOF"))
		}
		log.worked()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("a note\nssh: refused\nEOF\nworking again; repeats left out: 1\n", 2)
	if got := timestamp.ReplaceAllString(string(data), ""); got != want {
		t.Errorf("log =\n%swant\n%s", got, want)
	}
}

func TestRelayLogSeesOneFailureBehindTemporaryFileNames(t *testing.T) {
	dir := t.TempDir()
	log := openRelayLog(filepath.Join(dir, "rpi.log"), time.Now)
	// A directory cannot be replaced, and the error names the temporary file.
	target := filepath.Join(dir, "rpi.cursor")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	first := atomicfile.Write(target, []byte("1\n"), store.FileMode)
	second := atomicfile.Write(target, []byte("1\n"), store.FileMode)
	if first == nil || second == nil || first.Error() == second.Error() {
		t.Fatalf("errors = %v and %v, want two that differ", first, second)
	}
	log.failed("", first)
	log.failed("", second)
	data, err := os.ReadFile(filepath.Join(dir, "rpi.log"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "\n"); got != 1 {
		t.Errorf("log = %q, want one line", data)
	}
}

func TestRelayLogKeepsOnlyTheLastFailureToCompare(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rpi.log")
	log := openRelayLog(path, time.Now)
	for _, reason := range []string{"refused", "denied", "refused"} {
		log.failed("", errors.New(reason))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := timestamp.ReplaceAllString(string(data), ""), "refused\ndenied\nrefused\n"; got != want {
		t.Errorf("log = %q, want %q", got, want)
	}
}
