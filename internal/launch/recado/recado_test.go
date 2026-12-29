package recado_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/launch/recado"
	"github.com/vieitesss/recado/internal/store"
)

func setRecadoStateDir(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "recado")
	t.Setenv("RECADO_STATE_DIR", root)
	return root
}

func writeTestAgent(t *testing.T, root, id, name, state string) {
	t.Helper()
	st, err := store.Open(root)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	err = st.Register(store.Agent{
		ID:      id,
		Harness: "fake",
		PID:     os.Getpid(),
		Name:    name,
	})
	if err != nil {
		t.Fatalf("register agent %s: %v", id, err)
	}
	if err := st.SetState(id, store.AgentState(state)); err != nil {
		t.Fatalf("set agent %s state %q: %v", id, state, err)
	}
}

func appendTestMessage(t *testing.T, root, mailbox, id, from, kind, report string) {
	t.Helper()
	st, err := store.Open(root)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	fromAddr, err := addr.Parse(from)
	if err != nil {
		t.Fatalf("parse from %q: %v", from, err)
	}
	env, err := envelope.New(fromAddr, addr.Local(mailbox), kind, "TASK COMPLETE", map[string]string{"report": report})
	if err != nil {
		t.Fatalf("new envelope: %v", err)
	}
	env.ID = id
	if _, err := st.Append(mailbox, env, false); err != nil {
		t.Fatalf("append message %s: %v", id, err)
	}
}

func mailboxShortID(t *testing.T, root, mailbox, fullID string) string {
	t.Helper()
	st, err := store.Open(root)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	msgs, err := st.Messages(mailbox)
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

func TestAgentStateCheckedDoesNotTreatAskingAsIdle(t *testing.T) {
	root := setRecadoStateDir(t)
	writeTestAgent(t, root, "sub", "sub", "asking")
	state, ok, err := recado.AgentStateChecked(context.Background(), "sub", "local")
	if err != nil || !ok || state != "asking" {
		t.Fatalf("AgentStateChecked(asking) = %q, %v, %v; want asking, true, nil", state, ok, err)
	}
	writeTestAgent(t, root, "sub", "sub", "idle")
	state, ok, err = recado.AgentStateChecked(context.Background(), "sub", "local")
	if err != nil || !ok || state != "idle" {
		t.Fatalf("AgentStateChecked(idle) = %q, %v, %v; want idle, true, nil", state, ok, err)
	}
}

func TestAgentStateCheckedMatchesIDOrNameNotBareSuffix(t *testing.T) {
	cases := []struct {
		name   string
		agent  string
		agentN string
		want   bool
	}{
		{name: "exact id matches", agent: "subagent-build-one", agentN: "other", want: true},
		{name: "exact name matches", agent: "agent1", agentN: "subagent-build-one", want: true},
		{name: "bare suffix does not match", agent: "othersubagent-build-one", agentN: "other", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := setRecadoStateDir(t)
			writeTestAgent(t, root, tc.agent, tc.agentN, "busy")
			state, ok, err := recado.AgentStateChecked(context.Background(), "subagent-build-one", "local")
			if err != nil {
				t.Fatalf("AgentStateChecked error = %v, want nil", err)
			}
			if ok != tc.want {
				t.Fatalf("AgentStateChecked found = %v, want %v", ok, tc.want)
			}
			if ok && state != "busy" {
				t.Fatalf("AgentStateChecked state = %q, want busy", state)
			}
		})
	}
}

func readMailboxStuckOnFlock() bool {
	stacks := make([]byte, 1<<20)
	stacks = stacks[:runtime.Stack(stacks, true)]
	for _, goroutine := range strings.Split(string(stacks), "\n\n") {
		if strings.Contains(goroutine, "syscall.Flock(") && strings.Contains(goroutine, "readMailbox") {
			return true
		}
	}
	return false
}

