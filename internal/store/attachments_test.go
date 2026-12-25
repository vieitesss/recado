package store

import (
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/envelope"
)

func TestReconcileQueuedMatchesAttachmentsInRender(t *testing.T) {
	s, _ := open(t)
	env := message(ulidA, "see")
	env.Attachments = []envelope.Attachment{{Name: "note.txt", Path: "/tmp/note.txt"}}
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
	rendered := envelope.Render(claimed[0].Envelope, claimed[0].Short)
	if want := "see\nattached: /tmp/note.txt"; !strings.Contains(rendered, want) {
		t.Fatalf("rendered = %q, want attached line", rendered)
	}
	prompt := "A message arrived:\n" + rendered + "\nfooter"
	if err := s.ReconcileQueued("sub-1", prompt); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages("sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].State != StateRead {
		t.Fatalf("messages = %+v, want the attachment message read", msgs)
	}
}
