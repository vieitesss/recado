package main

import (
	"errors"
	"fmt"
	"os"
	osExec "os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/lifecycle"
	"github.com/vieitesss/recado/internal/relay"
	"github.com/vieitesss/recado/internal/store"
)

// unpinBed is two Peers, alpha and beta, running the built recado. Alpha's
// command prefix for beta is an ssh stand-in that runs beta's recado; beta has
// none for alpha unless a test gives it one.
type unpinBed struct {
	t           *testing.T
	alpha, beta *listenerBed
	dir         string
	// senderLocks keep a held send from starting the process that would send it.
	senderLocks map[*listenerBed]func()
}

// The stand-in runs $HOSTS/HOST and adds "HOST KIND" to $HOSTS/log before each
// command. When $HOSTS/HOST.before or .after holds a shell line it runs around
// the command of the kind named there, once, after letting as many pass as the
// number following the kind; kill -9 $PPID in it ends the recado that ran ssh.
const standInSSH = `#!/bin/sh
while [ "$1" = -o ]; do shift 2; done
host=$1; shift
[ "$1" = recado ] || exit 127
shift
if [ -e "$HOSTS/$host.off" ]; then echo "ssh: connect to host $host port 22: Connection refused" >&2; exit 255; fi
hook() {
	f="$HOSTS/$host.$1"
	[ -e "$f" ] || return 0
	read -r command skip < "$f"
	[ "$command" = "$2" ] || return 0
	line=$(sed -n 2p "$f")
	if [ "${skip:-0}" -gt 0 ]; then
		printf '%s %s\n%s\n' "$command" $((skip - 1)) "$line" > "$f"
		return 0
	fi
	rm "$f"
	eval "$line"
}
case "$1 $2" in
"machine unpin") kind=unpin ;;
"deliver --json") kind=deliver ;;
*) kind=other ;;
esac
echo "$host $kind" >> "$HOSTS/log"
hook before $kind
"$HOSTS/$host" "$@"
rc=$?
hook after $kind
exit $rc
`

func newUnpinBed(t *testing.T) *unpinBed {
	t.Helper()
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	b := &unpinBed{t: t, alpha: newListenerBed(t, alpha), beta: newListenerBed(t, beta), dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(b.dir, "ssh"), []byte(standInSSH), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, bed := range []*listenerBed{b.alpha, b.beta} {
		bed.env = envWith(bed.env, map[string]string{"PATH": b.dir + string(os.PathListSeparator) + os.Getenv("PATH"), "HOSTS": b.dir, "WAYLAND_DISPLAY": ""})
		b.host(bed.node.name, bed, bed.bin)
	}
	b.senderLocks = map[*listenerBed]func(){}
	for _, bed := range []*listenerBed{b.alpha, b.beta} {
		if err := os.MkdirAll(bed.node.listenerDir(), store.DirMode); err != nil {
			t.Fatal(err)
		}
		lock, err := lifecycle.Lock(bed.node.lockPath())
		if err != nil {
			t.Fatal(err)
		}
		release := sync.OnceFunc(func() { store.Unlock(lock) })
		b.senderLocks[bed] = release
		t.Cleanup(release)
	}
	b.prefix(b.alpha, "beta")
	b.alpha.register("asker", os.Getpid())
	b.beta.register("worker", os.Getpid())
	t.Cleanup(b.endRelays)
	return b
}

// endRelays ends the relays a command prefix brought, and what they run on the
// other side, before their state is removed.
func (b *unpinBed) endRelays() {
	for _, bed := range []*listenerBed{b.alpha, b.beta} {
		for _, name := range []string{"alpha", "beta"} {
			base := filepath.Join(bed.node.state, "relay", name)
			if _, err := os.Stat(base + ".senders"); err != nil {
				continue
			}
			// It was started detached and may not be running yet.
			waitListenerFor(b.t, "the relay to start", func() bool { return recordedPID(base+".lock") > 0 })
			lock, err := lifecycle.Instance{LockPath: base + ".lock", Args: []string{"relay", name}}.End()
			if err != nil {
				b.t.Errorf("end the relay: %v", err)
				continue
			}
			store.Unlock(lock)
		}
	}
	for _, bed := range []*listenerBed{b.alpha, b.beta} {
		waitListenerFor(b.t, "the outbox follows to end", func() bool {
			follows, err := relay.EndOutboxFollows(bed.node.state)
			return err != nil || len(follows) == 0
		})
	}
}

func (b *unpinBed) listen(bed *listenerBed) {
	b.t.Helper()
	b.senderLocks[bed]()
	startPeerListener(b.t, bed)
}

// host makes HOST over ssh run bin as bed.
func (b *unpinBed) host(name string, bed *listenerBed, bin string) {
	b.t.Helper()
	var line strings.Builder
	line.WriteString("#!/bin/sh\nexec env -i")
	for _, kv := range bed.env {
		line.WriteString(" " + shellQuote(kv))
	}
	line.WriteString(" " + shellQuote(bin) + ` "$@"` + "\n")
	b.script(name, line.String())
}

func (b *unpinBed) script(name, body string) {
	b.t.Helper()
	if err := writeExecutable(filepath.Join(b.dir, name), []byte(body), 0o700); err != nil {
		b.t.Fatal(err)
	}
}

// prefix gives bed a command prefix for the machine name.
func (b *unpinBed) prefix(bed *listenerBed, name string) {
	b.t.Helper()
	if err := bed.node.reg.Add(name, "ssh", name); err != nil {
		b.t.Fatal(err)
	}
}

func (b *unpinBed) off(host string) func() {
	b.t.Helper()
	path := filepath.Join(b.dir, host+".off")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		b.t.Fatal(err)
	}
	return func() { _ = os.Remove(path) }
}

