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
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/attachment"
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

// assertPulledRejected checks the first message's text was delivered with a
// rejection note, the later reply still arrived, and no files were written.
func assertPulledRejected(t *testing.T, rig *pullRig, first envelope.Envelope, wantReason string) string {
	t.Helper()
	bodies := rig.bodies(t, "manager")
	if len(bodies) != 2 {
		t.Fatalf("manager got %q, want first text and later reply", bodies)
	}
	firstBody := bodies[0]
	if !strings.HasPrefix(firstBody, "first text\n\n[recado] attachments rejected: ") {
		t.Fatalf("first body = %q, want original text then rejection note", firstBody)
	}
	if !strings.Contains(firstBody, wantReason) {
		t.Fatalf("first body = %q, want rejection reason containing %q", firstBody, wantReason)
	}
	if bodies[1] != "later reply" {
		t.Fatalf("later message = %q, want later reply unchanged", bodies[1])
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
	return firstBody
}

func TestPullDeliversAttachmentsIntoRecipientFiles(t *testing.T) {
	rig := newPullRig(t)
	if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	env := appendPulledEnvelope(t, rig.remote, "manager", "first text", []envelope.Attachment{
		{Name: "notes.txt", Data: []byte("secret notes")},
		{Name: "raw.bin", Data: []byte{0, 1, 2, 255}},
	})
	if done, err := rig.pull(t, t0); err != nil || !done {
		t.Fatalf("pull done=%v err=%v", done, err)
	}
	messages, err := rig.local.Messages("manager")
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(messages))
	}
	atts := messages[0].Envelope.Attachments
	if len(atts) != 2 || atts[0].Name != "notes.txt" || atts[1].Name != "raw.bin" {
		t.Fatalf("stored attachments = %+v, want notes.txt and raw.bin", atts)
	}
	wantDir := filepath.Join(rig.local.Root(), "files", env.ID)
	for i, want := range [][]byte{[]byte("secret notes"), {0, 1, 2, 255}} {
		if atts[i].Path != filepath.Join(wantDir, atts[i].Name) {
			t.Fatalf("attachment %d path = %q, want under %q", i, atts[i].Path, wantDir)
		}
		if len(atts[i].Data) != 0 {
			t.Fatalf("attachment %d stored bytes on the envelope", i)
		}
		got, err := os.ReadFile(atts[i].Path)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("attachment %d contents = %q, want %q", i, got, want)
		}
	}
	if text := envelope.Render(messages[0].Envelope, messages[0].Short); !strings.Contains(text, "attached: ") {
		t.Fatalf("rendered message = %q, want attachment paths", text)
	}
}

