package deliver

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

func workerReceipts(t *testing.T, f *fixture) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.st.Root(), "mail", "worker", "receipts.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("receipt line %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

func TestAcceptedPushSettlementFailureStillPushesTheRest(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	h := &gatedHarness{
		Fake:    harness.Fake{Dir: t.TempDir()},
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	f := &fixture{svc: &Service{Store: st, Harnesses: harness.Set{h}}, st: st}
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	if _, err := st.Append("worker", f.env(t, "asker", "worker", envelope.KindMessage, "backlog", nil), false); err != nil {
		t.Fatal(err)
	}
	receipts := filepath.Join(st.Root(), "mail", "worker", "receipts.jsonl")
	saved := receipts + ".saved"
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		_ = os.RemoveAll(receipts)
		_ = os.Rename(saved, receipts)
	}
	defer restore()

	type delivered struct {
		res Result
		err error
	}
	done := make(chan delivered, 1)
	go func() {
		res, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "wake", nil), nil)
		done <- delivered{res, err}
	}()
	select {
	case <-h.started:
	case <-time.After(30 * time.Second):
		t.Fatal("push did not start")
	}
	if err := os.Rename(receipts, saved); err != nil {
		close(h.release)
		t.Fatal(err)
	}
	if err := os.Mkdir(receipts, 0o700); err != nil {
		close(h.release)
		t.Fatal(err)
	}
	close(h.release)
	got := <-done
	restore()
	if got.err != nil {
		t.Fatalf("deliver = %v, want success even when settlement cannot be written", got.err)
	}
	if !got.res.Pushed || got.res.Message.State != store.StateQueued {
		t.Fatalf("deliver result = %+v, want pushed and queued", got.res)
	}
	texts, err := h.Fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 2 || !strings.Contains(texts[0], "backlog") || !strings.Contains(texts[1], "wake") {
		t.Fatalf("pushes = %q, want backlog and wake in order", texts)
	}
}

func TestHeldTurnEndWritesReadInOneStep(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	env := f.env(t, "asker", "worker", envelope.KindMessage, "held", nil)
	if _, err := f.svc.Send(env, nil); err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.DefaultHook(harness.HookRequest{Event: "turn-end", Hold: true})
	var out bytes.Buffer
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	receipts := workerReceipts(t, f)
	if len(receipts) != 2 {
		t.Fatalf("receipts = %+v, want the claim then read only", receipts)
	}
	if receipts[0]["state"] != string(store.StateQueued) || receipts[0]["claimed"] != true {
		t.Fatalf("claim receipt = %+v, want queued claimed", receipts[0])
	}
	if receipts[1]["state"] != string(store.StateRead) {
		t.Fatalf("handover receipt = %+v, want read", receipts[1])
	}
	if _, ok := receipts[1]["claimed"]; ok {
		t.Fatalf("handover receipt = %+v, want no claimed field", receipts[1])
	}
}

func TestAcceptedPushSettlesToPlainQueued(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	res, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "handed", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pushed || res.Message.State != store.StateQueued {
		t.Fatalf("deliver = %+v, want pushed and queued", res)
	}
	receipts := workerReceipts(t, f)
	if len(receipts) != 2 {
		t.Fatalf("receipts = %+v, want the claim then its settlement", receipts)
	}
	if receipts[0]["state"] != string(store.StateQueued) || receipts[0]["claimed"] != true {
		t.Fatalf("claim receipt = %+v, want queued claimed", receipts[0])
	}
	if receipts[1]["state"] != string(store.StateQueued) {
		t.Fatalf("settlement receipt = %+v, want queued", receipts[1])
	}
	if _, ok := receipts[1]["claimed"]; ok {
		t.Fatalf("settlement receipt = %+v, want no claimed field", receipts[1])
	}
}

