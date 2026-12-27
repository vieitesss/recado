package launch_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

const defaultCompletionID = "01J00000000000000000000001"

func fixtureRecadoStore(t *testing.T, f *fixture) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(f.stateDir, "recado"))
	if err != nil {
		t.Fatalf("open fixture recado store: %v", err)
	}
	return st
}

func holdRelayInstanceLock(t *testing.T, f *fixture, machine string) {
	t.Helper()
	dir := filepath.Join(f.stateDir, "recado", "relay")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir relay dir: %v", err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, machine+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open relay instance lock: %v", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		t.Fatalf("hold relay instance lock: %v", err)
	}
	t.Cleanup(func() { _ = lock.Close() })
}

func assertReturnRouteEnrolled(t *testing.T, rf *remoteFixture, agent string) {
	t.Helper()
	path := filepath.Join(rf.stateDir, "recado", "relay", "rpi.senders")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read relay senders: %v", err)
	}
	if got, want := string(data), agent+"\n"; got != want {
		t.Fatalf("relay senders = %q, want %q", got, want)
	}
}

func assertNoReturnRouteEnrolled(t *testing.T, rf *remoteFixture) {
	t.Helper()
	path := filepath.Join(rf.stateDir, "recado", "relay", "rpi.senders")
	data, err := os.ReadFile(path)
	if err == nil && len(data) != 0 {
		t.Fatalf("relay senders = %q, want no Sender", data)
	}
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read relay senders: %v", err)
	}
}

func seedRecadoMessageIn(t *testing.T, f *fixture, mailbox, id, from, kind, report string) {
	t.Helper()
	if id == "" {
		id = defaultCompletionID
	}
	fromAddr, err := addr.Parse(from)
	if err != nil {
		t.Fatalf("parse from address %q: %v", from, err)
	}
	env, err := envelope.New(fromAddr, addr.Local(mailbox), kind, "TASK COMPLETE", map[string]string{"report": report})
	if err != nil {
		t.Fatalf("new envelope: %v", err)
	}
	env.ID = id
	if _, err := fixtureRecadoStore(t, f).Append(mailbox, env, false); err != nil {
		t.Fatalf("append message %s to %s: %v", id, mailbox, err)
	}
}

func seedRecadoReadMessageIn(t *testing.T, f *fixture, mailbox, id, from, kind, report string) {
	t.Helper()
	if id == "" {
		id = defaultCompletionID
	}
	fromAddr, err := addr.Parse(from)
	if err != nil {
		t.Fatalf("parse from address %q: %v", from, err)
	}
	env, err := envelope.New(fromAddr, addr.Local(mailbox), kind, "TASK COMPLETE", map[string]string{"report": report})
	if err != nil {
		t.Fatalf("new envelope: %v", err)
	}
	env.ID = id
	env.Meta["seed"] = id
	st := fixtureRecadoStore(t, f)
	if _, err := st.Append(mailbox, env, false); err != nil {
		t.Fatalf("append message %s to %s: %v", id, mailbox, err)
	}
	if _, err := st.Mailbox(mailbox, store.MailboxOptions{
		Meta:  map[string]string{"seed": id},
		Claim: true,
	}); err != nil {
		t.Fatalf("claim message %s in %s: %v", id, mailbox, err)
	}
	if err := st.MarkRead(mailbox, []string{id}); err != nil {
		t.Fatalf("mark message %s read in %s: %v", id, mailbox, err)
	}
}

func seedManagerMessage(t *testing.T, f *fixture, id, from, kind, report string) {
	t.Helper()
	seedRecadoMessageIn(t, f, "manager", id, from, kind, report)
}

func seedManagerReadMessage(t *testing.T, f *fixture, id, from, kind, report string) {
	t.Helper()
	seedRecadoReadMessageIn(t, f, "manager", id, from, kind, report)
}

func recadoShortID(t *testing.T, f *fixture, mailbox, fullID string) string {
	t.Helper()
	msgs, err := fixtureRecadoStore(t, f).Messages(mailbox)
	if err != nil {
		t.Fatalf("messages %s: %v", mailbox, err)
	}
	for _, msg := range msgs {
		if msg.Envelope.ID == fullID {
			return msg.Short
		}
	}
	t.Fatalf("message %s not found in %s", fullID, mailbox)
	return ""
}

