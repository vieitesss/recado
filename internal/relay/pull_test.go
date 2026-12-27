package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// pullRig drives pull against a remote outbox through a scripted transport,
// which streams the outbox from the cursor and keeps what is sent back.
type pullRig struct {
	remote, local   *store.Store
	svc             *deliver.Service
	dir, base       string
	log             *os.File
	cursor          int64
	dealt           dealtWith // one Relay process's, until newRelay
	wire, delivered string
}

func newPullRig(t testing.TB) *pullRig {
	t.Helper()
	dir := t.TempDir()
	rig := &pullRig{
		remote:    streamStore(t),
		local:     streamStore(t),
		dir:       dir,
		base:      filepath.Join(dir, "rpi"),
		wire:      filepath.Join(dir, "wire"),
		delivered: filepath.Join(dir, "delivered"),
	}
	script := filepath.Join(dir, "fake-ssh.sh")
	body := fmt.Sprintf("#!/bin/sh\ncase \"$2\" in\noutbox) cat '%s' ;;\ndeliver) cat >> '%s' ;;\nesac\n", rig.wire, rig.delivered)
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	reg := &machine.Registry{
		Path:  filepath.Join(dir, "machines.toml"),
		Kinds: map[string]machine.Kind{"fake": func(string) []string { return []string{script} }},
	}
	if err := reg.Add("rpi", "fake", "rpi"); err != nil {
		t.Fatal(err)
	}
	// Run makes sure there is an id before it pulls.
	if _, err := reg.SelfID(); err != nil {
		t.Fatal(err)
	}
	rig.svc = &deliver.Service{Store: rig.local, Machines: reg}
	log, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	rig.log = log
	return rig
}

// pull runs one pull at the given time and reports whether it caught up.
func (rig *pullRig) pull(t testing.TB, at time.Time) (bool, error) {
	t.Helper()
	var wire bytes.Buffer
	_, err := rig.remote.WriteOutboxBatch(&wire, rig.cursor, []string{"host"}, true, true, true, true)
	if err != nil && !errors.Is(err, store.ErrOutboxCursorRefused) {
		t.Fatal(err)
	}
	if err := os.WriteFile(rig.wire, wire.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return rig.run(t, at)
}

// names are those of an installation whose id is "host".
func (rig *pullRig) names(at time.Time) *upstreamNames {
	return &upstreamNames{
		id: "host", machine: "rpi", log: rig.log,
		hostname: func() (string, error) { return "host", nil },
		now:      func() time.Time { return at },
	}
}

// run pulls whatever the transport now holds.
func (rig *pullRig) run(t testing.TB, at time.Time) (bool, error) {
	t.Helper()
	caughtUp := func() (bool, error) { return true, nil }
	p := &puller{
		svc: rig.svc, machine: "rpi", names: rig.names(at), base: rig.base,
		cursor: rig.cursor, dealt: &rig.dealt, log: rig.log,
		now: func() time.Time { return at },
	}
	done, _, err := p.pull(context.Background(), rig.log, caughtUp)
	rig.cursor = p.cursor
	return done, err
}

func (rig *pullRig) bodies(t *testing.T, agent string) []string {
	t.Helper()
	messages, err := rig.local.Messages(agent)
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, m := range messages {
		bodies = append(bodies, m.Envelope.Body)
	}
	return bodies
}

func (rig *pullRig) records(t *testing.T) []undeliverableRecord {
	t.Helper()
	return jsonLines[undeliverableRecord](t, rig.base+".undeliverable")
}

// notices are the envelopes sent back to the remote machine.
func (rig *pullRig) notices(t *testing.T) []envelope.Envelope {
	t.Helper()
	return jsonLines[envelope.Envelope](t, rig.delivered)
}

func jsonLines[T any](t *testing.T, path string) []T {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var values []T
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var v T
		if err := dec.Decode(&v); errors.Is(err, io.EOF) {
			return values
		} else if err != nil {
			t.Fatal(err)
		}
		values = append(values, v)
	}
}

func recordedIDs(records []undeliverableRecord) []string {
	var ids []string
	for _, r := range records {
		ids = append(ids, r.Envelope.ID)
	}
	return ids
}