// hook runs line once, before or after ssh to host runs a command of kind.
func (b *unpinBed) hook(host, when, kind, line string) {
	b.t.Helper()
	if err := os.WriteFile(filepath.Join(b.dir, host+"."+when), []byte(kind+"\n"+line+"\n"), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

// hold saves bodies on from for agent on the other machine, which has no live
// agent and so takes nothing.
func (b *unpinBed) hold(from *listenerBed, sender, to string, bodies ...string) {
	b.t.Helper()
	for _, body := range bodies {
		b.send(from, sender, "send", to, body)
	}
}

// send runs a send command as sender with the other side's port closed.
func (b *unpinBed) send(bed *listenerBed, sender string, args ...string) string {
	b.t.Helper()
	out, errOut := mustNodeCLI(b.t, bed, "recado://local/"+sender, args...)
	return out + errOut
}

func (b *unpinBed) held(bed *listenerBed, other *listenerBed) []string {
	b.t.Helper()
	held, err := bed.st.HeldForPeer(other.node.id)
	if err != nil {
		b.t.Fatal(err)
	}
	var bodies []string
	for _, m := range held {
		bodies = append(bodies, m.Envelope.Body)
	}
	return bodies
}

func bodies(t *testing.T, bed *listenerBed, agent string) []string {
	t.Helper()
	var out []string
	for _, m := range storedMessages(t, bed, agent) {
		out = append(out, m.Envelope.Body)
	}
	return out
}

// arrives waits for agent's mailbox to hold exactly want, in that order.
func arrives(t *testing.T, bed *listenerBed, agent string, want ...string) {
	t.Helper()
	waitListenerFor(t, fmt.Sprintf("%s to hold %q", agent, want), func() bool {
		return len(bodies(t, bed, agent)) >= len(want)
	})
	if got := bodies(t, bed, agent); !slices.Equal(got, want) {
		t.Fatalf("%s mailbox = %q, want %q", agent, got, want)
	}
}

func (b *unpinBed) unpin(bed *listenerBed, arg string) (string, string, error) {
	b.t.Helper()
	return runNodeCLIStreams(b.t, bed, "", "machine", "unpin", arg)
}

func (b *unpinBed) mustUnpin(bed *listenerBed, arg string) (string, string) {
	b.t.Helper()
	out, errOut, err := b.unpin(bed, arg)
	if err != nil {
		b.t.Fatalf("machine unpin %s: %v: %s%s", arg, err, out, errOut)
	}
	return out, errOut
}

func (b *unpinBed) mustBePinned(bed *listenerBed, name string, want bool) {
	b.t.Helper()
	_, err := bed.node.reg.LookupPeer(name)
	if (err == nil) != want {
		b.t.Fatalf("%s pinned on %s = %v, want %v", name, bed.node.name, err == nil, want)
	}
}

func exitCodeOf(err error) int {
	var exit *osExec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return 0
}

func TestUnpinMovesWhatIsHeldOnEachSide(t *testing.T) {
	for name, held := range map[string]struct{ alpha, beta []string }{
		"none":  {},
		"alpha": {alpha: []string{"a1", "a2", "a3"}},
		"beta":  {beta: []string{"b1", "b2", "b3"}},
		"both":  {alpha: []string{"a1", "a2"}, beta: []string{"b1", "b2"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newUnpinBed(t)
			b.hold(b.alpha, "asker", "recado://beta/worker", held.alpha...)
			b.hold(b.beta, "worker", "recado://alpha/asker", held.beta...)
			out, _ := b.mustUnpin(b.alpha, "beta")
			if out != "" {
				t.Errorf("stdout = %q, want nothing", out)
			}
			b.mustBePinned(b.alpha, "beta", false)
			b.mustBePinned(b.beta, "alpha", false)
			if _, err := b.alpha.node.reg.Lookup("beta"); err != nil {
				t.Errorf("the machine entry is gone: %v", err)
			}
			if left := append(b.held(b.alpha, b.beta), b.held(b.beta, b.alpha)...); len(left) != 0 {
				t.Errorf("still held: %q", left)
			}
			// What alpha had is there at once; what beta had comes by the relay.
			if got := bodies(t, b.beta, "worker"); !slices.Equal(got, held.alpha) {
				t.Errorf("beta worker = %q, want %q", got, held.alpha)
			}
			arrives(t, b.alpha, "asker", held.beta...)
		})
	}
}

func TestUnpinThenReplyToAMessageThatCameDirectly(t *testing.T) {
	b := newUnpinBed(t)
	b.listen(b.beta)
	b.send(b.alpha, "asker", "ask", "recado://beta/worker", "which?")
	b.listen(b.alpha)
	b.send(b.beta, "worker", "ask", "recado://alpha/asker", "and you?")
	b.mustUnpin(b.alpha, "beta")

	question := storedMessages(t, b.beta, "worker")[0]
	b.send(b.beta, "worker", "reply", question.Short, "this one")
	arrives(t, b.alpha, "asker", "and you?", "this one")
	b.send(b.beta, "worker", "send", "recado://alpha/asker", "by name")
	arrives(t, b.alpha, "asker", "and you?", "this one", "by name")

	other := storedMessages(t, b.alpha, "asker")[0]
	b.send(b.alpha, "asker", "reply", other.Short, "me too")
	arrives(t, b.beta, "worker", "which?", "me too")
}

func TestUnpinFromTheSideWithoutAPrefix(t *testing.T) {
	b := newUnpinBed(t)
	b.hold(b.beta, "worker", "recado://alpha/asker", "b1", "b2")
	b.hold(b.alpha, "asker", "recado://beta/worker", "a1")
	out, _ := b.mustUnpin(b.beta, "alpha")
	want := "recado machine unpin beta1111"
	if !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
	b.mustBePinned(b.beta, "alpha", false)
	b.mustBePinned(b.alpha, "beta", true)
	ls, _ := mustNodeCLI(t, b.beta, "", "machine", "ls", "--json")
	if got := strings.Join(strings.Fields(ls), ""); !strings.Contains(got, `{"name":"alpha","kind":"upstream","target":"alpha1111","route":"outbox"}`) {
		t.Errorf("machine ls = %s", ls)
	}
	_, errOut := b.mustUnpin(b.beta, "alpha")
	if !strings.Contains(errOut, "already unpinned") {
		t.Errorf("unpin again says %q", errOut)
	}

	// Alpha has not unpinned yet: what it sends stays held.
	b.hold(b.alpha, "asker", "recado://beta/worker", "a2")
	b.mustUnpin(b.alpha, "beta1111")
	b.mustBePinned(b.alpha, "beta", false)
	arrives(t, b.beta, "worker", "a1", "a2")
	arrives(t, b.alpha, "asker", "b1", "b2")

	mustNodeCLI(t, b.beta, "", "machine", "rm", "alpha")
	if _, err := b.beta.node.reg.LookupUpstream("alpha"); err == nil {
		t.Error("machine rm left the upstream entry")
	}
}

func TestUnpinWithPrefixesBothWays(t *testing.T) {
	b := newUnpinBed(t)
	b.prefix(b.beta, "alpha")
	b.hold(b.alpha, "asker", "recado://beta/worker", "a1")
	b.hold(b.beta, "worker", "recado://alpha/asker", "b1")
	out, _ := b.mustUnpin(b.alpha, "beta")
	if out != "" {
		t.Errorf("stdout = %q, want nothing", out)
	}
	b.mustBePinned(b.beta, "alpha", false)
	arrives(t, b.beta, "worker", "a1")
	arrives(t, b.alpha, "asker", "b1")
}

func TestUnpinChangesNothingHereWhenTheOtherSideCannotBeAsked(t *testing.T) {
	for name, tc := range map[string]struct {
		breaks func(b *unpinBed)
		want   string
	}{
		"off": {func(b *unpinBed) { b.off("beta") }, "Connection refused"},
		"too old": {func(b *unpinBed) {
			b.script("beta", "#!/bin/sh\nif [ \"$2\" = identify ]; then echo '{\"id\":\"beta1111\",\"listen\":\"127.0.0.1:1\",\"fingerprint\":\"f\"}'; exit 0; fi\necho 'recado: unknown flag: --asked' >&2\nexit 2\n")
		}, "update recado"},
		"another machine": {func(b *unpinBed) {
			b.script("beta", "#!/bin/sh\necho '{\"id\":\"gamma\",\"listen\":\"127.0.0.1:1\",\"fingerprint\":\"f\"}'\n")
		}, "different machine"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newUnpinBed(t)
			b.hold(b.alpha, "asker", "recado://beta/worker", "a1")
			tc.breaks(b)
			out, errOut, err := b.unpin(b.alpha, "beta")
			if exitCodeOf(err) != 1 || !strings.Contains(out+errOut, tc.want) {
				t.Fatalf("unpin = %v: %s%s; want exit 1 naming %q", err, out, errOut, tc.want)
			}
			b.mustBePinned(b.alpha, "beta", true)
			if got := b.held(b.alpha, b.beta); !slices.Equal(got, []string{"a1"}) {
				t.Errorf("held = %q", got)
			}
		})
	}
}

func TestUnpinGoesOnWhenTheOtherSideHasNoPin(t *testing.T) {
	b := newUnpinBed(t)
	if err := b.beta.node.reg.Unpin("alpha"); err != nil {
		t.Fatal(err)
	}
	b.hold(b.alpha, "asker", "recado://beta/worker", "a1")
	b.mustUnpin(b.alpha, "beta")
	arrives(t, b.beta, "worker", "a1")
	if _, errOut := b.mustUnpin(b.alpha, "beta"); !strings.Contains(errOut, "already unpinned") {
		t.Errorf("unpin again says %q", errOut)
	}
}

func TestUnpinThatFailsHalfwaySaysWhatIsLeftAndCarriesOn(t *testing.T) {
	b := newUnpinBed(t)
	b.hold(b.alpha, "asker", "recado://beta/worker", "a1", "a2", "a3")
	b.hook("beta", "after", "deliver", `touch "$HOSTS/beta.off"`)
	out, errOut, err := b.unpin(b.alpha, "beta")
	if exitCodeOf(err) != 1 || !strings.Contains(errOut, "2 held messages are left") {
		t.Fatalf("unpin = %v: %s%s", err, out, errOut)
	}
	b.mustBePinned(b.alpha, "beta", true)
	if got := b.held(b.alpha, b.beta); !slices.Equal(got, []string{"a2", "a3"}) {
		t.Fatalf("held = %q", got)
	}
	if err := os.Remove(filepath.Join(b.dir, "beta.off")); err != nil {
		t.Fatal(err)
	}
	b.mustUnpin(b.alpha, "beta")
	arrives(t, b.beta, "worker", "a1", "a2", "a3")
}

func TestUnpinKilledBetweenTwoStepsFinishesWhenRunAgain(t *testing.T) {
	const kill = `kill -9 $PPID`
	for name, at := range map[string]struct{ when, kind string }{
		"before the other side unpins":     {"before", "unpin"},
		"after the other side unpins":      {"after", "unpin"},
		"before the first held message":    {"before", "deliver"},
		"after a delivery, before it left": {"after", "deliver"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newUnpinBed(t)
			b.hold(b.alpha, "asker", "recado://beta/worker", "a1", "a2")
			b.hold(b.beta, "worker", "recado://alpha/asker", "b1")
			b.hook("beta", at.when, at.kind, kill)
			if _, _, err := b.unpin(b.alpha, "beta"); err == nil {
				t.Fatal("unpin was not killed")
			}
			b.mustBePinned(b.alpha, "beta", true)
			b.mustUnpin(b.alpha, "beta")
			b.mustBePinned(b.alpha, "beta", false)
			arrives(t, b.beta, "worker", "a1", "a2")
			arrives(t, b.alpha, "asker", "b1")
		})
	}
}