func TestMailboxReadReturnsWhenContextEndsWhileLockHeld(t *testing.T) {
	root := setRecadoStateDir(t)
	const id = "01J0000000000000000000A1BZ"
	appendTestMessage(t, root, "manager", id, "recado://local/sub", "complete", "/r")
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := store.LockFile(st.MailboxPath("manager"), os.O_RDWR|os.O_APPEND|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		t.Fatalf("lock mailbox: %v", err)
	}
	var once sync.Once
	release := func() { once.Do(func() { store.Unlock(lock) }) }
	t.Cleanup(release)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := recado.ResolveCompletion(ctx, "recado://local/manager", "sub", "/r", "A1BZ")
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !readMailboxStuckOnFlock() {
		if time.Now().After(deadline) {
			t.Fatal("readMailbox never blocked on the mailbox lock")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("readMailbox did not return within 500ms after context ended")
	}
}

func TestCompletedAfterFiltersBySenderAndAnchor(t *testing.T) {
	root := setRecadoStateDir(t)
	const (
		idPrefix = "01J0000000000000000000"
		old1ID   = idPrefix + "A1BZ"
		msg1ID   = idPrefix + "A2BZ"
		old2ID   = idPrefix + "A3BZ"
		other3ID = idPrefix + "A4BZ"
		later3ID = idPrefix + "A5BZ"
	)
	appendTestMessage(t, root, "manager", old1ID, "recado://local/sub", "complete", "/r")
	appendTestMessage(t, root, "manager", msg1ID, "recado://local/sub", "message", "")
	appendTestMessage(t, root, "manager", old2ID, "recado://local/sub", "complete", "/r")
	appendTestMessage(t, root, "manager", other3ID, "recado://local/other", "complete", "/r")
	appendTestMessage(t, root, "manager", later3ID, "recado://local/sub", "complete", "/r")
	later3Short := mailboxShortID(t, root, "manager", later3ID)
	ctx := context.Background()

	anchorID, err := recado.ResolveCompletion(ctx, "recado://local/manager", "sub", "/r", "A3BZ")
	if err != nil || anchorID != old2ID {
		t.Fatalf("ResolveCompletion(A3BZ) = %q, %v; want full anchor id %q", anchorID, err, old2ID)
	}
	for _, query := range []string{"a3bz", strings.ToLower(old2ID)} {
		id, err := recado.ResolveCompletion(ctx, "recado://local/manager", "sub", "/r", query)
		if err != nil || id != anchorID {
			t.Fatalf("ResolveCompletion(%s) = %q, %v; want %q", query, id, err, anchorID)
		}
	}

	later, ok := recado.CompletedAfter(ctx, "recado://local/manager", "sub", "/r", anchorID)
	if !ok || later.Short != later3Short {
		t.Fatalf("CompletedAfter(anchor) = %q, %v; want %q, true", later.Short, ok, later3Short)
	}
	if got, ok := recado.CompletedAfter(ctx, "recado://local/manager", "sub", "/r", later3ID); ok || got.Short != "" {
		t.Fatalf("CompletedAfter(later3) = %q, %v; want no later completion", got.Short, ok)
	}
	if got, ok := recado.Completed(ctx, "recado://local/manager", "sub", "/r"); !ok || got.Short != later3Short {
		t.Fatalf("Completed = %q, %v; want %q, true", got.Short, ok, later3Short)
	}
	for _, query := range []string{msg1ID, other3ID, idPrefix + "A9BZ"} {
		if _, err := recado.ResolveCompletion(ctx, "recado://local/manager", "sub", "/r", query); !errors.Is(err, recado.ErrNoMatchingCompletion) {
			t.Fatalf("ResolveCompletion(%s) error = %v, want ErrNoMatchingCompletion", query, err)
		}
	}
	if _, err := recado.ResolveCompletion(ctx, "recado://local/manager", "sub", "/r", "BZ"); !errors.Is(err, recado.ErrAmbiguousCompletion) {
		t.Fatalf("ResolveCompletion(BZ) error = %v, want ErrAmbiguousCompletion", err)
	}
}

func TestResolveCompletionReadsUpstreamCallerMailbox(t *testing.T) {
	root := setRecadoStateDir(t)
	const id = "01J0000000000000000000A1BZ"
	appendTestMessage(t, root, "manager", id, "recado://local/sub", "complete", "/r")
	got, err := recado.ResolveCompletion(context.Background(), "recado+upstream://host/manager", "sub", "/r", "A1BZ")
	if err != nil || got != id {
		t.Fatalf("ResolveCompletion(upstream caller) = %q, %v; want %q, nil", got, err, id)
	}
}

func TestResolveCompletionRejectsUnparseableCaller(t *testing.T) {
	setRecadoStateDir(t)
	for _, caller := range []string{"recado://local", "recado+upstream://host", "not an address"} {
		if _, err := recado.ResolveCompletion(context.Background(), caller, "sub", "/r", "A1BZ"); err == nil {
			t.Errorf("ResolveCompletion(caller %q) succeeded; want parse error", caller)
		}
	}
}
