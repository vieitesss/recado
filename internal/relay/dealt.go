package relay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

// dealtWith knows the messages this side has already dealt with: those in a
// local mailbox and those recorded undeliverable for the Machine. A replay of
// the Outbox skips them, whoever their recipient resolves to now. Each Relay
// process reads them when its first message arrives, and from then on only adds
// what it deals with itself.
type dealtWith struct {
	ids    map[string]string // message id to the file that holds it, nil until read
	locked []string          // mailboxes not yet read under their lock
	warned map[string]bool   // mailboxes whose damage this Relay already logged
}

// holder returns the file that shows the message id was dealt with, or "" when
// it was not. records is the Machine's undeliverable file. What cannot be read
// is logged and counts as not dealt with, so that it does not stop the Relay.
func (d *dealtWith) holder(ctx context.Context, st *store.Store, records, id string, log io.Writer, now time.Time) (string, error) {
	warn := func(err error) {
		fmt.Fprintf(log, "%s: a replay may repeat what it cannot read: %v\n", formatTime(now), err)
	}
	if d.ids == nil {
		var mailboxErrs []error
		ids, locked, err := st.MessageIDsWithLocked(func(err error) {
			mailboxErrs = append(mailboxErrs, err)
			warn(err)
		})
		if err != nil {
			return "", fmt.Errorf("read the delivered messages: %w", err)
		}
		if err := addRecorded(ids, records); err != nil {
			warn(err)
		}
		d.ids = ids
		d.locked = locked
		d.warned = make(map[string]bool)
		for _, mailbox := range locked {
			prefix := st.MailboxPath(mailbox) + ": "
			for _, mailboxErr := range mailboxErrs {
				if strings.HasPrefix(mailboxErr.Error(), prefix) {
					d.warned[mailbox] = true
					break
				}
			}
		}
	}
	if file := d.ids[id]; file != "" {
		return file, nil
	}
	for i := 0; i < len(d.locked); {
		mailbox := d.locked[i]
		damaged := func(err error) {
			d.warned[mailbox] = true
			warn(err)
		}
		if d.warned[mailbox] {
			damaged = nil
		}
		ok, read, err := st.MailboxIDsContext(ctx, mailbox, id, d.ids, damaged)
		if err != nil {
			return "", fmt.Errorf("read the delivered messages: %w", err)
		}
		if read {
			d.locked = append(d.locked[:i], d.locked[i+1:]...)
			if ok {
				return st.MailboxPath(mailbox), nil
			}
			continue
		}
		if ok {
			return st.MailboxPath(mailbox), nil
		}
		i++
	}
	return "", nil
}

// add records that the message id is now dealt with, and held by file. Before
// the ids are read there is nothing to keep: reading them finds it.
func (d *dealtWith) add(id, file string) {
	if d.ids != nil {
		d.ids[id] = file
	}
}

func addRecorded(ids map[string]string, path string) error {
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
		ids[rec.Envelope.ID] = path
	}
	return damaged
}
