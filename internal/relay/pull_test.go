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
	wire, delivered string
}

func newPullRig(t *testing.T) *pullRig {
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
func (rig *pullRig) pull(t *testing.T, at time.Time) (bool, error) {
	t.Helper()
	var wire bytes.Buffer
	if _, err := rig.remote.WriteOutboxBatch(&wire, rig.cursor, "host", true, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rig.wire, wire.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	caughtUp := func() (bool, error) { return true, nil }
	done, _, err := pull(context.Background(), rig.svc, "rpi", "host", rig.base, &rig.cursor, rig.log, caughtUp, func() time.Time { return at })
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
	// outbox drains. A replay from the start must record neither again.
	start := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, replay := range []time.Duration{0, time.Hour} {
		rig.cursor = 0
		t0 := start.Add(replay)
		for _, at := range []time.Time{t0, t0.Add(undeliverableGrace)} {
			if _, err := rig.pull(t, at); !errors.Is(err, store.ErrUnknownAgent) {
				t.Fatalf("pull at %v = %v, want a grace period error", at.Sub(start), err)
			}
		}
		if done, err := rig.pull(t, t0.Add(2*undeliverableGrace)); err != nil || !done {
			t.Fatalf("last pull done=%v err=%v, want caught up", done, err)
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
	}
}
