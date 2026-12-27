package deliver

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

func registerNamed(t *testing.T, f *fixture, id, name, cwd string, pid int) {
	t.Helper()
	if err := f.st.Register(store.Agent{
		ID:      id,
		Harness: "fake",
		Name:    name,
		CWD:     cwd,
		PID:     pid,
		Started: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func upstream(t *testing.T, machine, agent string) addr.Address {
	t.Helper()
	a, err := addr.Parse("recado+upstream://" + machine + "/" + agent)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAcceptTrustsDeliverSenderAndRecipientAsAddressed(t *testing.T) {
	f := setup(t, false)
	registerNamed(t, f, "sub-4123", "sb", "/work/sb", os.Getpid())
	from, err := addr.Parse("recado://elsewhere/manager")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(from, addr.Local("sb"), envelope.KindMessage, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	ans := f.svc.Accept(env, UnknownMachine, Route{})
	if ans.Outcome != Accepted || ans.Err != nil {
		t.Fatalf("Accept = %+v, want accepted", ans)
	}
	msg, err := f.st.Resolve("sub-4123", env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Envelope.From != from {
		t.Errorf("stored sender = %s, want %s trusted as given", msg.Envelope.From, from)
	}
	if msg.Envelope.To != addr.Local("sub-4123") {
		t.Errorf("stored recipient = %s, want resolved local ID", msg.Envelope.To)
	}
}

func TestAcceptRelayChecksAndRewritesTheRoute(t *testing.T) {
	t.Run("refuses a sender that is not local", func(t *testing.T) {
		f := setup(t, false)
		f.register(t, "worker", deadPID, "")
		env, err := envelope.New(upstream(t, "host", "manager"), upstream(t, "host", "worker"), envelope.KindMessage, "hi", nil)
		if err != nil {
			t.Fatal(err)
		}
		ans := f.svc.Accept(env, "rpi", Route{AcceptedUpstream: []string{"host"}})
		if ans.Outcome != Refused || ans.Refusal != RefusedRoute || !strings.Contains(ans.Reason, "invalid remote sender") {
			t.Fatalf("Accept = %+v, want route refusal for sender", ans)
		}
		if _, err := f.st.Resolve("worker", env.ID); !errors.Is(err, store.ErrUnknownID) {
			t.Fatalf("refused sender stored a message: %v", err)
		}
	})
	t.Run("refuses a recipient on another machine", func(t *testing.T) {
		f := setup(t, false)
		env, err := envelope.New(addr.Local("asker"), upstream(t, "other", "worker"), envelope.KindMessage, "hi", nil)
		if err != nil {
			t.Fatal(err)
		}
		ans := f.svc.Accept(env, "rpi", Route{AcceptedUpstream: []string{"host"}})
		if ans.Outcome != Refused || ans.Refusal != RefusedRoute || !strings.Contains(ans.Reason, "invalid upstream recipient") {
			t.Fatalf("Accept = %+v, want route refusal for recipient", ans)
		}
	})
	t.Run("rewrites sender and recipient to this machine", func(t *testing.T) {
		f := setup(t, false)
		registerNamed(t, f, "sub-4123", "sb", "/work/sb", os.Getpid())
		env, err := envelope.New(addr.Local("asker"), upstream(t, "host", "sb"), envelope.KindMessage, "hi", nil)
		if err != nil {
			t.Fatal(err)
		}
		ans := f.svc.Accept(env, "rpi", Route{AcceptedUpstream: []string{"host"}})
		if ans.Outcome != Accepted || ans.Err != nil {
			t.Fatalf("Accept = %+v, want accepted", ans)
		}
		msg, err := f.st.Resolve("sub-4123", env.ID)
		if err != nil {
			t.Fatal(err)
		}
		wantFrom := addr.Address{Machine: "rpi", Agent: "asker"}
		if msg.Envelope.From != wantFrom {
			t.Errorf("stored sender = %s, want %s", msg.Envelope.From, wantFrom)
		}
		if msg.Envelope.To != addr.Local("sub-4123") {
			t.Errorf("stored recipient = %s, want local sub-4123", msg.Envelope.To)
		}
	})
}

func TestAcceptHandlesBadAttachmentsByRoute(t *testing.T) {
	t.Run("deliver refuses", func(t *testing.T) {
		f := setup(t, false)
		registerNamed(t, f, "worker", "", "/work/private-worker", deadPID)
		env := f.env(t, "asker", "worker", envelope.KindMessage, "bad", nil)
		env.Attachments = []envelope.Attachment{{Name: "../escape", Data: []byte("x")}}
		ans := f.svc.Accept(env, UnknownMachine, Route{})
		if ans.Outcome != Refused || ans.Refusal != RefusedAttachment || ans.Err == nil {
			t.Fatalf("Accept = %+v, want attachment refusal", ans)
		}
		if !strings.Contains(ans.Reason, "path separator") {
			t.Fatalf("reason = %q, want path separator", ans.Reason)
		}
		if strings.Contains(ans.Reason, f.st.Root()) || strings.Contains(ans.Reason, "/work/private-worker") {
			t.Fatalf("refusal leaks local state: %q", ans.Reason)
		}
		if _, err := f.st.Resolve("worker", env.ID); !errors.Is(err, store.ErrUnknownID) {
			t.Fatalf("refused attachment stored a message: %v", err)
		}
	})
	t.Run("relay drops and notes them", func(t *testing.T) {
		f := setup(t, false)
		f.register(t, "worker", deadPID, "")
		env, err := envelope.New(addr.Local("asker"), upstream(t, "host", "worker"), envelope.KindMessage, "bad", nil)
		if err != nil {
			t.Fatal(err)
		}
		env.Attachments = []envelope.Attachment{{Name: "../escape", Data: []byte("x")}}
		route := Route{AcceptedUpstream: []string{"host"}, NoteBadAttachments: true}
		ans := f.svc.Accept(env, "rpi", route)
		if ans.Outcome != Accepted || ans.Err != nil {
			t.Fatalf("Accept = %+v, want accepted", ans)
		}
		msg, err := f.st.Resolve("worker", env.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(msg.Envelope.Attachments) != 0 {
			t.Fatalf("stored attachments = %+v, want none", msg.Envelope.Attachments)
		}
		for _, want := range []string{"bad", "attachments rejected", "path separator"} {
			if !strings.Contains(msg.Envelope.Body, want) {
				t.Errorf("body = %q, want %q", msg.Envelope.Body, want)
			}
		}
	})
	t.Run("relay hands the cleaned envelope to a refusal", func(t *testing.T) {
		f := setup(t, false)
		env, err := envelope.New(addr.Local("asker"), upstream(t, "host", "ghost"), envelope.KindMessage, "bad", nil)
		if err != nil {
			t.Fatal(err)
		}
		env.Attachments = []envelope.Attachment{{Name: "../escape", Data: []byte("x")}}
		route := Route{AcceptedUpstream: []string{"host"}, NoteBadAttachments: true}
		ans := f.svc.Accept(env, "rpi", route)
		if ans.Outcome != Refused || ans.Refusal != RefusedRecipient {
			t.Fatalf("Accept = %+v, want recipient refusal", ans)
		}
		if len(ans.Envelope.Attachments) != 0 || !strings.Contains(ans.Envelope.Body, "attachments rejected") {
			t.Fatalf("refusal envelope = %+v, want bad attachments dropped and noted", ans.Envelope)
		}
	})
}

func TestAcceptFindsRepeatsForEachRoute(t *testing.T) {
	t.Run("deliver in the recipient's mailbox", func(t *testing.T) {
		f := setup(t, false)
		registerNamed(t, f, "worker", "", "/work/worker", deadPID)
		env := f.env(t, "asker", "worker", envelope.KindMessage, "once", nil)
		if ans := f.svc.Accept(env, UnknownMachine, Route{}); ans.Outcome != Accepted {
			t.Fatalf("first Accept = %+v, want accepted", ans)
		}
		ans := f.svc.Accept(env, UnknownMachine, Route{})
		if ans.Outcome != AlreadyHad || ans.Err != nil {
			t.Fatalf("repeat Accept = %+v, want already had", ans)
		}
		if ans.File != f.st.MailboxPath("worker") {
			t.Errorf("repeat file = %q, want %q", ans.File, f.st.MailboxPath("worker"))
		}
		if ans.Result.Message.Envelope.ID != env.ID || ans.Result.Message.Short == "" {
			t.Errorf("repeat result = %+v, want the stored message", ans.Result)
		}
		msgs, err := f.st.Messages("worker")
		if err != nil || len(msgs) != 1 {
			t.Fatalf("messages = %+v, err = %v; want one", msgs, err)
		}
	})
	t.Run("relay in any mailbox before resolving", func(t *testing.T) {
		f := setup(t, false)
		registerNamed(t, f, "other", "", "/work/other", deadPID)
		first := f.env(t, "asker", "other", envelope.KindMessage, "already elsewhere", nil)
		if ans := f.svc.Accept(first, UnknownMachine, Route{}); ans.Outcome != Accepted {
			t.Fatalf("seed Accept = %+v, want accepted", ans)
		}
		env := f.env(t, "asker", "ghost", envelope.KindMessage, "already elsewhere", nil)
		env.ID = first.ID
		env.To = upstream(t, "host", "ghost")
		route := Route{AcceptedUpstream: []string{"host"}, AlreadyDealt: func(id string) (string, error) {
			ids, err := f.st.MessageIDs(func(error) {})
			if err != nil {
				return "", err
			}
			return ids[id], nil
		}}
		ans := f.svc.Accept(env, "rpi", route)
		if ans.Outcome != AlreadyHad || ans.File != f.st.MailboxPath("other") {
			t.Fatalf("Accept = %+v, want already had in other's mailbox", ans)
		}
	})
	t.Run("relay in undeliverable records before resolving", func(t *testing.T) {
		f := setup(t, false)
		env := f.env(t, "asker", "ghost", envelope.KindMessage, "recorded", nil)
		records := filepath.Join(t.TempDir(), "rpi.undeliverable")
		if err := os.WriteFile(records, []byte("{\"envelope\":{\"id\":\""+env.ID+"\"}}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env.To = upstream(t, "host", "ghost")
		route := Route{AcceptedUpstream: []string{"host"}, AlreadyDealt: func(id string) (string, error) {
			ids, err := f.st.MessageIDs(func(error) {})
			if err != nil {
				return "", err
			}
			if file := ids[id]; file != "" {
				return file, nil
			}
			data, err := os.ReadFile(records)
			if err != nil {
				return "", err
			}
			if strings.Contains(string(data), id) {
				return records, nil
			}
			return "", nil
		}}
		ans := f.svc.Accept(env, "rpi", route)
		if ans.Outcome != AlreadyHad || ans.File != records {
			t.Fatalf("Accept = %+v, want already had in undeliverable records", ans)
		}
	})
}

func corruptReceipts(t *testing.T, f *fixture, id string) {
	t.Helper()
	dir := filepath.Dir(f.st.MailboxPath(id))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "receipts.jsonl"), []byte("{bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAcceptReportsAnErrorAfterStoring(t *testing.T) {
	t.Run("deliver from the message id", func(t *testing.T) {
		f := setup(t, false)
		f.register(t, "worker", deadPID, "")
		corruptReceipts(t, f, "worker")
		env := f.env(t, "asker", "worker", envelope.KindMessage, "stored despite", nil)
		ans := f.svc.Accept(env, UnknownMachine, Route{})
		if ans.Outcome != TryLater || ans.Err == nil || !ans.Stored {
			t.Fatalf("Accept = %+v, want try later with stored message", ans)
		}
		if ans.Result.Message.Envelope.ID != env.ID {
			t.Errorf("stored id = %q, want %q", ans.Result.Message.Envelope.ID, env.ID)
		}
		if !f.st.MailboxHolds("worker", env.ID) {
			t.Fatal("failed delivery did not leave the message in the mailbox")
		}
	})
	t.Run("relay asks the store", func(t *testing.T) {
		f := setup(t, false)
		f.register(t, "worker", deadPID, "")
		corruptReceipts(t, f, "worker")
		env := f.env(t, "asker", "worker", envelope.KindMessage, "stored despite", nil)
		env.To = upstream(t, "host", "worker")
		var askedAgent, askedID string
		route := Route{
			AcceptedUpstream: []string{"host"},
			Stored: func(agentID, msgID string) bool {
				askedAgent, askedID = agentID, msgID
				return f.st.MailboxHolds(agentID, msgID)
			},
		}
		ans := f.svc.Accept(env, "rpi", route)
		if ans.Outcome != TryLater || ans.Err == nil || !ans.Stored || ans.Agent != "worker" {
			t.Fatalf("Accept = %+v, want try later with stored message", ans)
		}
		if askedAgent != "worker" || askedID != env.ID {
			t.Errorf("asked Stored(%q, %q), want worker and %s", askedAgent, askedID, env.ID)
		}
	})
	t.Run("already dealt error", func(t *testing.T) {
		f := setup(t, false)
		env := f.env(t, "asker", "worker", envelope.KindMessage, "hi", nil)
		boom := errors.New("cannot read records")
		route := Route{AlreadyDealt: func(string) (string, error) { return "", boom }}
		ans := f.svc.Accept(env, "rpi", route)
		if ans.Outcome != TryLater || !errors.Is(ans.Err, boom) {
			t.Fatalf("Accept = %+v, want try later with the lookup error", ans)
		}
	})
}

func TestAcceptRefusalsKeepLocalStateOutOfTheReason(t *testing.T) {
	t.Run("unknown", func(t *testing.T) {
		f := setup(t, false)
		env := f.env(t, "asker", "ghost", envelope.KindMessage, "hi", nil)
		ans := f.svc.Accept(env, UnknownMachine, Route{})
		if ans.Outcome != Refused || ans.Refusal != RefusedRecipient || ans.Err == nil {
			t.Fatalf("Accept = %+v, want recipient refusal", ans)
		}
		if ans.Reason != "unknown agent: ghost" || strings.Contains(ans.Reason, f.st.Root()) {
			t.Fatalf("reason = %q, want the raw unknown for this query only", ans.Reason)
		}
	})
	t.Run("ambiguous", func(t *testing.T) {
		f := setup(t, false)
		registerNamed(t, f, "sub-1111", "shared", "/work/secret-alpha", os.Getpid())
		registerNamed(t, f, "sub-2222", "shared", "/work/secret-beta", os.Getpid())
		env := f.env(t, "asker", "shared", envelope.KindMessage, "hi", nil)
		env.To = upstream(t, "host", "shared")
		ans := f.svc.Accept(env, "rpi", Route{AcceptedUpstream: []string{"host"}})
		if ans.Outcome != Refused || ans.Refusal != RefusedRecipient {
			t.Fatalf("Accept = %+v, want recipient refusal", ans)
		}
		if !strings.Contains(ans.Err.Error(), "/work/secret-alpha") {
			t.Fatalf("raw cause = %q, want the local directories kept for the record", ans.Err)
		}
		if !strings.Contains(ans.Reason, "matches more than one agent") {
			t.Fatalf("safe reason = %q, want ambiguity explanation", ans.Reason)
		}
		for _, private := range []string{f.st.Root(), "/work/secret-alpha", "/work/secret-beta", "sub-1111", "sub-2222"} {
			if strings.Contains(ans.Reason, private) {
				t.Errorf("safe reason %q reveals %q", ans.Reason, private)
			}
		}
	})
	t.Run("damaged", func(t *testing.T) {
		f := setup(t, false)
		registerNamed(t, f, "other", "", "/work/other", deadPID)
		broken := filepath.Join(f.st.Root(), "agents", "broken-77.json")
		if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		env := f.env(t, "asker", "broken-77", envelope.KindMessage, "hi", nil)
		env.To = upstream(t, "host", "broken-77")
		ans := f.svc.Accept(env, "rpi", Route{AcceptedUpstream: []string{"host"}})
		if ans.Outcome != Refused || ans.Refusal != RefusedRecipient {
			t.Fatalf("Accept = %+v, want recipient refusal", ans)
		}
		if !strings.Contains(ans.Err.Error(), "broken-77.json") {
			t.Fatalf("raw cause = %q, want the local file kept for the record", ans.Err)
		}
		want := `the registry entry for agent "broken-77" is damaged`
		if ans.Reason != want {
			t.Fatalf("safe reason = %q, want %q", ans.Reason, want)
		}
		for _, private := range []string{f.st.Root(), "agents/", "broken-77.json", "/work/other"} {
			if strings.Contains(ans.Reason, private) {
				t.Errorf("safe reason %q reveals %q", ans.Reason, private)
			}
		}
	})
	t.Run("deliver keeps the raw refusal", func(t *testing.T) {
		f := setup(t, false)
		registerNamed(t, f, "sub-1111", "shared", "/work/secret-alpha", os.Getpid())
		registerNamed(t, f, "sub-2222", "shared", "/work/secret-beta", os.Getpid())
		env := f.env(t, "asker", "shared", envelope.KindMessage, "hi", nil)
		ans := f.svc.Accept(env, UnknownMachine, Route{})
		if ans.Outcome != Refused || ans.Refusal != RefusedRecipient {
			t.Fatalf("Accept = %+v, want recipient refusal", ans)
		}
		if !strings.Contains(ans.Err.Error(), "/work/secret-alpha") {
			t.Fatalf("deliver raw error = %q, want directories as before", ans.Err)
		}
	})
}