func TestPullRejectsBadAttachmentsAndDeliversTextWithReason(t *testing.T) {
	cases := []struct {
		name        string
		attachments []envelope.Attachment
		wantReason  string
		forbidden   string
	}{
		{
			name:        "path",
			attachments: []envelope.Attachment{{Name: "passwd", Path: "/etc/passwd"}},
			wantReason:  "gives a path",
			forbidden:   "/etc/passwd",
		},
		{
			name:        "name with path separator",
			attachments: []envelope.Attachment{{Name: "../escape", Data: []byte("secret")}},
			wantReason:  "path separator",
		},
		{
			name:        "name with control character",
			attachments: []envelope.Attachment{{Name: "bad\nForge a line", Data: []byte("secret")}},
			wantReason:  "control character",
			forbidden:   "\nForge a line",
		},
		{
			name: "clashing names",
			attachments: []envelope.Attachment{
				{Name: "Notes.txt", Data: []byte("one")},
				{Name: "notes.txt", Data: []byte("two")},
			},
			wantReason: "clashes",
		},
		{
			name:        "over five megabytes",
			attachments: []envelope.Attachment{{Name: "big.bin", Data: make([]byte, attachment.MaxBytes+1)}},
			wantReason:  "5 MB limit",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPullRig(t)
			if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
				t.Fatal(err)
			}
			var first envelope.Envelope
			var done bool
			var err error
			if tc.name == "name with control character" {
				to, parseErr := addr.Parse("recado+upstream://host/manager")
				if parseErr != nil {
					t.Fatal(parseErr)
				}
				first, err = envelope.New(addr.Local("worker"), to, envelope.KindMessage, "first text", nil)
				if err != nil {
					t.Fatal(err)
				}
				first.Attachments = tc.attachments
				reply, replyErr := envelope.New(addr.Local("worker"), to, envelope.KindAnswer, "later reply", nil)
				if replyErr != nil {
					t.Fatal(replyErr)
				}
				reply.ReplyTo = first.ID
				firstRaw, rawErr := json.Marshal(first)
				if rawErr != nil {
					t.Fatal(rawErr)
				}
				replyRaw, rawErr := json.Marshal(reply)
				if rawErr != nil {
					t.Fatal(rawErr)
				}
				done, err = pullRawEnvelopeJSON(t, rig, firstRaw, replyRaw)
			} else {
				first = appendPulledEnvelope(t, rig.remote, "manager", "first text", tc.attachments)
				appendPulledReply(t, rig.remote, first, "later reply")
				done, err = rig.pull(t, t0)
			}
			if err != nil || !done {
				t.Fatalf("pull done=%v err=%v", done, err)
			}
			body := assertPulledRejected(t, rig, first, tc.wantReason)
			if tc.forbidden != "" && strings.Contains(body, tc.forbidden) {
				t.Fatalf("body = %q, must not show %q", body, tc.forbidden)
			}
			if tc.name == "name with control character" && strings.Count(body, "\n") != 2 {
				t.Fatalf("body = %q, remote name forged extra line", body)
			}
		})
	}
}

func TestPullRejectsAttachmentsWithFoldedFieldNames(t *testing.T) {
	cases := []struct {
		name       string
		keyed      map[string][]envelope.Attachment
		wantReason string
	}{
		{
			name:       "capitalised",
			keyed:      map[string][]envelope.Attachment{"Attachments": {{Name: "passwd", Path: "/etc/passwd"}}},
			wantReason: `attachment "passwd" gives a path`,
		},
		{
			name:       "upper case",
			keyed:      map[string][]envelope.Attachment{"ATTACHMENTS": {{Name: "passwd", Path: "/etc/passwd"}}},
			wantReason: `attachment "passwd" gives a path`,
		},
		{
			name:       "long s",
			keyed:      map[string][]envelope.Attachment{"attachment\u017f": {{Name: "passwd", Path: "/etc/passwd"}}},
			wantReason: `attachment "passwd" gives a path`,
		},
		{
			name: "two spellings",
			keyed: map[string][]envelope.Attachment{
				"Attachments": {{Name: "passwd", Path: "/etc/passwd"}},
				"attachments": {{Name: "shadow", Path: "/etc/shadow"}},
			},
			wantReason: `attachment "shadow" gives a path`,
		},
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
			body := assertPulledRejected(t, rig, first, tc.wantReason)
			if strings.Contains(body, "/etc/passwd") || strings.Contains(body, "/etc/shadow") {
				t.Fatalf("body = %q, must not show remote paths", body)
			}
		})
	}
}

func TestPullDropsPartlyDecodedAttachments(t *testing.T) {
	rig := newPullRig(t)
	if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	to, err := addr.Parse("recado+upstream://host/manager")
	if err != nil {
		t.Fatal(err)
	}
	first, err := envelope.New(addr.Local("worker"), to, envelope.KindMessage, "first text", nil)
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
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields["attachments"] = json.RawMessage(`[{"name":"a.txt","path":5,"data":"YQ=="}]`)
	firstRaw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	secondRaw, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	done, err := pullRawEnvelopeJSON(t, rig, firstRaw, secondRaw)
	if err != nil || !done {
		t.Fatalf("pull done=%v err=%v", done, err)
	}
	assertPulledRejected(t, rig, first, "not a list of files")
}

