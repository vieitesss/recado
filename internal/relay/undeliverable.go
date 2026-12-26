package relay

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/atomicfile"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

const undeliverableGrace = 2 * time.Minute

type undeliverableRecord struct {
	Envelope envelope.Envelope `json:"envelope"`
	Reason   string            `json:"reason"`
	Time     string            `json:"time"`
}

// failureStore holds the first failure time of each blocked message id under
// the Machine's relay state, so the grace period survives a Relay restart.
type failureStore struct {
	path  string
	first map[string]time.Time
}

// openFailureStore resets a state file that does not parse, so only the Relay
// that owns it may call it.
func openFailureStore(path string, log io.Writer, now time.Time) (*failureStore, error) {
	first, corrupt, err := readFailures(path)
	if err != nil {
		return nil, err
	}
	s := &failureStore{path: path, first: first}
	if corrupt != nil {
		if log != nil {
			fmt.Fprintf(log, "%s: relay first-failure state %s: %v; treating as empty\n", now.UTC().Format(time.RFC3339), path, corrupt)
		}
		if err := s.save(); err != nil {
			return nil, fmt.Errorf("reset relay first-failure state: %w", err)
		}
	}
	return s, nil
}

// readFailures returns the first failure times in path, changing nothing. They
// are none if the file is missing or empty, and if it does not parse, which
// corrupt then says.
func readFailures(path string) (first map[string]time.Time, corrupt, err error) {
	none := map[string]time.Time{}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return none, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return none, nil, nil
	}
	if err := json.Unmarshal(data, &first); err != nil {
		return none, err, nil
	}
	if first == nil {
		first = none
	}
	return first, nil, nil
}

func (s *failureStore) since(id string, now time.Time) (time.Time, error) {
	if first, ok := s.first[id]; ok {
		return first, nil
	}
	s.first[id] = now.UTC()
	if err := s.save(); err != nil {
		delete(s.first, id)
		return time.Time{}, err
	}
	return now.UTC(), nil
}

func (s *failureStore) clear(id string) error {
	if _, ok := s.first[id]; !ok {
		return nil
	}
	delete(s.first, id)
	return s.save()
}

func (s *failureStore) save() error {
	data, err := json.Marshal(s.first)
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path, data, store.FileMode)
}

func handleUnresolved(svc *deliver.Service, failures *failureStore, machine, base string, env envelope.Envelope, cause error, now time.Time, dealt *dealtWith) error {
	first, err := failures.since(env.ID, now)
	if err != nil {
		return fmt.Errorf("%w: save first failure: %v", cause, err)
	}
	age := now.Sub(first)
	if age < undeliverableGrace {
		if age < 0 {
			age = 0
		}
		return fmt.Errorf("%w: message %s to %s (age %s)", cause, env.ID, env.To, age.Truncate(time.Second))
	}
	rec := undeliverableRecord{
		Envelope: env,
		Reason:   cause.Error(),
		Time:     envelope.FormatTime(now),
	}
	if len(env.Attachments) > 0 {
		names := make([]envelope.Attachment, len(env.Attachments))
		for i, a := range env.Attachments {
			names[i] = envelope.Attachment{Name: a.Name}
		}
		rec.Envelope.Attachments = names
	}
	appended, err := appendUndeliverable(svc.Store, base+".undeliverable", rec)
	if err != nil {
		return fmt.Errorf("record undeliverable %s: %w", env.ID, err)
	}
	dealt.add(env.ID, base+".undeliverable")
	if appended && env.Kind != envelope.KindUndeliverable {
		notice, err := undeliverableNotice(env, machine, noticeReason(env, cause), now)
		if err == nil {
			_, _ = svc.Deliver(notice)
		}
	}
	if err := failures.clear(env.ID); err != nil {
		return fmt.Errorf("%w: clear first failure: %v", cause, err)
	}
	return nil
}

// deliverRecordedNotice sends the notice of a message that is recorded
// undeliverable but still listed as failing: a Relay killed between the two
// leaves that state, and the message is then skipped on replay. Sending the
// notice twice is accepted; never sending it is not.
func deliverRecordedNotice(svc *deliver.Service, failures *failureStore, machine, base string, env envelope.Envelope, now time.Time) error {
	if env.Kind == envelope.KindUndeliverable {
		return nil
	}
	if _, ok := failures.first[env.ID]; !ok {
		return nil
	}
	rec, found, err := findUndeliverable(base+".undeliverable", env.ID)
	if err != nil || !found {
		return err
	}
	notice, err := undeliverableNotice(env, machine, recordedNoticeReason(env, rec.Reason), now)
	if err == nil {
		_, _ = svc.Deliver(notice)
	}
	return nil
}

