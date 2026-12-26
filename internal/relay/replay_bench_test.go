package relay

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

func BenchmarkPullReplaysDeliveredMailbox(b *testing.B) {
	rig := newPullRig(b)
	const messages = 3000
	to, err := addr.Parse("recado+upstream://host/boss")
	if err != nil {
		b.Fatal(err)
	}
	var outbox, inbox bytes.Buffer
	for i := range messages {
		env, err := envelope.New(addr.Local("worker"), to, envelope.KindMessage, fmt.Sprintf("message %d", i), nil)
		if err != nil {
			b.Fatal(err)
		}
		line, err := env.Line()
		if err != nil {
			b.Fatal(err)
		}
		outbox.Write(line)
		inbox.Write(line)
	}
	if err := os.WriteFile(filepath.Join(rig.remote.Root(), "outbox.jsonl"), outbox.Bytes(), store.FileMode); err != nil {
		b.Fatal(err)
	}
	mailbox := filepath.Join(rig.local.Root(), "mail", bossID)
	if err := os.MkdirAll(mailbox, store.DirMode); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mailbox, "inbox.jsonl"), inbox.Bytes(), store.FileMode); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for range b.N {
		if err := os.Remove(rig.base + ".cursor"); err != nil && !errors.Is(err, os.ErrNotExist) {
			b.Fatal(err)
		}
		rig.cursor = 0
		rig.newRelay()
		if done, err := rig.pull(b, t0); err != nil || !done {
			b.Fatalf("pull done=%v err=%v, want caught up", done, err)
		}
	}
}