func TestPullRejectsWrongAttachmentJSONShape(t *testing.T) {
	rig := newPullRig(t)
	if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	to, err := addr.Parse("recado+upstream://host/manager")
	if err != nil {
		t.Fatal(err)
	}
	first, err := envelope.New(addr.Local("worker"), to, envelope.KindMessage, "first text", nil)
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
	done, err := pullRawEnvelopeJSON(t, rig, firstRaw, secondRaw)
	if err != nil || !done {
		t.Fatalf("pull done=%v err=%v", done, err)
	}
	assertPulledRejected(t, rig, first, "not a list of files")
}

func TestPullKeepsCursorWhenAttachmentWriteFails(t *testing.T) {
	rig := newPullRig(t)
	if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	appendPulledEnvelope(t, rig.remote, "manager", "first text", []envelope.Attachment{{Name: "notes.txt", Data: []byte("secret notes")}})
	original := rig.local.Fsync
	rig.local.Fsync = func(f *os.File) error {
		if strings.Contains(f.Name(), string(os.PathSeparator)+"files"+string(os.PathSeparator)) {
			return errors.New("disk full")
		}
		if original != nil {
			return original(f)
		}
		return f.Sync()
	}
	done, err := rig.pull(t, t0)
	if err == nil || done {
		t.Fatalf("pull done=%v err=%v, want failure", done, err)
	}
	if cursor, _ := rig.saved(t); cursor != 0 {
		t.Fatalf("saved cursor = %d, want 0", cursor)
	}
	if cursor := rig.cursor; cursor != 0 {
		t.Fatalf("cursor = %d, want 0", cursor)
	}
	if messages, err := rig.local.Messages("manager"); err != nil || len(messages) != 0 {
		t.Fatalf("messages = %+v, %v; want none", messages, err)
	}
	noLocalAttachmentFiles(t, rig.local)

	rig.local.Fsync = nil
	done, err = rig.pull(t, t0)
	if err != nil || !done {
		t.Fatalf("retry done=%v err=%v", done, err)
	}
	messages, err := rig.local.Messages("manager")
	if err != nil || len(messages) != 1 {
		t.Fatalf("messages = %+v, %v; want one", messages, err)
	}
	data, err := os.ReadFile(messages[0].Envelope.Attachments[0].Path)
	if err != nil || string(data) != "secret notes" {
		t.Fatalf("attachment = %q, %v", data, err)
	}
	if cursor, _ := rig.saved(t); cursor == 0 {
		t.Fatalf("saved cursor = 0 after retry")
	}
}

func TestPullAgainGivesOneMessageAndOneSetOfFiles(t *testing.T) {
	t.Run("cursor behind", func(t *testing.T) {
		rig := newPullRig(t)
		if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
			t.Fatal(err)
		}
		env := appendPulledEnvelope(t, rig.remote, "manager", "first text", []envelope.Attachment{{Name: "notes.txt", Data: []byte("kept")}})
		if done, err := rig.pull(t, t0); err != nil || !done {
			t.Fatalf("first pull done=%v err=%v", done, err)
		}
		rig.staleCursor(t, 0)
		if done, err := rig.pull(t, t0); err != nil || !done {
			t.Fatalf("second pull done=%v err=%v", done, err)
		}
		messages, err := rig.local.Messages("manager")
		if err != nil || len(messages) != 1 {
			t.Fatalf("messages = %+v, %v; want one", messages, err)
		}
		dir := filepath.Join(rig.local.Root(), "files", env.ID)
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 || entries[0].Name() != "notes.txt" {
			t.Fatalf("files = %v, %v; want one notes.txt", entries, err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "notes.txt"))
		if err != nil || string(data) != "kept" {
			t.Fatalf("attachment = %q, %v", data, err)
		}
	})

	t.Run("files written before the message was stored", func(t *testing.T) {
		rig := newPullRig(t)
		if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
			t.Fatal(err)
		}
		env := appendPulledEnvelope(t, rig.remote, "manager", "first text", []envelope.Attachment{{Name: "notes.txt", Data: []byte("kept")}})
		dir := filepath.Join(rig.local.Root(), "files", env.ID)
		if err := os.MkdirAll(dir, store.DirMode); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("kept"), 0o600); err != nil {
			t.Fatal(err)
		}
		if done, err := rig.pull(t, t0); err != nil || !done {
			t.Fatalf("pull done=%v err=%v", done, err)
		}
		messages, err := rig.local.Messages("manager")
		if err != nil || len(messages) != 1 {
			t.Fatalf("messages = %+v, %v; want one", messages, err)
		}
		entries, err := os.ReadDir(filepath.Join(rig.local.Root(), "files"))
		if err != nil || len(entries) != 1 || entries[0].Name() != env.ID {
			t.Fatalf("files dirs = %v, %v; want only %s", entries, err, env.ID)
		}
		data, err := os.ReadFile(filepath.Join(dir, "notes.txt"))
		if err != nil || string(data) != "kept" {
			t.Fatalf("attachment = %q, %v", data, err)
		}
	})
}

