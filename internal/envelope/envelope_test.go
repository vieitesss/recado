package envelope

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vieitesss/recado/internal/addr"
)

func TestLineRoundTrip(t *testing.T) {
	from, to := addr.Local("manager-1"), addr.Local("sub-1")
	env, err := New(from, to, KindQuestion, "how is it going?", map[string]string{"item": "login"})
	if err != nil {
		t.Fatal(err)
	}
	if len(env.ID) != 26 || env.ID != strings.ToUpper(env.ID) {
		t.Errorf("id = %q, want 26 uppercase Crockford characters", env.ID)
	}
	if got := env.TS.UTC(); !got.Equal(env.TS) || got.Nanosecond()%int(time.Millisecond) != 0 {
		t.Errorf("ts = %v, want whole milliseconds in UTC", env.TS)
	}

	line, err := env.Line()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(line), "\n") != 1 || !strings.HasSuffix(string(line), "\n") {
		t.Fatalf("Line = %q, want one JSON line", line)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"v", "id", "ts", "from", "to", "kind", "body", "reply_to", "meta"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("line %s has no %q field", line, key)
		}
	}

	got, err := Decode(line)
	if err != nil {
		t.Fatal(err)
	}
	if got.V != 1 || got.ID != env.ID || !got.TS.Equal(env.TS) || got.From != env.From || got.To != env.To {
		t.Errorf("Decode = %+v, want %+v", got, env)
	}
	if got.Kind != KindQuestion || got.Body != env.Body || got.ReplyTo != env.ReplyTo || got.Meta["item"] != "login" {
		t.Errorf("Decode = %+v, want %+v", got, env)
	}
}

func TestNewDefaults(t *testing.T) {
	env, err := New(addr.Local("a"), addr.Local("b"), "", "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if env.Kind != KindMessage {
		t.Errorf("kind = %q, want %q", env.Kind, KindMessage)
	}
	if env.Meta == nil {
		t.Error("meta is nil, want an empty map so the field marshals as {}")
	}
	line, err := env.Line()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(line), `"meta":{}`) || !strings.Contains(string(line), `"reply_to":""`) {
		t.Errorf("line = %s, want the full field set", line)
	}
}

func TestLineOmitsEmptyAttachments(t *testing.T) {
	env, err := New(addr.Local("a"), addr.Local("b"), KindMessage, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	line, err := env.Line()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(line), "attachments") {
		t.Fatalf("line = %s, want no attachments field when empty", line)
	}
	if !strings.Contains(string(line), `"v":1`) {
		t.Fatalf("line = %s, want envelope version 1", line)
	}
}

func TestAttachmentsRoundTrip(t *testing.T) {
	env, err := New(addr.Local("a"), addr.Address{Machine: "rpi", Agent: "b"}, KindMessage, "see notes", nil)
	if err != nil {
		t.Fatal(err)
	}
	env.Attachments = []Attachment{{Name: "notes.md", Data: []byte{0, 1, 2, 255, '\n'}}}
	line, err := env.Line()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(line), `"attachments":[{"name":"notes.md","data":`) {
		t.Fatalf("line = %s, want attachment name and bytes", line)
	}
	got, err := Decode(line)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Attachments) != 1 || got.Attachments[0].Name != "notes.md" || got.Attachments[0].Path != "" || !bytes.Equal(got.Attachments[0].Data, env.Attachments[0].Data) {
		t.Fatalf("Decode attachments = %+v, want %+v", got.Attachments, env.Attachments)
	}

	env.Attachments = []Attachment{{Name: "notes.md", Path: "/state/files/id/notes.md"}}
	line, err = env.Line()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(line), `"path":"/state/files/id/notes.md"`) || strings.Contains(string(line), `"data"`) {
		t.Fatalf("line = %s, want path without bytes", line)
	}
	got, err = Decode(line)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Attachments) != 1 || got.Attachments[0].Path != "/state/files/id/notes.md" || got.Attachments[0].Data != nil {
		t.Fatalf("Decode stored attachments = %+v", got.Attachments)
	}
}

