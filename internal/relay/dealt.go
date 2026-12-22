package relay

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

// dealtWith knows the messages this side has already dealt with: those in a
// local mailbox and those recorded undeliverable for the Machine. A replay of
// the Outbox skips them, whoever their recipient resolves to now. Each Relay
// process reads them when its first message arrives, and from then on only adds
// what it deals with itself.
type dealtWith struct {
	ids map[string]bool // nil until read
}

// has reports whether the message id was dealt with. records is the Machine's
// undeliverable file. What cannot be read is logged and counts as not dealt
// with, so that it does not stop the Relay.
func (d *dealtWith) has(st *store.Store, records, id string, log io.Writer, now time.Time) (bool, error) {
	if d.ids == nil {
		damaged := func(err error) {
			fmt.Fprintf(log, "%s: a replay may repeat what it cannot read: %v\n", now.UTC().Format(time.RFC3339), err)
		}
		ids, err := st.MessageIDs(damaged)
		if err != nil {
			return false, fmt.Errorf("read the delivered messages: %w", err)
		}
		if err := addRecorded(ids, records); err != nil {
			damaged(err)
		}
		d.ids = ids
	}
	return d.ids[id], nil
}

// add records that the message id is now dealt with. Before the ids are read
// there is nothing to keep: reading them finds it.
func (d *dealtWith) add(id string) {
	if d.ids != nil {
		d.ids[id] = true
	}
}

func addRecorded(ids map[string]bool, path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	var damaged error
	for rec, err := range undeliverableRecords(f) {
		if err != nil {
			damaged = fmt.Errorf("%s: %w", path, err)
			continue
		}
		ids[rec.Envelope.ID] = true
	}
	return damaged
}