func resetRecadoMailbox(t *testing.T, f *fixture, mailbox string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(f.stateDir, "recado", "mail", mailbox)); err != nil {
		t.Fatalf("reset mailbox %s: %v", mailbox, err)
	}
}

func fixtureMailboxFile(f *fixture, mailbox string) string {
	return filepath.Join(f.stateDir, "recado", "mail", mailbox, "inbox.jsonl")
}

func appendDamagedMailboxLine(t *testing.T, f *fixture, mailbox string) {
	t.Helper()
	path := fixtureMailboxFile(f, mailbox)
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open mailbox %s: %v", path, err)
	}
	defer fh.Close()
	if _, err := fh.WriteString("{not json\n"); err != nil {
		t.Fatalf("append damaged mailbox line: %v", err)
	}
}

func setRecadoAgent(t *testing.T, f *fixture, id, name, state string) {
	t.Helper()
	st := fixtureRecadoStore(t, f)
	err := st.Register(store.Agent{
		ID:      id,
		Harness: "fake",
		PID:     os.Getpid(),
		Name:    name,
		CWD:     f.repoDir,
	})
	if err != nil {
		t.Fatalf("register fixture agent %s: %v", id, err)
	}
	if err := st.SetState(id, store.AgentState(state)); err != nil {
		t.Fatalf("set fixture agent %s state %q: %v", id, state, err)
	}
}

func writeDamagedRecadoRegistryEntry(t *testing.T, f *fixture, id string) {
	t.Helper()
	dir := filepath.Join(f.stateDir, "recado", "agents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir recado agents: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte("{not json\n"), 0o600); err != nil {
		t.Fatalf("write damaged agent %s: %v", id, err)
	}
}

func breakRecadoRegistry(t *testing.T, f *fixture) {
	t.Helper()
	root := filepath.Join(f.stateDir, "recado")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir recado root: %v", err)
	}
	agents := filepath.Join(root, "agents")
	if err := os.RemoveAll(agents); err != nil {
		t.Fatalf("remove recado agents: %v", err)
	}
	if err := os.WriteFile(agents, []byte("not a directory\n"), 0o600); err != nil {
		t.Fatalf("break recado agents: %v", err)
	}
}

func healRecadoRegistry(t *testing.T, f *fixture) {
	t.Helper()
	agents := filepath.Join(f.stateDir, "recado", "agents")
	if err := os.RemoveAll(agents); err != nil {
		t.Fatalf("remove broken recado agents: %v", err)
	}
	if err := os.MkdirAll(agents, 0o700); err != nil {
		t.Fatalf("create recado agents: %v", err)
	}
}

func setPathWithoutRecado(t *testing.T, f *fixture) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.binDir, "recado")); err != nil {
		t.Fatalf("remove recado stub: %v", err)
	}
	dirs := []string{f.binDir}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || dir == f.binDir {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "recado")); err == nil {
			continue
		}
		dirs = append(dirs, dir)
	}
	path := strings.Join(dirs, string(os.PathListSeparator))
	f.setEnv("PATH", path)
	for _, dir := range filepath.SplitList(path) {
		if _, err := os.Stat(filepath.Join(dir, "recado")); err == nil {
			t.Fatalf("recado still on PATH at %s", filepath.Join(dir, "recado"))
		}
	}
}

const remoteRecadoStub = `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$FIXTURE_DIR/recado.log"
case "${1:-}" in
    outbox)
        exit 0
        ;;
    agents)
        if [ -f "$FIXTURE_DIR/recado-agents-rpi.json" ]; then
            cat "$FIXTURE_DIR/recado-agents-rpi.json"
        else
            printf '{"agents":[]}\n'
        fi
        ;;
    *)
        printf 'recado: unexpected remote command: %s\n' "$*" >&2
        exit 1
        ;;
esac
`

func installRemoteRecadoStub(t *testing.T, remoteBinDir string) {
	t.Helper()
	writeExe(t, filepath.Join(remoteBinDir, "recado"), remoteRecadoStub)
}

func wrapRemoteRecado(t *testing.T, rf *remoteFixture, body string) {
	t.Helper()
	path := filepath.Join(rf.remoteBinDir, "recado")
	orig := path + ".orig"
	if err := os.Rename(path, orig); err != nil {
		t.Fatalf("rename remote recado stub: %v", err)
	}
	writeExe(t, path, "#!/bin/sh\nset -eu\n"+body+"\nexec \""+orig+"\" \"$@\"\n")
}
