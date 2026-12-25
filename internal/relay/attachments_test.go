package relay

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

func appendPulledEnvelope(t *testing.T, st *store.Store, agent, body string, attachments []envelope.Attachment) envelope.Envelope {
	t.Helper()
	to, err := addr.Parse("recado+upstream://host/" + agent)
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("worker"), to, envelope.KindMessage, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	env.Attachments = attachments
	if err := st.AppendOutbox(env); err != nil {
		t.Fatal(err)
	}
	return env
}

func appendPulledReply(t *testing.T, st *store.Store, first envelope.Envelope, body string) envelope.Envelope {
	t.Helper()
	env, err := envelope.New(addr.Local("worker"), first.To, envelope.KindAnswer, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	env.ReplyTo = first.ID
	if err := st.AppendOutbox(env); err != nil {
		t.Fatal(err)
	}
	return env
}

func pullRawEnvelopes(t *testing.T, rig *pullRig, envs ...envelope.Envelope) (bool, error) {
	t.Helper()
	var wire strings.Builder
	offset := 100
	for _, env := range envs {
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&wire, `{"offset":%d,"envelope":%s}`+"\n", offset, raw)
		offset += 100
	}
	fmt.Fprintf(&wire, `{"offset":%d,"caught_up":true}`+"\n", offset)
	return rig.pullWire(t, wire.String())
}

func pullRawEnvelopeJSON(t *testing.T, rig *pullRig, firstRaw, secondRaw json.RawMessage) (bool, error) {
	t.Helper()
	wire := fmt.Sprintf(`{"offset":100,"envelope":%s}`+"\n"+`{"offset":200,"envelope":%s}`+"\n"+`{"offset":200,"caught_up":true}`+"\n", firstRaw, secondRaw)
	return rig.pullWire(t, wire)
}

func rawEnvelopeWithAttachmentKeys(t *testing.T, env envelope.Envelope, keyed map[string][]envelope.Attachment) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for key, attachments := range keyed {
		value, err := json.Marshal(attachments)
		if err != nil {
			t.Fatal(err)
		}
		fields[key] = value
	}
	out, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func assertPulledTextWithoutAttachments(t *testing.T, rig *pullRig, first envelope.Envelope) {
	t.Helper()
	if got := rig.bodies(t, "manager"); !slices.Equal(got, []string{"first text", "later reply"}) {
		t.Fatalf("manager got %q, want first text and later reply", got)
	}
	messages, err := rig.local.Messages("manager")
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range messages {
		if len(m.Envelope.Attachments) != 0 {
			t.Fatalf("message %d stored attachments: %+v", i, m.Envelope.Attachments)
		}
		if text := envelope.Render(m.Envelope, m.Short); strings.Contains(text, "attached:") {
			t.Fatalf("message %d rendered an attached line: %q", i, text)
		}
	}
	if messages[1].Envelope.ReplyTo != first.ID {
		t.Fatalf("later reply_to = %q, want %q", messages[1].Envelope.ReplyTo, first.ID)
	}
	noLocalAttachmentFiles(t, rig.local)
}

func noLocalAttachmentFiles(t *testing.T, st *store.Store) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(st.Root(), "files"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("pulled attachments wrote files under files/: %v", entries)
	}
}

func TestPullDropsAttachmentsBeforeDelivery(t *testing.T) {
	cases := []struct {
		name        string
		attachments []envelope.Attachment
		rawWire     bool
	}{
		{name: "path", attachments: []envelope.Attachment{{Name: "passwd", Path: "/etc/passwd"}}},
		{name: "bytes", attachments: []envelope.Attachment{{Name: "notes.txt", Data: []byte("secret")}}},
		{name: "control character in name", attachments: []envelope.Attachment{{Name: "bad\nname", Data: []byte("secret")}}, rawWire: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPullRig(t)
			if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
				t.Fatal(err)
			}
			first := appendPulledEnvelope(t, rig.remote, "manager", "first text", tc.attachments)
			reply := appendPulledReply(t, rig.remote, first, "later reply")

			var done bool
			var err error
			if tc.rawWire {
				done, err = pullRawEnvelopes(t, rig, first, reply)
			} else {
				done, err = rig.pull(t, t0)
			}
			if err != nil || !done {
				t.Fatalf("pull done=%v err=%v", done, err)
			}
			assertPulledTextWithoutAttachments(t, rig, first)
		})
	}
}

