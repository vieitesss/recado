package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
)

func TestMailboxClaimsStoredOnce(t *testing.T) {
	s, root := open(t)
	for _, id := range []string{ulidA, ulidB, ulidC} {
		if err := appendTo(s, "sub-1", message(id, id)); err != nil {
			t.Fatal(err)
		}
	}

	claimed, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 3 {
		t.Fatalf("Mailbox = %d messages, want 3", len(claimed))
	}
	for i, want := range []string{ulidA, ulidB, ulidC} {
		if claimed[i].Envelope.ID != want || claimed[i].State != StateQueued {
			t.Errorf("claimed[%d] = %s %s, want %s %s", i, claimed[i].Envelope.ID, claimed[i].State, want, StateQueued)
		}
	}

	again, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("second claim = %d messages, want none: a message is delivered once", len(again))
	}

	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.State != StateQueued {
			t.Errorf("%s state = %q, want %q", m.Envelope.ID, m.State, StateQueued)
		}
	}
	requireMode(t, filepath.Join(root, "mail", "sub-1", "receipts.jsonl"), FileMode)

	receipts := readReceipts(t, s, "sub-1")
	if len(receipts) != 3 {
		t.Fatalf("receipts = %d lines, want 3", len(receipts))
	}
	for i, want := range []string{ulidA, ulidB, ulidC} {
		if receipts[i]["id"] != want || receipts[i]["state"] != string(StateQueued) || receipts[i]["claimed"] != true {
			t.Errorf("receipt %d = %v, want id %s state %s claimed", i, receipts[i], want, StateQueued)
		}
		if ts, ok := receipts[i]["ts"].(string); !ok {
			t.Errorf("receipt %d ts %v is not a string", i, receipts[i]["ts"])
		} else if _, err := envelope.ParseTime(ts); err != nil {
			t.Errorf("receipt %d ts %q: %v", i, ts, err)
		}
	}
}

func TestMailboxClaimsMatchingMessageAndRelease(t *testing.T) {
	s, _ := open(t)
	for _, id := range []string{ulidA, ulidB} {
		env := message(id, id)
		if id == ulidB {
			env.Meta["item"] = "selected"
		}
		if err := appendTo(s, "sub-1", env); err != nil {
			t.Fatal(err)
		}
	}

	opts := MailboxOptions{Meta: map[string]string{"item": "selected"}, StoredOnly: true, Claim: true}
	msgs, err := s.Mailbox("sub-1", opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].State != StateQueued || msgs[0].Envelope.ID != ulidB {
		t.Fatalf("Mailbox = %+v, want %s queued", msgs, ulidB)
	}
	if again, err := s.Mailbox("sub-1", opts); err != nil || len(again) != 0 {
		t.Fatalf("second claim = %+v, %v; want none, nil", again, err)
	}
	if _, err := s.Release("sub-1", "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T9"); !errors.Is(err, ErrUnknownID) {
		t.Fatalf("Release(unknown) = %v, want ErrUnknownID", err)
	}

	if _, err := s.Release("sub-1", ulidB); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 2 || claimed[0].Envelope.ID != ulidA || claimed[1].Envelope.ID != ulidB {
		t.Fatalf("after release claim = %+v, want both in append order", claimed)
	}
}