func findUndeliverable(path, id string) (undeliverableRecord, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return undeliverableRecord{}, false, nil
	}
	if err != nil {
		return undeliverableRecord{}, false, err
	}
	for rec, err := range undeliverableRecords(bytes.NewReader(data)) {
		if err != nil {
			continue
		}
		if rec.Envelope.ID == id {
			return rec, true, nil
		}
	}
	return undeliverableRecord{}, false, nil
}

func noticeReason(env envelope.Envelope, cause error) string {
	if errors.Is(cause, store.ErrAmbiguousName) {
		return ambiguousNoticeReason(env)
	}
	var damaged *store.DamagedError
	if errors.As(cause, &damaged) {
		return damagedNoticeReason(env)
	}
	return cause.Error()
}

func recordedNoticeReason(env envelope.Envelope, reason string) string {
	switch {
	case strings.HasPrefix(reason, store.ErrAmbiguousName.Error()):
		return ambiguousNoticeReason(env)
	case strings.HasPrefix(reason, "damaged registry entry:"):
		return damagedNoticeReason(env)
	default:
		return reason
	}
}

func ambiguousNoticeReason(env envelope.Envelope) string {
	// The cause lists local agents and their directories, which are not the
	// other machine's to know. The Relay's own record keeps them.
	return fmt.Sprintf("%v %q: it matches more than one agent; send to the agent's full id", store.ErrAmbiguousName, env.To.Agent)
}

func damagedNoticeReason(env envelope.Envelope) string {
	// The cause names the local registry file, which is not the other
	// machine's to know. The Relay's own record keeps it.
	return fmt.Sprintf("the registry entry for agent %q is damaged", env.To.Agent)
}

func undeliverableNotice(env envelope.Envelope, machine, reason string, now time.Time) (envelope.Envelope, error) {
	body := fmt.Sprintf("Message %s to %s is undeliverable: %s", env.ID, env.To, reason)
	notice, err := envelope.New(
		addr.Local(env.To.Agent),
		addr.Address{Machine: machine, Agent: env.From.Agent},
		envelope.KindUndeliverable,
		body,
		nil,
	)
	if err != nil {
		return envelope.Envelope{}, err
	}
	notice.TS = now.UTC().Truncate(time.Millisecond)
	return notice, nil
}

func appendUndeliverable(st *store.Store, path string, rec undeliverableRecord) (bool, error) {
	f, err := store.LockFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		return false, err
	}
	defer store.Unlock(f)
	if err := store.TrimTail(f); err != nil {
		return false, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	for existing, err := range undeliverableRecords(f) {
		if err != nil {
			return false, err
		}
		if existing.Envelope.ID == rec.Envelope.ID {
			return false, st.SyncStored(path)
		}
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return false, err
	}
	if err := st.AppendLines(f, append(line, '\n'), store.Synced); err != nil {
		return false, err
	}
	return true, nil
}

// undeliverableRecords yields each whole line of r as a record, or as the error
// that reading or parsing it came to.
func undeliverableRecords(r io.Reader) iter.Seq2[undeliverableRecord, error] {
	return func(yield func(undeliverableRecord, error) bool) {
		// A record holds a whole envelope, so its line has no size limit.
		lines := bufio.NewReader(r)
		for {
			line, err := lines.ReadBytes('\n')
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				yield(undeliverableRecord{}, err)
				return
			}
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var rec undeliverableRecord
			if err := json.Unmarshal(line, &rec); err != nil {
				err = fmt.Errorf("undeliverable record: %w", err)
				if !yield(undeliverableRecord{}, err) {
					return
				}
				continue
			}
			if !yield(rec, nil) {
				return
			}
		}
	}
}

// noticeInFlight reports whether the Relay is sending an undeliverable notice:
// the one delivery that is made to another machine, so under no delivery lock,
// and not made again if cut short. Its message is past the grace period and
// already recorded undeliverable, but still listed as failing.
func (r Relay) noticeInFlight(base string) (bool, error) {
	failing, _, err := readFailures(base + ".undeliverable-state")
	if len(failing) == 0 || err != nil {
		return false, err
	}
	data, err := os.ReadFile(base + ".undeliverable")
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for rec, err := range undeliverableRecords(bytes.NewReader(data)) {
		if err != nil {
			continue
		}
		if first, ok := failing[rec.Envelope.ID]; ok && r.now().Sub(first) >= undeliverableGrace {
			return true, nil
		}
	}
	return false, nil
}