// The other side is killed while it moves its own messages over its prefix.
func TestUnpinFinishesWhenTheOtherSideWasKilledMoving(t *testing.T) {
	b := newUnpinBed(t)
	b.prefix(b.beta, "alpha")
	b.hold(b.beta, "worker", "recado://alpha/asker", "b1", "b2")
	b.hook("alpha", "after", "deliver", `kill -9 $PPID`)
	if _, _, err := b.unpin(b.alpha, "beta"); exitCodeOf(err) != 1 {
		t.Fatalf("unpin = %v, want exit 1", err)
	}
	b.mustBePinned(b.alpha, "beta", true)
	b.mustBePinned(b.beta, "alpha", true)
	b.mustUnpin(b.alpha, "beta")
	arrives(t, b.alpha, "asker", "b1", "b2")
}

// Killed on the side without a prefix, the queue is in one of two states that
// no hook can stop at: the Outbox has the messages and the pin is still there,
// or the pin is gone and the messages are still held.
func TestUnpinToTheOutboxFinishesFromEitherHalf(t *testing.T) {
	for name, unpinned := range map[string]bool{"appended, still pinned": false, "unpinned, still held": true} {
		t.Run(name, func(t *testing.T) {
			b := newUnpinBed(t)
			b.hold(b.beta, "worker", "recado://alpha/asker", "b1", "b2")
			held, err := b.beta.st.HeldForPeer(b.alpha.node.id)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range held {
				env := m.Envelope
				env.To.Machine, env.To.Upstream = b.alpha.node.id, true
				if err := b.beta.st.AppendOutbox(env); err != nil {
					t.Fatal(err)
				}
			}
			if unpinned {
				if err := b.beta.node.reg.Unpin("alpha"); err != nil {
					t.Fatal(err)
				}
			}
			b.mustUnpin(b.beta, "alpha")
			b.mustBePinned(b.beta, "alpha", false)
			if left := b.held(b.beta, b.alpha); len(left) != 0 {
				t.Fatalf("held = %q", left)
			}
			b.mustUnpin(b.alpha, "beta")
			arrives(t, b.alpha, "asker", "b1", "b2")
		})
	}
}

