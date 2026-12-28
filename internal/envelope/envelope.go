// Package envelope defines recado's message format: one JSON object per line.
package envelope

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vieitesss/recado/internal/addr"
)

// Version is the format version this binary writes and reads.
const Version = 1

// Well-known kinds. recado adds the reply hint to KindQuestion and treats
// KindUndeliverable notices as final: they are never noticed themselves.
const (
	KindMessage       = "message"
	KindQuestion      = "question"
	KindAnswer        = "answer"
	KindUndeliverable = "undeliverable"
)

// TimeLayout is the timestamp format of envelopes and receipts.
const TimeLayout = "2006-01-02T15:04:05.000Z07:00"

// FormatTime formats t the way recado stores timestamps.
func FormatTime(t time.Time) string { return t.UTC().Format(TimeLayout) }

// ParseTime parses a stored timestamp.
func ParseTime(s string) (time.Time, error) { return time.Parse(time.RFC3339Nano, s) }

// Attachment is a file sent with a message. A sender puts bytes in Data; the
// receiving machine writes them and stores only Name and Path. On the same
// machine the sender stores only Name and Path.
type Attachment struct {
	Name string `json:"name"`
	Path string `json:"path,omitempty"`
	Data []byte `json:"data,omitempty"`
}

// Envelope is one message.
type Envelope struct {
	V           int               `json:"v"`
	ID          string            `json:"id"`
	TS          time.Time         `json:"ts"`
	From        addr.Address      `json:"from"`
	To          addr.Address      `json:"to"`
	Kind        string            `json:"kind"`
	Body        string            `json:"body"`
	ReplyTo     string            `json:"reply_to"`
	Meta        map[string]string `json:"meta"`
	Attachments []Attachment      `json:"attachments,omitempty"`
}

// New builds an envelope with a fresh id and timestamp.
func New(from, to addr.Address, kind, body string, meta map[string]string) (Envelope, error) {
	kind = strings.TrimSpace(kind)
	if kind == "" {
		kind = KindMessage
	}
	if err := validKind(kind); err != nil {
		return Envelope{}, err
	}
	if err := validMeta(meta); err != nil {
		return Envelope{}, err
	}
	return Envelope{
		V:    Version,
		ID:   NewID(),
		TS:   time.Now().UTC().Truncate(time.Millisecond),
		From: from,
		To:   to,
		Kind: kind,
		Body: body,
		Meta: copyMeta(meta),
	}, nil
}

// NewID returns a fresh ULID with entropy from crypto/rand.
func NewID() string { return ulid.MustNew(ulid.Now(), rand.Reader).String() }

