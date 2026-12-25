package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/vieitesss/recado/internal/envelope"
)

type outboxFrame struct {
	Offset   int64           `json:"offset"`
	Envelope json.RawMessage `json:"envelope,omitempty"`
	CaughtUp bool            `json:"caught_up,omitempty"`
	Others   map[string]int  `json:"others,omitempty"`
	OutboxID string          `json:"outbox_id,omitempty"`
	// InvalidCursor refuses the reader's cursor. Such a frame stays at offset 0
	// with no envelope and no watermark, which a reader that does not know the
	// field rejects.
	InvalidCursor bool `json:"invalid_cursor,omitempty"`
}

// ErrOutboxCursorRefused reports that the frames written refuse the cursor.
var ErrOutboxCursorRefused = errors.New("outbox cursor refused")

// ErrOutboxReset reports that Consume reset the cursor to the start.
var ErrOutboxReset = errors.New("outbox does not match the saved cursor")

// WriteOutboxBatch emits the complete records for names after the given
// offset. A watermark, when requested, covers all complete lines, including
// those for other names. JSON frames name the records skipped before them in
// others. The watermark is written when the position moves past after, and
// otherwise only when heartbeat asks for one. Non-JSON output contains
// envelopes only, without watermarks.
//
// JSON output with watermarks is what a relay follows: each frame names the
// outbox, and a cursor past the end or off a line boundary is answered with a
// frame and ErrOutboxCursorRefused.
func (s *Store) WriteOutboxBatch(w io.Writer, after int64, names []string, jsonOutput, watermark, heartbeat bool, includeAttachments ...bool) (int64, error) {
	withAttachments := len(includeAttachments) > 0 && includeAttachments[0]
	follow := jsonOutput && watermark
	batch, err := s.ReadOutbox(after, names)
	end, id := batch.End, batch.ID
	enc := json.NewEncoder(w)
	if follow && after >= 0 && errors.Is(err, ErrInvalidOutboxOffset) {
		if err := enc.Encode(outboxFrame{OutboxID: id, InvalidCursor: true}); err != nil {
			return after, err
		}
		return after, ErrOutboxCursorRefused
	}
	if err != nil {
		return after, err
	}
	if !follow {
		id = ""
	}
	for _, record := range batch.Records {
		env := record.Envelope
		if !withAttachments && len(env.Attachments) > 0 {
			env = withoutAttachments(env)
		}
		if !jsonOutput {
			err = enc.Encode(env)
		} else {
			var raw []byte
			raw, err = json.Marshal(env)
			if err == nil {
				err = enc.Encode(outboxFrame{Offset: record.Offset, Envelope: raw, Others: record.Others, OutboxID: id})
			}
		}
		if err != nil {
			return after, err
		}
	}
	if follow && (heartbeat || end != after) {
		if err := enc.Encode(outboxFrame{Offset: end, CaughtUp: true, Others: batch.Others, OutboxID: id}); err != nil {
			return after, err
		}
	}
	return end, nil
}

// withoutAttachments is the envelope an older Relay can carry: the text, no
// attachments field, and a note naming the files it left out.
func withoutAttachments(env envelope.Envelope) envelope.Envelope {
	names := make([]string, len(env.Attachments))
	for i, a := range env.Attachments {
		names[i] = a.Name
	}
	env.Attachments = nil
	env.Body = envelope.AttachmentsLeftOut(env.Body, names)
	return env
}

// decodeOutboxAttachmentEnvelope decodes an envelope stored in an outbox,
// treating an attachments field envelope.Decode would reject as an attachment
// rejection rather than a damaged message.
func decodeOutboxAttachmentEnvelope(raw []byte) (envelope.Envelope, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return envelope.Decode(raw)
	}
	var keys []string
	for key := range fields {
		if strings.EqualFold(key, "attachments") {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return envelope.Decode(raw)
	}
	exact := false
	for _, key := range keys {
		if key == "attachments" {
			exact = true
		}
	}
	rawAttachments := fields["attachments"]
	for _, key := range keys {
		delete(fields, key)
	}
	clean, err := json.Marshal(fields)
	if err != nil {
		return envelope.Envelope{}, err
	}
	env, err := envelope.Decode(clean)
	if err != nil {
		return envelope.Envelope{}, err
	}
	if len(keys) > 1 || !exact {
		env.Body = envelope.AttachmentsRejected(env.Body, `the "attachments" field is spelled differently`)
		return env, nil
	}
	if trimmed := bytes.TrimSpace(rawAttachments); len(trimmed) == 0 || trimmed[0] != '[' {
		env.Body = envelope.AttachmentsRejected(env.Body, `the "attachments" field is not a list of files`)
		return env, nil
	}
	var attachments []envelope.Attachment
	if err := json.Unmarshal(rawAttachments, &attachments); err != nil {
		env.Body = envelope.AttachmentsRejected(env.Body, `the "attachments" field is not a list of files`)
		return env, nil
	}
	env.Attachments = attachments
	return env, nil
}

