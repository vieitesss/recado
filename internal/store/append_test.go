package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vieitesss/recado/internal/envelope"
)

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
