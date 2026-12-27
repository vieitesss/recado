package relay

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

func TestHandleUnresolvedClearsFirstFailureAfterParking(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc := &deliver.Service{Store: st}
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	base := filepath.Join(dir, "relay", "rpi")
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	fs, err := openFailureStore(base+".undeliverable-state", io.Discard, t0)
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("sender"), addr.Address{Machine: "host", Agent: "ghost", Upstream: true}, envelope.KindMessage, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := handleUnresolved(svc, fs, "rpi", base, env, store.ErrUnknownAgent, store.ErrUnknownAgent.Error(), t0, new(dealtWith)); err == nil {
		t.Fatal("expected grace error at t0")
	}
	if err := handleUnresolved(svc, fs, "rpi", base, env, store.ErrUnknownAgent, store.ErrUnknownAgent.Error(), t0.Add(2*time.Minute), new(dealtWith)); err != nil {
		t.Fatalf("expected nil after grace, got %v", err)
	}
	raw, err := os.ReadFile(base + ".undeliverable-state")
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]time.Time
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if _, ok := state[env.ID]; ok {
		t.Fatalf("undeliverable-state still retains parked id %s: %s", env.ID, raw)
	}
}

func TestHandleUnresolvedDoesNotRepeatNoticeWhenAlreadyRecorded(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	noticeLog := filepath.Join(dir, "notices.log")
	script := filepath.Join(dir, "fake-ssh.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho NOTICE >> "+noticeLog+"\ncat >/dev/null\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	reg := &machine.Registry{
		Path:  filepath.Join(dir, "machines.jsonl"),
		Kinds: map[string]machine.Kind{"fake": func(string) []string { return []string{script} }},
	}
	if err := reg.Add("rpi", "fake", "rpi"); err != nil {
		t.Fatal(err)
	}
	svc := &deliver.Service{Store: st, Machines: reg}
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	base := filepath.Join(dir, "relay", "rpi")
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	fs, err := openFailureStore(base+".undeliverable-state", io.Discard, t0)
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("sender"), addr.Address{Machine: "host", Agent: "ghost", Upstream: true}, envelope.KindMessage, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := undeliverableRecord{Envelope: env, Reason: store.ErrUnknownAgent.Error(), Time: envelope.FormatTime(t0)}
	if appended, err := appendUndeliverable(st, base+".undeliverable", rec); err != nil {
		t.Fatal(err)
	} else if !appended {
		t.Fatal("expected new record to be appended")
	}
	if err := handleUnresolved(svc, fs, "rpi", base, env, store.ErrUnknownAgent, store.ErrUnknownAgent.Error(), t0, new(dealtWith)); err == nil {
		t.Fatal("expected grace error at t0")
	}
	if err := handleUnresolved(svc, fs, "rpi", base, env, store.ErrUnknownAgent, store.ErrUnknownAgent.Error(), t0.Add(2*time.Minute), new(dealtWith)); err != nil {
		t.Fatalf("expected nil after grace, got %v", err)
	}
	raw, err := os.ReadFile(noticeLog)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if count := strings.Count(string(raw), "NOTICE"); count != 0 {
		t.Fatalf("already recorded message sent %d notices:\n%s", count, raw)
	}
}

func TestOpenFailureStoreTreatsCorruptStateAsEmpty(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rpi.undeliverable-state")
	if err := os.WriteFile(p, []byte(`{"01ABC":"2026-01-01T`), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var log bytes.Buffer
	if _, err := openFailureStore(p, &log, now); err != nil {
		t.Fatalf("corrupt state file blocked relay: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "first-failure state") {
		t.Fatalf("corrupt state log = %q, want one line explaining the reset", log.String())
	}
	var second bytes.Buffer
	fs, err := openFailureStore(p, &second, now)
	if err != nil {
		t.Fatal(err)
	}
	if second.Len() != 0 {
		t.Fatalf("reopening reset state logged %q", second.String())
	}
	first, err := fs.since("01ABC", now)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Equal(now) {
		t.Fatalf("grace first failure = %v, want restarted at %v", first, now)
	}
}