// OutboxConsumer delivers a stream and persists its cursor only after delivery.
// CaughtUp decides whether a watermark ends consumption; false keeps reading.
// Others, when set, sees the records a frame skipped before it moves the
// cursor past them; an error stops consumption without advancing.
type OutboxConsumer struct {
	Cursor     *int64
	Deliver    func(envelope.Envelope) error
	SaveCursor func(int64) error
	CaughtUp   func() (bool, error)
	Others     func(map[string]int) error

	// OutboxID names the outbox the cursor belongs to, empty when none is saved.
	OutboxID string
	// SaveOutboxID saves that name, or forgets it when empty. Without it the
	// name is not tracked.
	SaveOutboxID func(string) error
}

// Consume reads complete frames until CaughtUp requests a stop or an error occurs.
// Progress reports whether at least one cursor update was saved.
//
// A frame that refuses the cursor, or that names another outbox than the saved
// one, resets the cursor to 0 and ends consumption with an error: the next
// stream reads from the start.
func (c OutboxConsumer) Consume(r io.Reader) (idle, progressed bool, err error) {
	decode := decodeOutboxAttachmentEnvelope
	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return false, progressed, fmt.Errorf("outbox connection: %w", err)
		}
		var f outboxFrame
		if err = json.Unmarshal(line, &f); err != nil {
			return false, progressed, fmt.Errorf("outbox frame: %w", err)
		}
		if f.InvalidCursor || (f.OutboxID != "" && c.OutboxID != "" && f.OutboxID != c.OutboxID) {
			saved, err := c.reset(f.OutboxID)
			return false, progressed || saved, err
		}
		if f.OutboxID != "" && c.OutboxID == "" && c.SaveOutboxID != nil {
			if err = c.SaveOutboxID(f.OutboxID); err != nil {
				return false, progressed, err
			}
			c.OutboxID = f.OutboxID
		}
		if f.Offset < *c.Cursor {
			return false, progressed, fmt.Errorf("outbox offset moved backwards")
		}
		if len(f.Others) > 0 && c.Others != nil {
			if err = c.Others(f.Others); err != nil {
				return false, progressed, err
			}
		}
		if f.Envelope != nil {
			env, err := decode(f.Envelope)
			if err != nil {
				return false, progressed, err
			}
			if err = c.Deliver(env); err != nil {
				return false, progressed, err
			}
		} else if !f.CaughtUp {
			return false, progressed, fmt.Errorf("invalid outbox frame")
		}
		if f.Offset > *c.Cursor {
			if err = c.SaveCursor(f.Offset); err != nil {
				return false, progressed, err
			}
			*c.Cursor = f.Offset
			progressed = true
		}
		if f.CaughtUp {
			yes, err := c.CaughtUp()
			if err != nil {
				return false, progressed, err
			}
			if yes {
				return true, progressed, nil
			}
		}
	}
}

// reset moves the cursor to the start of the outbox named id and reports why.
// The cursor is saved before the name: dying in between repeats the reset,
// while the other order would keep a cursor of the earlier outbox under the new
// name. saved reports that both were, and err is then the reason for the reset.
func (c OutboxConsumer) reset(id string) (saved bool, err error) {
	was := *c.Cursor
	if err := c.SaveCursor(0); err != nil {
		return false, err
	}
	*c.Cursor = 0
	if c.SaveOutboxID != nil && id != c.OutboxID {
		if err := c.SaveOutboxID(id); err != nil {
			return false, err
		}
	}
	return true, fmt.Errorf("%w %d: reading it again from the start", ErrOutboxReset, was)
}