func TestMarkQueuedRead(t *testing.T) {
	s, _ := open(t)
	for _, id := range []string{ulidA, ulidB} {
		if err := appendTo(s, "sub-1", message(id, id)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkHandedOver("sub-1", []string{ulidA, ulidB}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkQueuedRead("sub-1"); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.State != StateRead {
			t.Errorf("%s state = %q, want %q", m.Envelope.ID, m.State, StateRead)
		}
	}
}

func TestMarkQueuedReadReturnsClaimedToStored(t *testing.T) {
	s, _ := open(t)
	for _, id := range []string{ulidA, ulidB} {
		if err := appendTo(s, "sub-1", message(id, id)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkQueuedRead("sub-1"); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.State != StateStored {
			t.Errorf("%s state = %q, want %q: a claim is not a handover", m.Envelope.ID, m.State, StateStored)
		}
	}
}

func TestReconcileQueuedReadsOnlyWhatThePromptCarries(t *testing.T) {
	s, _ := open(t)
	for _, id := range []string{ulidA, ulidB} {
		if err := appendTo(s, "sub-1", message(id, id)); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 2 {
		t.Fatalf("claimed = %d messages, want 2", len(claimed))
	}
	prompt := "Another session sent a message:\n" + envelope.Render(claimed[0].Envelope, claimed[0].Short) + "\nfooter"
	if err := s.ReconcileQueued("sub-1", prompt); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if msgs[0].State != StateRead || msgs[1].State != StateStored {
		t.Fatalf("states = %q, %q; want read then stored", msgs[0].State, msgs[1].State)
	}
	stored, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || stored[0].Envelope.ID != ulidB {
		t.Fatalf("stored after reconcile = %+v, want only %s", stored, ulidB)
	}
}

func TestReconcileQueuedMatchesLateNoteAcrossTime(t *testing.T) {
	base := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		delivered time.Time
		matched   time.Time
	}{
		{"rendered at 59 minutes, matched at 61", base.Add(59 * time.Minute), base.Add(61 * time.Minute)},
		{"rendered at 1 hour, matched at 2 hours", base.Add(time.Hour), base.Add(2 * time.Hour)},
		{"rendered at 61 minutes, matched at 2 hours", base.Add(61 * time.Minute), base.Add(2 * time.Hour)},
		{"rendered at 3 days, matched at 4 days", base.Add(3 * 24 * time.Hour), base.Add(4 * 24 * time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := open(t)
			env := message(ulidA, "hi")
			env.TS = base
			if err := appendTo(s, "sub-1", env); err != nil {
				t.Fatal(err)
			}
			claimed, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(claimed) != 1 {
				t.Fatalf("claimed = %d messages, want 1", len(claimed))
			}
			prompt := "turn:\n" + envelope.RenderAt(claimed[0].Envelope, claimed[0].Short, tc.delivered) + "\nend"
			if strings.Contains(prompt, envelope.RenderAt(claimed[0].Envelope, claimed[0].Short, tc.matched)) {
				t.Fatal("test premise: a plain re-render at match time is contained in the prompt")
			}
			if err := s.ReconcileQueued("sub-1", prompt); err != nil {
				t.Fatal(err)
			}
			msgs, err := s.Messages("sub-1")
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 || msgs[0].State != StateRead {
				t.Fatalf("messages = %+v, want the delivered message read", msgs)
			}
		})
	}
}

func TestReconcileQueuedReadsTwoMessagesWithTheSameStartWhenTheSecondIsLate(t *testing.T) {
	s, _ := open(t)
	base := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, env := range []envelope.Envelope{message(ulidA, "first"), message(ulidB, "second")} {
		env.TS = base
		if err := appendTo(s, "sub-1", env); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 2 {
		t.Fatalf("claimed = %d messages, want 2", len(claimed))
	}
	prompt := "turn:\n" +
		envelope.RenderAt(claimed[0].Envelope, claimed[0].Short, base.Add(59*time.Minute)) +
		"\n\n" +
		envelope.RenderAt(claimed[1].Envelope, claimed[1].Short, base.Add(2*time.Hour)) +
		"\nend"
	if err := s.ReconcileQueued("sub-1", prompt); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].State != StateRead || msgs[1].State != StateRead {
		t.Fatalf("messages = %+v, want both delivered messages read", msgs)
	}
}

func TestReconcileQueuedDoesNotReadAMessageQuotedInAnotherBody(t *testing.T) {
	s, _ := open(t)
	quoted := message(ulidA, "secret")
	holder := message(ulidB, "quote: [recado] from asker · message (id 5v6t7)")
	for _, env := range []envelope.Envelope{quoted, holder} {
		if err := appendTo(s, "sub-1", env); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 2 {
		t.Fatalf("claimed = %d messages, want 2", len(claimed))
	}
	prompt := "turn:\n" + envelope.RenderAt(claimed[1].Envelope, claimed[1].Short, time.Now()) + "\nend"
	if err := s.ReconcileQueued("sub-1", prompt); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if msgs[0].State != StateStored || msgs[1].State != StateRead {
		t.Fatalf("states = %q, %q; want the quoted message stored and the holder read", msgs[0].State, msgs[1].State)
	}
}

func TestMessagesCarryTheirMailboxShortID(t *testing.T) {
	s, _ := open(t)
	for _, id := range []string{ulidA, ulidB} {
		if err := appendTo(s, "sub-1", message(id, id)); err != nil {
			t.Fatal(err)
		}
	}
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].Short != "5v6t7" || msgs[1].Short != "4v6t7" {
		t.Fatalf("Messages = %+v, want each message to carry its own short id", msgs)
	}
}

func TestAppendRepairsATornTrailingInboxRecord(t *testing.T) {
	s, root := open(t)
	if err := appendTo(s, "sub-1", message(ulidA, "first")); err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(root, "mail", "sub-1", "inbox.jsonl")
	f, err := os.OpenFile(inbox, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"v":1,"id":"01JB`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if err := appendTo(s, "sub-1", message(ulidB, "second")); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatalf("a torn trailing record made the mailbox unreadable: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Envelope.Body != "first" || msgs[1].Envelope.Body != "second" {
		t.Fatalf("Messages = %+v, want first then second: the next append must not concatenate onto the torn line", msgs)
	}
}

func TestAppendReceiptRepairsATornTrailingRecord(t *testing.T) {
	s, root := open(t)
	if err := appendTo(s, "sub-1", message(ulidA, "first")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	receipts := filepath.Join(root, "mail", "sub-1", "receipts.jsonl")
	f, err := os.OpenFile(receipts, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"id":"01JB`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Release("sub-1", ulidA); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatalf("a torn receipt made the mailbox unreadable: %v", err)
	}
	if len(msgs) != 1 || msgs[0].State != StateStored {
		t.Fatalf("Messages = %+v, want the released message stored", msgs)
	}
}

func TestCurrentReleaseQueuedReceiptCountsAsHandedOver(t *testing.T) {
	s, _ := open(t)
	if err := appendTo(s, "sub-1", message(ulidA, "first")); err != nil {
		t.Fatal(err)
	}
	legacy := `{"id":"` + ulidA + `","state":"queued","ts":"2026-12-25T22:23:45.044Z"}` + "\n"
	if err := os.WriteFile(s.receiptsPath("sub-1"), []byte(legacy), FileMode); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].State != StateQueued || msgs[0].claimed {
		t.Fatalf("legacy queued receipt = %+v, want handed-over queued without claimed", msgs)
	}
	claimable, err := s.Mailbox("sub-1", MailboxOptions{ClaimableOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimable) != 0 {
		t.Fatalf("claimable = %+v, want none: a legacy queued receipt was already handed over", claimable)
	}
	if err := s.MarkQueuedRead("sub-1"); err != nil {
		t.Fatal(err)
	}
	msgs, err = s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].State != StateRead {
		t.Fatalf("after turn start = %+v, want legacy queued read", msgs)
	}
}

func TestClaimableOnlyIncludesClaimedButNotHandedOver(t *testing.T) {
	s, _ := open(t)
	for _, id := range []string{ulidA, ulidB} {
		if err := appendTo(s, "sub-1", message(id, id)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkHandedOver("sub-1", []string{ulidA}); err != nil {
		t.Fatal(err)
	}
	claimable, err := s.Mailbox("sub-1", MailboxOptions{ClaimableOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimable) != 1 || claimable[0].Envelope.ID != ulidB {
		t.Fatalf("claimable = %+v, want only the still-claimed message %s", claimable, ulidB)
	}
}

func TestFailedSettlementKeepsTheClaimForAnotherDelivery(t *testing.T) {
	s, _ := open(t)
	if err := appendTo(s, "sub-1", message(ulidA, "first")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	s.write = func(f *os.File, data []byte) (int, error) {
		return 0, errors.New("disk full")
	}
	if err := s.SettleClaim("sub-1", []string{ulidA}); err == nil {
		t.Fatal("SettleClaim succeeded with receipt writes failing")
	}
	s.write = nil
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].State != StateQueued || !msgs[0].claimed {
		t.Fatalf("after failed settlement = %+v, want still claimed queued", msgs)
	}
	claimable, err := s.Mailbox("sub-1", MailboxOptions{ClaimableOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimable) != 1 || claimable[0].Envelope.ID != ulidA {
		t.Fatalf("claimable after failed settlement = %+v, want %s: a repeat is not a loss", claimable, ulidA)
	}
	if err := s.SettleClaim("sub-1", []string{ulidA}); err != nil {
		t.Fatal(err)
	}
	claimable, err = s.Mailbox("sub-1", MailboxOptions{ClaimableOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimable) != 0 {
		t.Fatalf("claimable after settlement = %+v, want none", claimable)
	}
}

func TestMailboxHandOverClaimWritesPlainQueued(t *testing.T) {
	s, _ := open(t)
	if err := appendTo(s, "sub-1", message(ulidA, "inbox")); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true, HandOver: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].State != StateQueued || msgs[0].claimed {
		t.Fatalf("handover claim = %+v, want plain queued", msgs)
	}
	receipts := readReceipts(t, s, "sub-1")
	if len(receipts) != 1 || receipts[0]["state"] != string(StateQueued) {
		t.Fatalf("receipts = %+v, want one queued receipt", receipts)
	}
	if _, ok := receipts[0]["claimed"]; ok {
		t.Fatalf("handover receipt = %+v, want no claimed field", receipts[0])
	}
	claimable, err := s.Mailbox("sub-1", MailboxOptions{ClaimableOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimable) != 0 {
		t.Fatalf("claimable = %+v, want none after handover claim", claimable)
	}
	if err := s.MarkQueuedRead("sub-1"); err != nil {
		t.Fatal(err)
	}
	msgs, err = s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].State != StateRead {
		t.Fatalf("after turn start = %+v, want read", msgs)
	}
}

func TestMarkReadFailureKeepsClaimForLaterTurn(t *testing.T) {
	s, _ := open(t)
	if err := appendTo(s, "sub-1", message(ulidA, "held")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	s.write = func(f *os.File, data []byte) (int, error) {
		return 0, errors.New("disk full")
	}
	if err := s.MarkRead("sub-1", []string{ulidA}); err == nil {
		t.Fatal("MarkRead succeeded with receipt writes failing")
	}
	s.write = nil
	claimable, err := s.Mailbox("sub-1", MailboxOptions{ClaimableOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimable) != 1 || claimable[0].Envelope.ID != ulidA {
		t.Fatalf("claimable after failed held read = %+v, want %s", claimable, ulidA)
	}
	if err := s.MarkQueuedRead("sub-1"); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].State != StateStored {
		t.Fatalf("after turn start = %+v, want stored for a later turn", msgs)
	}
}

func failAfterFileWrites(t *testing.T, s *Store, n int) (restore func()) {
	t.Helper()
	written := 0
	errDiskFull := errors.New("disk full")
	s.write = func(f *os.File, data []byte) (int, error) {
		if filepath.Base(f.Name()) != "receipts.jsonl" {
			return f.Write(data)
		}
		room := n - written
		if room <= 0 {
			return 0, errDiskFull
		}
		short := len(data) > room
		if short {
			data = data[:room]
		}
		m, err := f.Write(data)
		written += m
		if err != nil {
			return m, err
		}
		if short {
			return m, errDiskFull
		}
		return m, nil
	}
	restore = func() { s.write = nil }
	t.Cleanup(restore)
	return restore
}

func readReceipts(t *testing.T, s *Store, id string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(s.receiptsPath(id))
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

// An id that has gone from the mailbox must not keep the others queued: the next
// turn start would record them read, though they were never delivered.
func TestReleaseMovesEveryMessageItFinds(t *testing.T) {
	s, _ := open(t)
	for _, id := range []string{ulidA, ulidB} {
		if err := appendTo(s, "sub-1", message(id, id)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Mailbox("sub-1", MailboxOptions{StoredOnly: true, Claim: true}); err != nil {
		t.Fatal(err)
	}
	writes := 0
	s.write = func(f *os.File, data []byte) (int, error) {
		writes++
		return f.Write(data)
	}

	if _, err := s.Release("sub-1", ulidA, "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T9", ulidB); !errors.Is(err, ErrUnknownID) {
		t.Errorf("Release = %v, want ErrUnknownID", err)
	}

	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range msgs {
		if msg.State != StateStored {
			t.Errorf("%s state = %q, want %q", msg.Envelope.ID, msg.State, StateStored)
		}
	}
	if writes != 1 {
		t.Errorf("receipt writes = %d, want 1", writes)
	}
}