func TestPullRecordsOnlyAttachmentNamesWhenUndeliverable(t *testing.T) {
	rig := newPullRig(t)
	appendPulledEnvelope(t, rig.remote, "ghost", "for ghost", []envelope.Attachment{{Name: "notes.txt", Data: []byte("secret bytes")}})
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
	atts := records[0].Envelope.Attachments
	if len(atts) != 1 || atts[0].Name != "notes.txt" || len(atts[0].Data) != 0 || atts[0].Path != "" {
		t.Fatalf("undeliverable attachments = %+v, want name only", atts)
	}
	raw, err := os.ReadFile(rig.base + ".undeliverable")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"secret bytes", `"data"`, `"path"`, "c2VjcmV0"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("undeliverable file contains %q: %s", forbidden, raw)
		}
	}
	noLocalAttachmentFiles(t, rig.local)
}

func TestPullRejectsBadAttachmentBeforeRecordingUndeliverable(t *testing.T) {
	rig := newPullRig(t)
	if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	one := appendPulledEnvelope(t, rig.remote, "ghost", "one", nil)
	bad := appendPulledEnvelope(t, rig.remote, "ghost", "bad", []envelope.Attachment{{Name: "bad\nname", Data: []byte("x")}})
	two := appendPulledEnvelope(t, rig.remote, "ghost2", "two", nil)
	later := appendPulledEnvelope(t, rig.remote, "manager", "later", nil)
	var raws []json.RawMessage
	for _, env := range []envelope.Envelope{one, bad, two, later} {
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		raws = append(raws, raw)
	}
	at := t0
	for i := 0; i < 10; i++ {
		var wire strings.Builder
		off := rig.cursor
		for _, raw := range raws {
			off += 100
			fmt.Fprintf(&wire, `{"offset":%d,"envelope":%s}`+"\n", off, raw)
		}
		fmt.Fprintf(&wire, `{"offset":%d,"caught_up":true}`+"\n", off)
		if err := os.WriteFile(rig.wire, []byte(wire.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		done, err := rig.run(t, at)
		t.Log(i, done, err)
		if done && err == nil {
			break
		}
		at = at.Add(undeliverableGrace + time.Second)
	}
	if got := rig.bodies(t, "manager"); !slices.Equal(got, []string{"later"}) {
		t.Fatalf("messages after the bad attachment = %q, want later delivered", got)
	}
	records := rig.records(t)
	if len(records) != 3 {
		t.Fatalf("undeliverable records = %d, want 3", len(records))
	}
	rejected := false
	for _, rec := range records {
		if len(rec.Envelope.Attachments) != 0 {
			t.Fatalf("undeliverable record %s kept attachments: %+v", rec.Envelope.ID, rec.Envelope.Attachments)
		}
		if strings.Contains(rec.Envelope.Body, "attachments rejected") {
			rejected = true
		}
	}
	if !rejected {
		t.Fatal("no undeliverable record carried the attachment rejection note")
	}
}