func TestUnpinTellsTheSenderOfARefusedMessage(t *testing.T) {
	b := newUnpinBed(t)
	b.hold(b.alpha, "asker", "recado://beta/worker", "a1")
	b.hold(b.alpha, "asker", "recado://beta/nobody", "lost")
	b.hold(b.alpha, "asker", "recado://beta/worker", "a2")
	b.mustUnpin(b.alpha, "beta")
	arrives(t, b.beta, "worker", "a1", "a2")
	notices := bodies(t, b.alpha, "asker")
	if len(notices) != 1 || !strings.Contains(notices[0], "undeliverable") || !strings.Contains(notices[0], "nobody") {
		t.Fatalf("asker = %q, want one notice about nobody", notices)
	}
}

func TestUnpinKeepsAMessageSentWhileItRuns(t *testing.T) {
	b := newUnpinBed(t)
	b.hold(b.alpha, "asker", "recado://beta/worker", "a1")
	// The send finds the sender lock taken and leaves its message held.
	b.hook("beta", "before", "deliver", `"$HOSTS/alpha-late"`)
	late := "#!/bin/sh\nexec env -i"
	for _, kv := range envWith(b.alpha.env, map[string]string{"RECADO_ADDR": "recado://local/asker"}) {
		late += " " + shellQuote(kv)
	}
	b.script("alpha-late", late+" "+shellQuote(b.alpha.bin)+" send recado://beta/worker late >&2\n")
	b.mustUnpin(b.alpha, "beta")
	if left := b.held(b.alpha, b.beta); len(left) != 0 {
		t.Fatalf("held = %q", left)
	}
	arrives(t, b.beta, "worker", "a1", "late")
}

