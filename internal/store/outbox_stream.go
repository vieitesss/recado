package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/vieitesss/recado/internal/envelope"
)

type outboxFrame struct {
	Offset   int64           `json:"offset"`
	Envelope json.RawMessage `json:"envelope,omitempty"`
	CaughtUp bool            `json:"caught_up,omitempty"`
	OutboxID string          `json:"outbox_id,omitempty"`
	// InvalidCursor refuses the reader's cursor. Such a frame stays at offset 0
	// with no envelope and no watermark, which a reader that does not know the
	// field rejects.
	InvalidCursor bool `json:"invalid_cursor,omitempty"`
}

// ErrOutboxCursorRefused reports that the frames written refuse the cursor.
var ErrOutboxCursorRefused = errors.New("outbox cursor refused")

// WriteOutboxBatch emits the complete records for host after the given offset.
// A watermark, when requested, covers all complete lines, including other hosts.
// Non-JSON output contains envelopes only, without watermarks.
//
// JSON output with watermarks is what a relay follows: each frame names the
// outbox, and a cursor past the end or off a line boundary is answered with a
// frame and ErrOutboxCursorRefused.
func (s *Store) WriteOutboxBatch(w io.Writer, after int64, host string, jsonOutput, watermark bool) (int64, error) {
	follow := jsonOutput && watermark
	records, end, id, err := s.ReadOutbox(after, host)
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
	for _, record := range records {
		if !jsonOutput {
			err = enc.Encode(record.Envelope)
		} else {
			var raw []byte
			raw, err = json.Marshal(record.Envelope)
			if err == nil {
				err = enc.Encode(outboxFrame{Offset: record.Offset, Envelope: raw, OutboxID: id})
			}
		}
		if err != nil {
			return after, err
		}
	}
	if follow {
		if err := enc.Encode(outboxFrame{Offset: end, CaughtUp: true, OutboxID: id}); err != nil {
			return after, err
		}
	}
	return end, nil
}

// OutboxConsumer delivers a stream and persists its cursor only after delivery.
// CaughtUp decides whether a watermark ends consumption; false keeps reading.
type OutboxConsumer struct {
	Cursor     *int64
	Deliver    func(envelope.Envelope) error
	SaveCursor func(int64) error
	CaughtUp   func() (bool, error)
}

// Consume reads complete frames until CaughtUp requests a stop or an error occurs.
// Progress reports whether at least one cursor update was saved.
func (c OutboxConsumer) Consume(r io.Reader) (idle, progressed bool, err error) {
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
		if f.Offset < *c.Cursor {
			return false, progressed, fmt.Errorf("outbox offset moved backwards")
		}
		if f.Envelope != nil {
			env, err := envelope.Decode(f.Envelope)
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
