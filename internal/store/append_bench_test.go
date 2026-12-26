package store

import (
	"path/filepath"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

// BenchmarkAppendSynced measures the time of a send: Store.Append, with each
// append synced to disk.
func BenchmarkAppendSynced(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "state"))
	if err != nil {
		b.Fatal(err)
	}
	from, to := addr.Local("asker"), addr.Local("sub-1")
	for b.Loop() {
		env, err := envelope.New(from, to, envelope.KindMessage, "a message", nil)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := s.Append("sub-1", env, false); err != nil {
			b.Fatal(err)
		}
	}
}