// Line encodes e as one JSON line, newline included.
func (e Envelope) Line() ([]byte, error) {
	data, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// Decode parses one JSON line and validates it, normalizing ids, addresses and
// the timestamp.
func Decode(line []byte) (Envelope, error) {
	var wire wireEnvelope
	if err := json.Unmarshal(line, &wire); err != nil {
		return Envelope{}, fmt.Errorf("envelope: %w", err)
	}
	return fromWire(wire)
}

// DecodeRelayed parses one JSON line read from another machine's outbox. A
// value for attachments that is not a list becomes an attachment rejection
// note; unsafe attachments are left to ValidateIncomingAttachments. Field
// names are matched case-insensitively, and the last duplicate wins.
func DecodeRelayed(line []byte) (Envelope, error) {
	type relayedWire struct {
		wireEnvelope
		Attachments json.RawMessage `json:"attachments"`
	}
	var wire relayedWire
	if err := json.Unmarshal(line, &wire); err != nil {
		return Envelope{}, fmt.Errorf("envelope: %w", err)
	}
	env, err := fromWire(wire.wireEnvelope)
	if err != nil {
		return Envelope{}, err
	}
	if len(wire.Attachments) > 0 {
		if err := json.Unmarshal(wire.Attachments, &env.Attachments); err != nil {
			env.Attachments = nil
			env.Body = AttachmentsRejected(env.Body, `the "attachments" field is not a list of files`)
		}
	}
	return env, nil
}

func fromWire(wire wireEnvelope) (Envelope, error) {
	if wire.V != Version {
		return Envelope{}, fmt.Errorf("envelope: version %d, this recado speaks %d", wire.V, Version)
	}
	id, err := ulid.ParseStrict(wire.ID)
	if err != nil {
		return Envelope{}, fmt.Errorf("envelope: id %q: %w", wire.ID, err)
	}
	ts, err := ParseTime(wire.TS)
	if err != nil {
		return Envelope{}, fmt.Errorf("envelope: ts %q: %w", wire.TS, err)
	}
	from, err := addr.Parse(wire.From)
	if err != nil {
		return Envelope{}, fmt.Errorf("envelope: from: %w", err)
	}
	to, err := addr.Parse(wire.To)
	if err != nil {
		return Envelope{}, fmt.Errorf("envelope: to: %w", err)
	}
	env := Envelope{
		V:           wire.V,
		ID:          id.String(),
		TS:          ts.UTC(),
		From:        from,
		To:          to,
		Kind:        strings.TrimSpace(wire.Kind),
		Body:        wire.Body,
		ReplyTo:     wire.ReplyTo,
		Meta:        copyMeta(wire.Meta),
		Attachments: copyAttachments(wire.Attachments),
	}
	if env.Kind == "" {
		env.Kind = KindMessage
	}
	if env.ReplyTo != "" {
		reply, err := ulid.ParseStrict(env.ReplyTo)
		if err != nil {
			return Envelope{}, fmt.Errorf("envelope: reply_to %q: %w", env.ReplyTo, err)
		}
		env.ReplyTo = reply.String()
	}
	if err := validKind(env.Kind); err != nil {
		return Envelope{}, err
	}
	if err := validMeta(env.Meta); err != nil {
		return Envelope{}, err
	}
	if err := validAttachments(env.Attachments); err != nil {
		return Envelope{}, err
	}
	return env, nil
}

// ContainsControl reports whether s contains a control character.
func ContainsControl(s string) bool {
	for _, r := range s {
		if r < ' ' || r == 0x7f {
			return true
		}
	}
	return false
}

func validAttachments(attachments []Attachment) error {
	for _, a := range attachments {
		if ContainsControl(a.Name) || ContainsControl(a.Path) {
			return fmt.Errorf("attachment %q: control characters are not allowed", a.Name)
		}
	}
	return nil
}

func validKind(kind string) error {
	if ContainsControl(kind) {
		return fmt.Errorf("kind %q: control characters are not allowed", kind)
	}
	return nil
}

func validMeta(meta map[string]string) error {
	for k, v := range meta {
		if k == "" {
			return fmt.Errorf("meta: empty key")
		}
		if ContainsControl(k) || ContainsControl(v) {
			return fmt.Errorf("meta %q: control characters are not allowed", k)
		}
	}
	return nil
}

// MarshalJSON writes the documented field set, always present, with the
// timestamp in TimeLayout.
func (e Envelope) MarshalJSON() ([]byte, error) {
	return json.Marshal(wireEnvelope{
		V:           e.V,
		ID:          e.ID,
		TS:          FormatTime(e.TS),
		From:        e.From.String(),
		To:          e.To.String(),
		Kind:        e.Kind,
		Body:        e.Body,
		ReplyTo:     e.ReplyTo,
		Meta:        copyMeta(e.Meta),
		Attachments: copyAttachments(e.Attachments),
	})
}

// UnmarshalJSON reads the wire form with the same validation as Decode.
func (e *Envelope) UnmarshalJSON(data []byte) error {
	env, err := Decode(data)
	if err != nil {
		return err
	}
	*e = env
	return nil
}

type wireEnvelope struct {
	V           int               `json:"v"`
	ID          string            `json:"id"`
	TS          string            `json:"ts"`
	From        string            `json:"from"`
	To          string            `json:"to"`
	Kind        string            `json:"kind"`
	Body        string            `json:"body"`
	ReplyTo     string            `json:"reply_to"`
	Meta        map[string]string `json:"meta"`
	Attachments []Attachment      `json:"attachments,omitempty"`
}

// AttachmentsLeftOut appends the note an older Relay receives in place of
// attachments. Names are quoted and kept to one line.
func AttachmentsLeftOut(body string, names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = oneLine(strconv.Quote(name))
	}
	return body + "\n\n[recado] attachments left out: " + strings.Join(quoted, ", ") +
		" (update recado on the receiving machine to receive them)."
}