func TestDecodeRelayedAttachments(t *testing.T) {
	base := `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-10-26T10:00:00.123Z","from":"a","to":"b","body":"x"`
	for _, field := range []string{`,"attachments":null`, `,"attachments":[]`} {
		env, err := DecodeRelayed([]byte(base + field + "}"))
		if err != nil {
			t.Fatal(err)
		}
		if len(env.Attachments) != 0 || strings.Contains(env.Body, "attachments rejected") {
			t.Errorf("DecodeRelayed(%s) = %+v, want no attachments and no note", field, env)
		}
	}
	env, err := DecodeRelayed([]byte(base + `,"attachments":"bad"` + "}"))
	if err != nil {
		t.Fatal(err)
	}
	if len(env.Attachments) != 0 || !strings.Contains(env.Body, `the "attachments" field is not a list of files`) {
		t.Errorf("DecodeRelayed bad shape = %+v, want no attachments and a rejection note", env)
	}
	env, err = DecodeRelayed([]byte(base + `,"attachments":[{"name":"a.txt","path":5,"data":"YQ=="}]` + "}"))
	if err != nil {
		t.Fatal(err)
	}
	if len(env.Attachments) != 0 || !strings.Contains(env.Body, `the "attachments" field is not a list of files`) {
		t.Errorf("DecodeRelayed partial decode = %+v, want no attachments and a rejection note", env)
	}
}

func TestDecodeRejectsAttachmentHeaderBreakers(t *testing.T) {
	for _, field := range []string{
		`"attachments":[{"name":"bad\nname","data":"eA=="}]`,
		`"attachments":[{"name":"ok.txt","path":"/tmp/bad\npath"}]`,
		`"attachments":[{"name":"ok.txt","path":"/tmp/bad\u0000path"}]`,
	} {
		raw := `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-10-26T10:00:00.123Z","from":"a","to":"b",` + field + `}`
		if _, err := Decode([]byte(raw)); err == nil {
			t.Errorf("Decode accepted %s", raw)
		}
	}
}

func TestDecodeNormalizes(t *testing.T) {
	raw := `{"v":1,"id":"` + strings.ToLower("01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7") + `",
	 "ts":"2026-10-26T10:00:00.123Z","from":"recado://local/a","to":"b","kind":"",
	 "body":"x","meta":null}`
	env, err := Decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if env.ID != "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7" {
		t.Errorf("id = %q, want canonical uppercase", env.ID)
	}
	if env.To != addr.Local("b") {
		t.Errorf("to = %q, want the canonical address", env.To)
	}
	if env.Kind != KindMessage {
		t.Errorf("kind = %q, want %q", env.Kind, KindMessage)
	}
	if env.Meta == nil {
		t.Error("meta = nil, want empty map")
	}
}

func TestDecodeRejectsBadEnvelopes(t *testing.T) {
	bad := map[string]string{
		"empty":        "",
		"not json":     "{",
		"version":      `{"v":2,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-10-26T10:00:00.123Z","from":"a","to":"b"}`,
		"no id":        `{"v":1,"ts":"2026-10-26T10:00:00.123Z","from":"a","to":"b"}`,
		"bad id":       `{"v":1,"id":"nope","ts":"2026-10-26T10:00:00.123Z","from":"a","to":"b"}`,
		"bad ts":       `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"yesterday","from":"a","to":"b"}`,
		"bad from":     `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-10-26T10:00:00.123Z","from":"A B","to":"b"}`,
		"bad to":       `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-10-26T10:00:00.123Z","from":"a","to":""}`,
		"no recipient": `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-10-26T10:00:00.123Z","from":"a"}`,
		"bad reply_to": `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-10-26T10:00:00.123Z","from":"a","to":"b","reply_to":"7k2q"}`,
		// Non-strict ULID parsing maps '!' to 31, silently rewriting the id.
		"non-canonical id":       `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T!","ts":"2026-10-26T10:00:00.123Z","from":"a","to":"b"}`,
		"non-canonical reply_to": `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-10-26T10:00:00.123Z","from":"a","to":"b","reply_to":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T!"}`,
	}
	for name, raw := range bad {
		if _, err := Decode([]byte(raw)); err == nil {
			t.Errorf("%s: Decode accepted %q", name, raw)
		}
	}
}

func TestRender(t *testing.T) {
	from, _ := addr.Parse("recado://local/manager-4123")
	to := addr.Local("subagent-build-4188")
	env, err := New(from, to, KindQuestion, "which branch?", map[string]string{"stage": "build", "item": "login"})
	if err != nil {
		t.Fatal(err)
	}
	env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"

	want := "[recado] from manager-4123 · question · item=login stage=build (id 4y5v6t7)\n" +
		"which branch?\n" +
		"reply with: recado reply 4y5v6t7 \"…\""
	if got := Render(env, "4y5v6t7"); got != want {
		t.Errorf("Render =\n%q\nwant\n%q", got, want)
	}
}