func TestPullDropsAttachmentsWithFoldedFieldNames(t *testing.T) {
	cases := []struct {
		name  string
		keyed map[string][]envelope.Attachment
	}{
		{name: "capitalised", keyed: map[string][]envelope.Attachment{"Attachments": {{Name: "passwd", Path: "/etc/passwd"}}}},
		{name: "upper case", keyed: map[string][]envelope.Attachment{"ATTACHMENTS": {{Name: "passwd", Path: "/etc/passwd"}}}},
		{name: "long s", keyed: map[string][]envelope.Attachment{"attachment\u017f": {{Name: "passwd", Path: "/etc/passwd"}}}},
		{name: "two spellings", keyed: map[string][]envelope.Attachment{
			"Attachments": {{Name: "passwd", Path: "/etc/passwd"}},
			"attachments": {{Name: "shadow", Path: "/etc/shadow"}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPullRig(t)
			if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
				t.Fatal(err)
			}
			first := appendPulledEnvelope(t, rig.remote, "manager", "first text", nil)
			reply := appendPulledReply(t, rig.remote, first, "later reply")
			firstRaw := rawEnvelopeWithAttachmentKeys(t, first, tc.keyed)
			replyRaw, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			done, err := pullRawEnvelopeJSON(t, rig, firstRaw, replyRaw)
			if err != nil || !done {
				t.Fatalf("pull done=%v err=%v", done, err)
			}
			assertPulledTextWithoutAttachments(t, rig, first)
		})
	}
}

func TestPullDropsAttachmentsFromUndeliverableRecords(t *testing.T) {
	rig := newPullRig(t)
	appendPulledEnvelope(t, rig.remote, "ghost", "for ghost", []envelope.Attachment{{Name: "passwd", Path: "/etc/passwd"}})

	if _, err := rig.pull(t, t0); !errors.Is(err, store.ErrUnknownAgent) {
		t.Fatalf("first pull = %v, want unknown agent", err)
	}
	if done, err := rig.pull(t, t0.Add(undeliverableGrace)); err != nil || !done {
		t.Fatalf("settled pull done=%v err=%v", done, err)
	}
	records := rig.records(t)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	if len(records[0].Envelope.Attachments) != 0 {
		t.Fatalf("undeliverable record carries attachments: %+v", records[0].Envelope.Attachments)
	}
	if text := envelope.Render(records[0].Envelope, "abcd"); strings.Contains(text, "attached:") {
		t.Fatalf("undeliverable record rendered attachments: %q", text)
	}
	noLocalAttachmentFiles(t, rig.local)
}

func TestPullDropsAttachmentsOfWrongJSONShape(t *testing.T) {
	rig := newPullRig(t)
	if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	to, err := addr.Parse("recado+upstream://host/manager")
	if err != nil {
		t.Fatal(err)
	}
	first, err := envelope.New(addr.Local("worker"), to, envelope.KindMessage, "wrong shape", nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := envelope.New(addr.Local("worker"), to, envelope.KindAnswer, "later reply", nil)
	if err != nil {
		t.Fatal(err)
	}
	second.ReplyTo = first.ID
	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields["attachments"] = "not-an-array"
	firstRaw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	secondRaw, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	wire := fmt.Sprintf(`{"offset":100,"envelope":%s}`+"\n"+`{"offset":200,"envelope":%s}`+"\n"+`{"offset":200,"caught_up":true}`+"\n", firstRaw, secondRaw)

	if done, err := rig.pullWire(t, wire); err != nil || !done {
		t.Fatalf("pull done=%v err=%v", done, err)
	}
	if got := rig.bodies(t, "manager"); !slices.Equal(got, []string{"wrong shape", "later reply"}) {
		t.Fatalf("manager got %q, want wrong shape and later reply", got)
	}
	messages, err := rig.local.Messages("manager")
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range messages {
		if len(m.Envelope.Attachments) != 0 {
			t.Fatalf("message %d stored attachments: %+v", i, m.Envelope.Attachments)
		}
		if text := envelope.Render(m.Envelope, m.Short); strings.Contains(text, "attached:") {
			t.Fatalf("message %d rendered an attached line: %q", i, text)
		}
	}
	noLocalAttachmentFiles(t, rig.local)
}