func TestTurnStartReadsHandedOnlyAndDrainRetriesClaimed(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	handed := f.env(t, "asker", "worker", envelope.KindMessage, "handed", nil)
	claimed := f.env(t, "asker", "worker", envelope.KindMessage, "claimed", nil)
	for _, env := range []envelope.Envelope{handed, claimed} {
		if _, err := f.st.Append("worker", env, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.st.Mailbox("worker", store.MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.MarkHandedOver("worker", []string{handed.ID}); err != nil {
		t.Fatal(err)
	}

	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	if err := f.svc.Hook(agent, harness.HookPlan{Event: "turn-start"}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if got := f.state(t, "worker", handed.ID); got != store.StateRead {
		t.Errorf("handed message after turn start = %q, want %q", got, store.StateRead)
	}
	if got := f.state(t, "worker", claimed.ID); got != store.StateStored {
		t.Errorf("claimed-only message after turn start = %q, want %q", got, store.StateStored)
	}

	if err := f.svc.Hook(agent, harness.HookPlan{Event: "turn-end"}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	texts, err := f.fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 1 || !strings.Contains(texts[0], "claimed") {
		t.Fatalf("later drain pushed %q, want only the claimed-only message", texts)
	}
}

func TestDrainPicksUpClaimLeftByDeadRecado(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	env := f.env(t, "asker", "worker", envelope.KindMessage, "orphaned claim", nil)
	if _, err := f.st.Append("worker", env, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Mailbox("worker", store.MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	if err := f.svc.Hook(agent, harness.HookPlan{Event: "turn-end"}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	texts, err := f.fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 1 || !strings.Contains(texts[0], "orphaned claim") {
		t.Fatalf("drain pushed %q, want the claim left by the dead process", texts)
	}
	if got := f.state(t, "worker", env.ID); got != store.StateQueued {
		t.Fatalf("state after retried push = %q, want %q", got, store.StateQueued)
	}
	if err := f.svc.Hook(agent, harness.HookPlan{Event: "turn-end"}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	texts, err = f.fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 1 {
		t.Fatalf("another drain pushed %q, want the handed-over message left alone", texts)
	}
}

func TestHeldTurnEndPicksUpClaimLeftByDeadRecado(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	env := f.env(t, "asker", "worker", envelope.KindMessage, "orphaned claim", nil)
	if _, err := f.st.Append("worker", env, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Mailbox("worker", store.MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.DefaultHook(harness.HookRequest{Event: "turn-end", Hold: true})
	var out bytes.Buffer
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "orphaned claim") {
		t.Fatalf("hold output = %q, want the orphaned claim", out.String())
	}
	if got := f.state(t, "worker", env.ID); got != store.StateRead {
		t.Fatalf("state after held handover = %q, want %q", got, store.StateRead)
	}
	if pushes, err := f.fake.Pushes(); err != nil || len(pushes) != 0 {
		t.Fatalf("pushes = %+v, %v; want none", pushes, err)
	}
}

func TestTurnStartWaitsForInFlightDrain(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	h := &gatedHarness{
		Fake:    harness.Fake{Dir: t.TempDir()},
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	f := &fixture{svc: &Service{Store: st, Harnesses: harness.Set{h}}, st: st}
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	if _, err := st.Append("worker", f.env(t, "asker", "worker", envelope.KindMessage, "in flight", nil), false); err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	drainDone := make(chan error, 1)
	go func() {
		drainDone <- f.svc.Hook(agent, harness.HookPlan{Event: "turn-end"}, io.Discard, false, writeStored)
	}()
	select {
	case <-h.started:
	case <-time.After(30 * time.Second):
		t.Fatal("drain did not reach Push")
	}

	turnDone := make(chan error, 1)
	go func() {
		turnDone <- f.svc.Hook(agent, harness.HookPlan{Event: "turn-start"}, io.Discard, false, writeStored)
	}()
	select {
	case err := <-turnDone:
		close(h.release)
		<-drainDone
		t.Fatalf("turn start completed while drain held the delivery lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(h.release)
	if err := <-drainDone; err != nil {
		t.Fatal(err)
	}
	if err := <-turnDone; err != nil {
		t.Fatal(err)
	}
	if pushes, err := h.Fake.Pushes(); err != nil || len(pushes) != 1 {
		t.Fatalf("pushes = %+v, %v; want the message handed over once", pushes, err)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

type blockingHookWriter struct {
	started chan struct{}
	release chan struct{}
	err     error
	once    sync.Once
}

func (w *blockingHookWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	if w.err != nil {
		return 0, w.err
	}
	return len(p), nil
}

func TestTurnStartDuringHookOutputNeverLosesAMessage(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	env := f.env(t, "asker", "worker", envelope.KindMessage, "during output", nil)
	if res, err := f.svc.Send(env, nil); err != nil {
		t.Fatal(err)
	} else if res.Pushed {
		t.Fatal("deliver pushed while the worker was busy")
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.DefaultHook(harness.HookRequest{Event: "turn-end", Hold: true})
	outputErr := errors.New("stdout closed")
	w := &blockingHookWriter{
		started: make(chan struct{}),
		release: make(chan struct{}),
		err:     outputErr,
	}
	hookDone := make(chan error, 1)
	go func() {
		hookDone <- f.svc.Hook(agent, plan, w, false, writeStored)
	}()
	select {
	case <-w.started:
	case <-time.After(30 * time.Second):
		t.Fatal("hold did not start writing its response")
	}

	turnDone := make(chan error, 1)
	go func() {
		turnDone <- f.svc.Hook(agent, harness.HookPlan{Event: "turn-start"}, io.Discard, false, writeStored)
	}()
	select {
	case err := <-turnDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("turn start waited for the hook response output")
	}
	if got := f.state(t, "worker", env.ID); got != store.StateStored {
		t.Fatalf("claimed-only message during output = %q, want %q", got, store.StateStored)
	}
	close(w.release)
	if err := <-hookDone; !errors.Is(err, outputErr) {
		t.Fatalf("failed hold = %v, want %v", err, outputErr)
	}
	if got := f.state(t, "worker", env.ID); got != store.StateStored {
		t.Fatalf("state after failed output = %q, want %q: a claim is not a handover", got, store.StateStored)
	}

	if err := f.svc.Hook(agent, harness.HookPlan{Event: "turn-end"}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	texts, err := f.fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 1 || !strings.Contains(texts[0], "during output") {
		t.Fatalf("later drain pushed %q, want the message the failed output did not hand over", texts)
	}
}

func TestTurnStartDuringHookOutputSuccessAllowsARareRepeat(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	env := f.env(t, "asker", "worker", envelope.KindMessage, "during output", nil)
	if _, err := f.svc.Send(env, nil); err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.DefaultHook(harness.HookRequest{Event: "turn-end", Hold: true})
	w := &blockingHookWriter{started: make(chan struct{}), release: make(chan struct{})}
	hookDone := make(chan error, 1)
	go func() {
		hookDone <- f.svc.Hook(agent, plan, w, false, writeStored)
	}()
	select {
	case <-w.started:
	case <-time.After(30 * time.Second):
		t.Fatal("hold did not start writing its response")
	}
	turnDone := make(chan error, 1)
	go func() {
		turnDone <- f.svc.Hook(agent, harness.HookPlan{Event: "turn-start"}, io.Discard, false, writeStored)
	}()
	select {
	case err := <-turnDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("turn start waited for the hook response output")
	}
	close(w.release)
	if err := <-hookDone; err != nil {
		t.Fatal(err)
	}
	if got := f.state(t, "worker", env.ID); got != store.StateStored {
		t.Fatalf("state after successful held output = %q, want %q: turn start had already returned the claim to stored", got, store.StateStored)
	}
	if pushes, err := f.fake.Pushes(); err != nil || len(pushes) != 0 {
		t.Fatalf("pushes = %+v, %v; want none before the next drain", pushes, err)
	}
	if err := f.svc.Hook(agent, harness.HookPlan{Event: "turn-end"}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	texts, err := f.fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 1 || !strings.Contains(texts[0], "during output") {
		t.Fatalf("later drain pushed %q, want the rare repeat of the message", texts)
	}
}

func TestHeldTurnEndReceiptFailureLeavesMessageForLaterTurn(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	env := f.env(t, "asker", "worker", envelope.KindMessage, "later turn", nil)
	if _, err := f.svc.Send(env, nil); err != nil {
		t.Fatal(err)
	}
	receipts := filepath.Join(f.st.Root(), "mail", "worker", "receipts.jsonl")
	saved := receipts + ".saved"
	var out bytes.Buffer
	write := writerFunc(func(p []byte) (int, error) {
		out.Write(p)
		if err := os.Rename(receipts, saved); err != nil {
			return 0, err
		}
		if err := os.Mkdir(receipts, 0o700); err != nil {
			return 0, err
		}
		return len(p), nil
	})
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.DefaultHook(harness.HookRequest{Event: "turn-end", Hold: true})
	err := f.svc.Hook(agent, plan, write, false, writeStored)
	if rmErr := os.RemoveAll(receipts); rmErr != nil {
		t.Fatal(rmErr)
	}
	if rnErr := os.Rename(saved, receipts); rnErr != nil {
		t.Fatal(rnErr)
	}
	if err == nil {
		t.Fatal("hold succeeded with receipts unwritable after the response")
	}
	if out.Len() == 0 {
		t.Fatal("hold wrote no response before the receipt failed")
	}
	claimable, err := f.st.Mailbox("worker", store.MailboxOptions{ClaimableOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimable) != 1 || claimable[0].Envelope.ID != env.ID {
		t.Fatalf("claimable after failed held read = %+v, want the message still claimed", claimable)
	}
	if err := f.svc.Hook(agent, harness.HookPlan{Event: "turn-start"}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if got := f.state(t, "worker", env.ID); got != store.StateStored {
		t.Fatalf("state after turn start = %q, want %q", got, store.StateStored)
	}
	if err := f.svc.Hook(agent, harness.HookPlan{Event: "turn-end"}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	texts, err := f.fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 1 || !strings.Contains(texts[0], "later turn") {
		t.Fatalf("later turn pushed %q, want the message whose held read failed", texts)
	}
}

func TestHeldTurnEndWithNullStdoutKeepsMessagesStored(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	env := f.env(t, "asker", "worker", envelope.KindMessage, "kept", nil)
	if _, err := f.svc.Send(env, nil); err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.DefaultHook(harness.HookRequest{Event: "turn-end", Hold: true})
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = f.svc.Hook(agent, plan, null, false, writeStored)
	if closeErr := null.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err == nil || !strings.Contains(err.Error(), "null device") {
		t.Fatalf("hold to %s = %v, want null device output failure", os.DevNull, err)
	}
	if got := f.state(t, "worker", env.ID); got != store.StateStored {
		t.Fatalf("state after null stdout = %q, want %q", got, store.StateStored)
	}
	var out bytes.Buffer
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "kept") {
		t.Fatalf("retry output = %q, want the message", out.String())
	}
	if got := f.state(t, "worker", env.ID); got != store.StateRead {
		t.Fatalf("state after retry = %q, want %q", got, store.StateRead)
	}
}
