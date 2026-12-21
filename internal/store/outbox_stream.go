package store

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"

	"github.com/vieitesss/recado/internal/envelope"
)

type outboxFrame struct {
	Offset   int64           `json:"offset"`
	Envelope json.RawMessage `json:"envelope,omitempty"`
	CaughtUp bool            `json:"caught_up,omitempty"`
	Others   map[string]int  `json:"others,omitempty"`
}

// WriteOutboxBatch emits the complete records for names after the given
// offset. A watermark, when requested, covers all complete lines, including
// those for other names. JSON frames name the records skipped before them in
// others. Non-JSON output contains envelopes only, without watermarks.
func (s *Store) WriteOutboxBatch(w io.Writer, after int64, names []string, jsonOutput, watermark bool) (int64, error) {
	batch, err := s.ReadOutbox(after, names)
	if err != nil {
		return after, err
	}
	enc := json.NewEncoder(w)
	for _, record := range batch.Records {
		if !jsonOutput {
			err = enc.Encode(record.Envelope)
		} else {
			var raw []byte
			raw, err = json.Marshal(record.Envelope)
			if err == nil {
				err = enc.Encode(outboxFrame{Offset: record.Offset, Envelope: raw, Others: record.Others})
			}
		}
		if err != nil {
			return after, err
		}
	}
	if jsonOutput && watermark {
		if err := enc.Encode(outboxFrame{Offset: batch.End, CaughtUp: true, Others: batch.Others}); err != nil {
			return after, err
		}
	}
	return batch.End, nil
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
		if len(f.Others) > 0 && c.Others != nil {
			if err = c.Others(f.Others); err != nil {
				return false, progressed, err
			}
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