func TestRenderAttachments(t *testing.T) {
	env, err := New(addr.Local("a"), addr.Local("b"), KindQuestion, "which files?", nil)
	if err != nil {
		t.Fatal(err)
	}
	env.Attachments = []Attachment{
		{Name: "notes.md", Path: "/state/files/id/notes.md"},
		{Name: "data.bin", Path: "/state/files/id/data.bin"},
	}
	want := "[recado] from a · question (id abcd)\n" +
		"which files?\n" +
		"attached: /state/files/id/notes.md\n" +
		"attached: /state/files/id/data.bin\n" +
		"reply with: recado reply abcd \"…\""
	if got := Render(env, "abcd"); got != want {
		t.Errorf("Render =\n%q\nwant\n%q", got, want)
	}

	env.Kind = KindMessage
	env.Body = ""
	want = "[recado] from a · message (id abcd)\n" +
		"attached: /state/files/id/notes.md\n" +
		"attached: /state/files/id/data.bin"
	if got := Render(env, "abcd"); got != want {
		t.Errorf("Render without body =\n%q\nwant\n%q", got, want)
	}
}

func TestRenderPlain(t *testing.T) {
	env, err := New(addr.Local("a"), addr.Local("b"), KindMessage, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := Render(env, "abcd"), "[recado] from a · message (id abcd)\nhi"; got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}

	env.From = addr.Address{Machine: "rpi", Agent: "subagent-build-4188"}
	if got, want := Render(env, "abcd"), "[recado] from rpi/subagent-build-4188 · message (id abcd)\nhi"; got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}

	env.Body = ""
	if got, want := Render(env, "abcd"), "[recado] from rpi/subagent-build-4188 · message (id abcd)"; got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}
}

func TestRenderAtNotesHowLateAMessageWasSent(t *testing.T) {
	sent := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		ts   time.Time
		now  time.Time
		note string
	}{
		{"at one hour", sent, sent.Add(time.Hour), ""},
		{"59 minutes", sent, sent.Add(59 * time.Minute), ""},
		{"61 minutes", sent, sent.Add(61 * time.Minute), "sent 1 hour ago"},
		{"one hour 59 minutes", sent, sent.Add(time.Hour + 59*time.Minute), "sent 1 hour ago"},
		{"two hours", sent, sent.Add(2 * time.Hour), "sent 2 hours ago"},
		{"47 hours 59 minutes", sent, sent.Add(47*time.Hour + 59*time.Minute), "sent 47 hours ago"},
		{"48 hours", sent, sent.Add(48 * time.Hour), "sent 2 days ago"},
		{"three days 23 hours", sent, sent.Add(3*24*time.Hour + 23*time.Hour), "sent 3 days ago"},
		{"future timestamp", sent.Add(2 * time.Hour), sent, ""},
		{"missing timestamp", time.Time{}, sent, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := Envelope{From: addr.Local("alice"), To: addr.Local("bob"), Kind: KindMessage, Body: "hi", TS: tc.ts}
			want := "[recado] from alice · message"
			if tc.note != "" {
				want += " · " + tc.note
			}
			want += " (id ab12)\nhi"
			if got := RenderAt(e, "ab12", tc.now); got != want {
				t.Errorf("RenderAt = %q, want %q", got, want)
			}
		})
	}
}

func TestCarriesMatchesRenderedTextWithOrWithoutLateNote(t *testing.T) {
	sent := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	e := Envelope{From: addr.Local("alice"), To: addr.Local("bob"), Kind: KindMessage, Body: "hi"}
	e.TS = sent
	without := RenderAt(e, "ab12", sent.Add(59*time.Minute))
	withNote := RenderAt(e, "ab12", sent.Add(61*time.Minute))
	if !Carries("prompt:\n"+without+"\nend", e, "ab12") {
		t.Error("Carries did not match a message rendered without a note")
	}
	if !Carries("prompt:\n"+withNote+"\nend", e, "ab12") {
		t.Error("Carries did not match a message rendered with a note")
	}
	if Carries("prompt:\n[recado] from alice · message (id ab12)\nbye\nend", e, "ab12") {
		t.Error("Carries matched a message whose body differs")
	}
}