func TestUnpinMovesAnAttachmentAndPinsAgain(t *testing.T) {
	b := newUnpinBed(t)
	file := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(file, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.send(b.alpha, "asker", "send", "recado://beta/worker", "over ssh", "--file", file)
	b.send(b.beta, "worker", "send", "recado://alpha/asker", "by outbox", "--file", file)
	b.mustUnpin(b.alpha, "beta")
	arrives(t, b.beta, "worker", "over ssh")
	arrives(t, b.alpha, "asker", "by outbox")
	for _, got := range []struct {
		bed   *listenerBed
		agent string
	}{{b.beta, "worker"}, {b.alpha, "asker"}} {
		files := storedMessages(t, got.bed, got.agent)[0].Envelope.Attachments
		if len(files) != 1 {
			t.Fatalf("%s attachments = %+v", got.agent, files)
		}
		data, err := os.ReadFile(files[0].Path)
		if err != nil || string(data) != "payload" {
			t.Fatalf("%s attachment = %q, %v", got.agent, data, err)
		}
	}

	b.alpha.node.pin(b.beta.node)
	b.beta.node.pin(b.alpha.node)
	b.listen(b.alpha)
	b.send(b.beta, "worker", "send", "recado://alpha/asker", "direct again")
	arrives(t, b.alpha, "asker", "by outbox", "direct again")
}

func TestUnpinOfAnUnknownMachineIsAUsageError(t *testing.T) {
	b := newUnpinBed(t)
	_, errOut, err := b.unpin(b.alpha, "nothing")
	if exitCodeOf(err) != 2 {
		t.Fatalf("unpin = %v: %s", err, errOut)
	}
}

// The other side answers identify, then keeps the connection and says nothing.
func TestUnpinGivesUpOnASideThatHangs(t *testing.T) {
	b := newUnpinBed(t)
	b.hold(b.alpha, "asker", "recado://beta/worker", "a1")
	pidFile := filepath.Join(b.dir, "hung.pid")
	// exec leaves the hang in the one process, as a hung ssh is.
	b.hook("beta", "before", "unpin", `echo $$ > "$HOSTS/hung.pid"; exec sleep 8`)

	t.Setenv("PATH", b.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOSTS", b.dir)
	t.Setenv("HOME", t.TempDir())
	a := newApp()
	a.Root, a.Machines, a.unpinTimeout = b.alpha.node.state, b.alpha.node.reg, time.Second
	start := time.Now()
	out, errOut, err := execStreams(t, a, "", "machine", "unpin", "beta")
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("unpin took %s, want the wait bounded", elapsed)
	}
	if exitCode(err) != 1 {
		t.Fatalf("unpin = %v: %s%s; want exit 1", err, out, errOut)
	}
	for _, want := range []string{"the beta machine was not unpinned here", "timed out", "run recado machine unpin beta again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the hung process %d is still there: %v", pid, err)
	}
	b.mustBePinned(b.alpha, "beta", true)
	if got := b.held(b.alpha, b.beta); !slices.Equal(got, []string{"a1"}) {
		t.Fatalf("held = %q", got)
	}

	b.mustUnpin(b.alpha, "beta")
	b.mustBePinned(b.alpha, "beta", false)
	arrives(t, b.beta, "worker", "a1")
}