// AttachmentsRejected appends the note for attachments that could not be
// accepted, keeping any remote data in reason on one line.
func AttachmentsRejected(body, reason string) string {
	return body + "\n\n[recado] attachments rejected: " + oneLine(reason) + "."
}

func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, s)
}

// Render is how a message appears in the recipient's timeline, at now.
// short is the message's short id in the recipient's mailbox.
func RenderAt(e Envelope, short string, now time.Time) string {
	return render(e, short, lateNote(e.TS, now))
}

// Render is RenderAt with the current time.
func Render(e Envelope, short string) string {
	return RenderAt(e, short, time.Now())
}

// Carries reports whether prompt contains e rendered with short, with or
// without the late note: a message is rendered when handed over and matched
// when the prompt carrying it starts a turn, so its age can change between the
// two. Only a whole rendered message counts, as for a plain re-render.
func Carries(prompt string, e Envelope, short string) bool {
	before, after := renderParts(e, short)
	for {
		i := strings.Index(prompt, before)
		if i < 0 {
			return false
		}
		rest := prompt[i+len(before):]
		if strings.HasPrefix(rest, after) {
			return true
		}
		if n := lateNoteLen(rest); n > 0 && strings.HasPrefix(rest[n:], after) {
			return true
		}
		prompt = prompt[i+1:]
	}
}

// lateNote is the note RenderAt adds to the first line of a message handed
// over more than an hour after it was sent. A zero or future timestamp adds
// nothing: the sender's clock may be wrong.
func lateNote(ts, now time.Time) string {
	if ts.IsZero() || now.Sub(ts) <= time.Hour {
		return ""
	}
	age := now.Sub(ts)
	n, unit := int64(age/time.Hour), "hour"
	if age >= 48*time.Hour {
		n, unit = int64(age/(24*time.Hour)), "day"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf(" · sent %d %s ago", n, unit)
}

// lateNoteLen returns the length of a late note at the start of s, or 0.
func lateNoteLen(s string) int {
	const prefix = " · sent "
	if !strings.HasPrefix(s, prefix) {
		return 0
	}
	i := len(prefix)
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == len(prefix) {
		return 0
	}
	for _, suffix := range []string{" hour ago", " hours ago", " day ago", " days ago"} {
		if strings.HasPrefix(s[i:], suffix) {
			return i + len(suffix)
		}
	}
	return 0
}

func render(e Envelope, short, note string) string {
	before, after := renderParts(e, short)
	return before + note + after
}

func renderParts(e Envelope, short string) (before, after string) {
	var b strings.Builder
	fmt.Fprintf(&b, "[recado] from %s · %s", e.From.Display(), e.Kind)
	if len(e.Meta) > 0 {
		b.WriteString(" ·")
		keys := make([]string, 0, len(e.Meta))
		for k := range e.Meta {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, " %s=%s", k, e.Meta[k])
		}
	}
	before = b.String()
	b.Reset()
	fmt.Fprintf(&b, " (id %s)", short)
	if e.Body != "" {
		b.WriteString("\n")
		b.WriteString(e.Body)
	}
	for _, a := range e.Attachments {
		b.WriteString("\nattached: ")
		b.WriteString(a.Path)
	}
	if e.Kind == KindQuestion {
		fmt.Fprintf(&b, "\nreply with: recado reply %s \"…\"", short)
	}
	return before, b.String()
}

func copyMeta(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func copyAttachments(in []Attachment) []Attachment {
	if len(in) == 0 {
		return nil
	}
	out := make([]Attachment, len(in))
	for i, a := range in {
		if a.Data != nil {
			a.Data = append([]byte(nil), a.Data...)
		}
		out[i] = a
	}
	return out
}