func TestPullKeepsRecordingAfterAnUndeliverableMessageOverOneMiB(t *testing.T) {
	rig := newPullRig(t)
	if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	big := appendStreamMessageTo(t, rig.remote, "host", "ghost", strings.Repeat("x", 1<<20))
	second := appendStreamMessageTo(t, rig.remote, "host", "phantom", "second")
	appendStreamMessage(t, rig.remote, "host", "after")
	want := []string{big.ID, second.ID}

	// Each undeliverable message waits out its own grace period, then the
	// outbox drains. A new Relay replaying from the start waits for none.
	t0 := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, at := range []time.Time{t0, t0.Add(undeliverableGrace)} {
		if _, err := rig.pull(t, at); !errors.Is(err, store.ErrUnknownAgent) {
			t.Fatalf("pull at %v = %v, want a grace period error", at.Sub(t0), err)
		}
	}
	for _, at := range []time.Time{t0.Add(2 * undeliverableGrace), t0.Add(time.Hour)} {
		if done, err := rig.pull(t, at); err != nil || !done {
			t.Fatalf("pull at %v done=%v err=%v, want caught up", at.Sub(t0), done, err)
		}
		if got := rig.bodies(t, "manager"); !slices.Equal(got, []string{"after"}) {
			t.Fatalf("manager got %q, want the message behind the undeliverable ones", got)
		}
		if got := recordedIDs(rig.records(t)); !slices.Equal(got, want) {
			t.Fatalf("recorded %v, want %v once each", got, want)
		}
		if got := len(rig.notices(t)); got != 2 {
			t.Fatalf("%d notices, want one per undeliverable message", got)
		}
		rig.cursor = 0
		rig.newRelay()
	}
}

