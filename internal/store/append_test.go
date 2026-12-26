package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/vieitesss/recado/internal/envelope"
)

func TestAppendRepairsTheSyncOfANewStatePath(t *testing.T) {
	for _, tc := range []struct {
		name string
		send func(*Store, envelope.Envelope) error
		file string
	}{
		{name: "mailbox", file: "mail/sub-1/inbox.jsonl", send: func(s *Store, env envelope.Envelope) error {
			_, err := s.Append("sub-1", env, false)
			return err
		}},
		{name: "outbox", file: "outbox.jsonl", send: (*Store).AppendOutbox},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), ".local", "state", "recado")
			// An earlier writer made the state path without syncing its
			// parents.
			if err := os.MkdirAll(root, DirMode); err != nil {
				t.Fatal(err)
			}
			s, err := Open(root)
			if err != nil {
				t.Fatal(err)
			}
			var synced []string
			s.Fsync = func(f *os.File) error {
				rel, err := filepath.Rel(root, f.Name())
				if err != nil {
					t.Fatal(err)
				}
				synced = append(synced, filepath.ToSlash(rel))
				return nil
			}
			if err := tc.send(s, message(ulidA, "first")); err != nil {
				t.Fatal(err)
			}
			want := []string{tc.file}
			if tc.name == "mailbox" {
				want = append(want, "mail/sub-1", "mail")
			}
			want = append(want, ".", "..", "../..", "../../..")
			if !slices.Equal(synced, want) {
				t.Fatalf("the first append synced %q, want %q", synced, want)
			}
		})
	}
}

func TestMessageWriteThatStoresPartOfTheLineLeavesTheFileAsItWas(t *testing.T) {
	for _, tc := range []struct {
		file string
		send func(*Store, envelope.Envelope) error
	}{
		{file: "mail/sub-1/inbox.jsonl", send: func(s *Store, env envelope.Envelope) error {
			return appendTo(s, "sub-1", env)
		}},
		{file: "outbox.jsonl", send: (*Store).AppendOutbox},
	} {
		t.Run(tc.file, func(t *testing.T) {
			s, root := open(t)
			if err := tc.send(s, message(ulidA, "first")); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, filepath.FromSlash(tc.file))
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			errDiskFull := errors.New("disk full")
			s.write = func(f *os.File, data []byte) (int, error) {
				n, err := f.Write(data[:len(data)/2])
				if err != nil {
					return n, err
				}
				return n, errDiskFull
			}

			if err := tc.send(s, message(ulidB, "second")); !errors.Is(err, errDiskFull) {
				t.Fatalf("send = %v, want the write's error", err)
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, before) {
				t.Fatalf("%s holds %q (%v) after the failed write, want %q", tc.file, got, err, before)
			}
		})
	}
}

func TestCannotSyncAcceptsEOPNOTSUPP(t *testing.T) {
	if !cannotSync(syscall.EOPNOTSUPP) {
		t.Fatal("cannotSync rejected EOPNOTSUPP")
	}
}