func TestCarriesDoesNotCountAMessageQuotedInAnotherBody(t *testing.T) {
	quoted := Envelope{From: addr.Local("asker"), To: addr.Local("worker"), Kind: KindMessage, Body: "secret"}
	quoted.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
	holder := Envelope{From: addr.Local("asker"), To: addr.Local("worker"), Kind: KindMessage,
		Body: "quote: [recado] from asker · message (id 5v6t7)"}
	prompt := RenderAt(holder, "4v6t7", time.Time{})
	if Carries(prompt, quoted, "5v6t7") {
		t.Error("Carries counted a quoted header as the quoted message")
	}
}

func TestNewRejectsHeaderBreakers(t *testing.T) {
	if _, err := New(addr.Local("a"), addr.Local("b"), "two\nlines", "hi", nil); err == nil {
		t.Error("New accepted a kind with a newline")
	}
	if _, err := New(addr.Local("a"), addr.Local("b"), "", "hi", map[string]string{"item": "a\nb"}); err == nil {
		t.Error("New accepted meta with a newline")
	}
	if _, err := New(addr.Local("a"), addr.Local("b"), "", "hi", map[string]string{"": "x"}); err == nil {
		t.Error("New accepted an empty meta key")
	}
}

func TestDecodeRejectsHeaderBreakers(t *testing.T) {
	raw := `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-10-26T10:00:00.123Z",
	 "from":"a","to":"b","kind":"two\nlines"}`
	if _, err := Decode([]byte(raw)); err == nil {
		t.Error("Decode accepted a kind with a newline")
	}
	raw = `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-10-26T10:00:00.123Z",
	 "from":"a","to":"b","kind":"message","meta":{"item":"a\nb"}}`
	if _, err := Decode([]byte(raw)); err == nil {
		t.Error("Decode accepted meta with a newline")
	}
}

func TestUnmarshalJSONRejectsBadAddresses(t *testing.T) {
	good := `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-01-01T00:00:00.000Z","from":"a","to":"b"}`
	var ok Envelope
	if err := json.Unmarshal([]byte(good), &ok); err != nil {
		t.Fatalf("Unmarshal rejected a good envelope: %v", err)
	}
	for _, field := range []string{`"from":"NotAnID","to":"b"`, `"from":"a","to":"NotAnID"`, `"to":"b"`} {
		line := `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-01-01T00:00:00.000Z",` + field + `}`
		var env Envelope
		if err := json.Unmarshal([]byte(line), &env); err == nil {
			t.Errorf("Unmarshal accepted %s", line)
		}
	}
}

func TestDecodeCanonicalizesReplyTo(t *testing.T) {
	raw := `{"v":1,"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","ts":"2026-10-26T10:00:00.123Z",
	 "from":"a","to":"b","reply_to":"01jb7q4w2z6zc9m1z3x4y5w6t7"}`
	env, err := Decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if env.ReplyTo != "01JB7Q4W2Z6ZC9M1Z3X4Y5W6T7" {
		t.Errorf("reply_to = %q, want canonical uppercase", env.ReplyTo)
	}
}

func TestNewIDTakesEntropyFromCryptoRand(t *testing.T) {
	first := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	second := []byte{9, 8, 7, 6, 5, 4, 3, 2, 1, 0}
	r := bytes.NewReader(append(append([]byte{}, first...), second...))
	old := rand.Reader
	rand.Reader = r
	t.Cleanup(func() { rand.Reader = old })

	for i, want := range [][]byte{first, second} {
		id := NewID()
		got, err := ulid.ParseStrict(id)
		if err != nil {
			t.Fatalf("NewID() = %q: %v", id, err)
		}
		if !bytes.Equal(got[6:], want) {
			t.Errorf("call %d: NewID() entropy = %x, want the bytes read from crypto/rand: %x", i+1, got[6:], want)
		}
	}
	if r.Len() != 0 {
		t.Errorf("NewID() left %d bytes of the crypto/rand entropy unread", r.Len())
	}
}

func TestFormatTime(t *testing.T) {
	ts := time.Date(2026, 10, 26, 10, 0, 0, 123456789, time.UTC)
	if got, want := FormatTime(ts), "2026-10-26T10:00:00.123Z"; got != want {
		t.Errorf("FormatTime = %q, want %q", got, want)
	}
	back, err := ParseTime("2026-10-26T10:00:00.123Z")
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(time.Date(2026, 10, 26, 10, 0, 0, 123000000, time.UTC)) {
		t.Errorf("ParseTime = %v", back)
	}
}