// ambiguousReviewers registers two live agents sharing the name "reviewer".
func ambiguousReviewers(t *testing.T, st *store.Store) {
	t.Helper()
	for _, id := range []string{"reviewer-one", "reviewer-two"} {
		if err := st.Register(store.Agent{ID: id, Name: "reviewer", CWD: "/work/" + id + "-dir", PID: os.Getpid()}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPullMovesPastAnAmbiguousRecipientAfterGrace(t *testing.T) {
	rig := newPullRig(t)
	if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	ambiguousReviewers(t, rig.local)
	stuck := appendStreamMessageTo(t, rig.remote, "host", "reviewer", "stuck")
	appendStreamMessage(t, rig.remote, "host", "next")

	t0 := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, at := range []time.Time{t0, t0.Add(undeliverableGrace - time.Second)} {
		if _, err := rig.pull(t, at); !errors.Is(err, store.ErrAmbiguousName) {
			t.Fatalf("pull within grace = %v, want ambiguous name", err)
		}
	}
	if got := rig.bodies(t, "manager"); got != nil {
		t.Fatalf("manager got %q within the grace period", got)
	}
	if done, err := rig.pull(t, t0.Add(undeliverableGrace)); err != nil || !done {
		t.Fatalf("pull after grace done=%v err=%v, want caught up", done, err)
	}

	if got := rig.bodies(t, "manager"); !slices.Equal(got, []string{"next"}) {
		t.Fatalf("manager got %q, want the next message", got)
	}
	records := rig.records(t)
	if !slices.Equal(recordedIDs(records), []string{stuck.ID}) || !strings.Contains(records[0].Reason, "ambiguous agent name") {
		t.Fatalf("records = %+v, want %s with the cause", records, stuck.ID)
	}
	notices := rig.notices(t)
	if len(notices) != 1 {
		t.Fatalf("notices = %+v, want one", notices)
	}
	n := notices[0]
	if n.Kind != envelope.KindUndeliverable || n.To.String() != "recado://local/worker" || !strings.Contains(n.Body, stuck.ID) || !strings.Contains(n.Body, "ambiguous agent name") {
		t.Fatalf("notice = %+v", n)
	}
	agents, _, err := rig.local.List(nil)
	if err != nil {
		t.Fatal(err)
	}
	told := 0
	for _, a := range agents {
		if a.Name != "reviewer" {
			continue
		}
		told++
		if a.CWD == "" || !strings.Contains(records[0].Reason, a.CWD) {
			t.Errorf("record = %q, want the directory %q of %s", records[0].Reason, a.CWD, a.ID)
		}
		for _, private := range []string{a.ID, a.CWD} {
			if strings.Contains(n.Body, private) {
				t.Errorf("notice tells the other machine %q: %s", private, n.Body)
			}
		}
	}
	if told != 2 {
		t.Fatalf("%d agents named reviewer, want 2", told)
	}
}

func TestPullDeliversOnceWhenAnAmbiguousNameBecomesUniqueWithinGrace(t *testing.T) {
	rig := newPullRig(t)
	ambiguousReviewers(t, rig.local)
	appendStreamMessageTo(t, rig.remote, "host", "reviewer", "review this")

	t0 := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := rig.pull(t, t0); !errors.Is(err, store.ErrAmbiguousName) {
		t.Fatalf("first pull = %v, want ambiguous name", err)
	}
	// The relay logs how long the message has waited.
	if _, err := rig.pull(t, t0.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), "(age 1m0s)") {
		t.Fatalf("pull within grace = %v, want the age of the blocked message", err)
	}
	if err := rig.local.Register(store.Agent{ID: "reviewer-two", Name: "reviewer"}); err != nil {
		t.Fatal(err)
	}
	// The second pull is past the grace period, with nothing left to park.
	for _, at := range []time.Time{t0.Add(undeliverableGrace - time.Second), t0.Add(time.Hour)} {
		if done, err := rig.pull(t, at); err != nil || !done {
			t.Fatalf("pull done=%v err=%v, want caught up", done, err)
		}
	}

	if got := rig.bodies(t, "reviewer-one"); !slices.Equal(got, []string{"review this"}) {
		t.Fatalf("reviewer-one got %q, want the message once", got)
	}
	if got := rig.bodies(t, "reviewer-two"); got != nil {
		t.Fatalf("gone reviewer got %q", got)
	}
	if records, notices := rig.records(t), rig.notices(t); records != nil || notices != nil {
		t.Fatalf("records = %+v, notices = %+v; want none", records, notices)
	}
}

func TestPullMovesPastAnOverlongRecipientAfterGrace(t *testing.T) {
	rig, fake := bossRig(t)
	long := strings.Repeat("a", 300)
	stuck := appendStreamMessageTo(t, rig.remote, "host", long, "stuck")
	appendStreamMessageTo(t, rig.remote, "host", "boss", "next")

	if _, err := rig.pull(t, t0); !errors.Is(err, store.ErrUnknownAgent) {
		t.Fatalf("pull within grace = %v, want unknown agent", err)
	}
	if done, err := rig.pull(t, t0.Add(undeliverableGrace)); err != nil || !done {
		t.Fatalf("pull after grace done=%v err=%v, want caught up", done, err)
	}
	if got := rig.bodies(t, bossID); !slices.Equal(got, []string{"next"}) {
		t.Fatalf("boss got %q, want the message behind the overlong recipient", got)
	}
	records := rig.records(t)
	if !slices.Equal(recordedIDs(records), []string{stuck.ID}) || !strings.Contains(records[0].Reason, "unknown agent") {
		t.Fatalf("records = %+v, want %s with unknown agent", records, stuck.ID)
	}
	notices := rig.notices(t)
	if len(notices) != 1 || notices[0].Kind != envelope.KindUndeliverable || !strings.Contains(notices[0].Body, "unknown agent") {
		t.Fatalf("notices = %+v, want one undeliverable notice", notices)
	}
	if strings.Contains(notices[0].Body, rig.local.Root()) {
		t.Fatalf("notice leaks a local path: %s", notices[0].Body)
	}
	nothingRepeated(t, rig, fake, 1, 1)
}

func TestPullMovesPastADamagedRecipientAfterGrace(t *testing.T) {
	rig, fake := bossRig(t)
	damaged := filepath.Join(rig.local.Root(), "agents", "broken-77.json")
	if err := os.WriteFile(damaged, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	stuck := appendStreamMessageTo(t, rig.remote, "host", "broken-77", "stuck")
	appendStreamMessageTo(t, rig.remote, "host", "boss", "next")

	if _, err := rig.pull(t, t0); err == nil {
		t.Fatal("pull within grace delivered past the damaged registry entry")
	}
	if done, err := rig.pull(t, t0.Add(undeliverableGrace)); err != nil || !done {
		t.Fatalf("pull after grace done=%v err=%v, want caught up", done, err)
	}
	if got := rig.bodies(t, bossID); !slices.Equal(got, []string{"next"}) {
		t.Fatalf("boss got %q, want the message behind the damaged recipient", got)
	}
	records := rig.records(t)
	if !slices.Equal(recordedIDs(records), []string{stuck.ID}) || !strings.Contains(records[0].Reason, "damaged") {
		t.Fatalf("records = %+v, want %s recorded as damaged", records, stuck.ID)
	}
	notices := rig.notices(t)
	if len(notices) != 1 || notices[0].Kind != envelope.KindUndeliverable || !strings.Contains(notices[0].Body, "damaged") {
		t.Fatalf("notices = %+v, want one undeliverable notice", notices)
	}
	for _, private := range []string{rig.local.Root(), "agents/", "broken-77.json"} {
		if strings.Contains(notices[0].Body, private) {
			t.Fatalf("notice tells the other machine %q: %s", private, notices[0].Body)
		}
	}
	nothingRepeated(t, rig, fake, 1, 1)
}

func TestPullDeliversToADamagedRecipientRepairedWithinGrace(t *testing.T) {
	rig, fake := bossRig(t)
	damaged := filepath.Join(rig.local.Root(), "agents", "broken-77.json")
	if err := os.WriteFile(damaged, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	appendStreamMessageTo(t, rig.remote, "host", "broken-77", "heal")
	appendStreamMessageTo(t, rig.remote, "host", "boss", "after")

	if _, err := rig.pull(t, t0); err == nil {
		t.Fatal("pull delivered to the damaged registry entry")
	}
	register(t, rig, "broken-77", "healer")
	if done, err := rig.pull(t, t0.Add(time.Minute)); err != nil || !done {
		t.Fatalf("pull after repair done=%v err=%v, want caught up", done, err)
	}
	if got := rig.bodies(t, "broken-77"); !slices.Equal(got, []string{"heal"}) {
		t.Fatalf("healed agent got %q", got)
	}
	if got := rig.bodies(t, bossID); !slices.Equal(got, []string{"after"}) {
		t.Fatalf("boss got %q", got)
	}
	if records, notices := rig.records(t), rig.notices(t); records != nil || notices != nil {
		t.Fatalf("records = %+v, notices = %+v; want none", records, notices)
	}
	nothingRepeated(t, rig, fake, 2, 0)
}

func TestPullKeepsBlockingOnAnErrorThatIsNotAnUnresolvedRecipient(t *testing.T) {
	rig := newPullRig(t)
	if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	upstream, err := addr.Parse("recado+upstream://host/manager")
	if err != nil {
		t.Fatal(err)
	}
	invalid, err := envelope.New(addr.Address{Machine: "other", Agent: "worker"}, upstream, envelope.KindMessage, "bad", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.remote.AppendOutbox(invalid); err != nil {
		t.Fatal(err)
	}
	appendStreamMessageTo(t, rig.remote, "host", "manager", "behind")

	for _, at := range []time.Time{t0, t0.Add(undeliverableGrace), t0.Add(time.Hour)} {
		if _, err := rig.pull(t, at); err == nil || !strings.Contains(err.Error(), "invalid remote sender") {
			t.Fatalf("pull at %v = %v, want the invalid remote sender error", at.Sub(t0), err)
		}
	}
	if got := rig.bodies(t, "manager"); got != nil {
		t.Fatalf("manager got %q behind a non-unresolved failure", got)
	}
	if rig.cursor != 0 {
		t.Fatalf("cursor = %d, want it still at 0", rig.cursor)
	}
	if records, notices := rig.records(t), rig.notices(t); records != nil || notices != nil {
		t.Fatalf("records = %+v, notices = %+v; want none", records, notices)
	}
}

// A notice produced by undeliverable.go goes out through the command prefix
// to the machine that sent the message, and enrolls nobody because it is a
// notice rather than a new send.
func TestPullNoticeToCommandPrefixMachineAddsNoSender(t *testing.T) {
	rig := newPullRig(t)
	appendStreamMessageTo(t, rig.remote, "host", "ghost", "stuck")

	if _, err := rig.pull(t, t0); !errors.Is(err, store.ErrUnknownAgent) {
		t.Fatalf("pull within grace = %v, want unknown agent", err)
	}
	if done, err := rig.pull(t, t0.Add(undeliverableGrace)); err != nil || !done {
		t.Fatalf("pull after grace done=%v err=%v, want caught up", done, err)
	}
	notices := rig.notices(t)
	if len(notices) != 1 || notices[0].Kind != envelope.KindUndeliverable {
		t.Fatalf("notices = %+v, want one undeliverable notice", notices)
	}
	if data, err := os.ReadFile(rig.base + ".senders"); err == nil {
		t.Fatalf("notice added Senders to the command-prefix machine: %q", data)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
