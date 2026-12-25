package deliver

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

func TestLocalDeliveryStoresPathsWithoutCopying(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, "")
	env := f.env(t, "asker", "worker", envelope.KindQuestion, "which?", nil)
	source := filepath.Join(t.TempDir(), "notes.txt")
	env.Attachments = []envelope.Attachment{{Name: "notes.txt", Path: source, Data: []byte("payload")}}
	if _, err := f.svc.Deliver(env); err != nil {
		t.Fatal(err)
	}
	msg, err := f.st.Resolve("worker", env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.Envelope.Attachments) != 1 {
		t.Fatalf("stored attachments = %+v", msg.Envelope.Attachments)
	}
	got := msg.Envelope.Attachments[0]
	if got.Name != "notes.txt" || got.Path != source || got.Data != nil {
		t.Fatalf("stored attachment = %+v, want path only", got)
	}
	if _, err := os.Stat(filepath.Join(f.st.Root(), "files")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("same-machine delivery created files directory: err=%v", err)
	}
}

func TestIncomingAttachmentsMaterializeBeforeStoring(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, "")
	env := f.env(t, "remote", "worker", envelope.KindQuestion, "see files", nil)
	env.Attachments = []envelope.Attachment{
		{Name: "notes.txt", Data: []byte("hello\n")},
		{Name: "empty.bin", Data: []byte{}},
		{Name: "raw.bin", Data: []byte{0, 1, 2, 255}},
	}

	var synced []string
	sawAttachedBeforeStore := false
	f.st.Fsync = func(file *os.File) error {
		rel, err := filepath.Rel(f.st.Root(), file.Name())
		if err != nil {
			t.Fatal(err)
		}
		rel = filepath.ToSlash(rel)
		synced = append(synced, rel)
		if rel == "mail/worker/inbox.jsonl" {
			for _, a := range env.Attachments {
				data, err := os.ReadFile(filepath.Join(f.st.Root(), "files", env.ID, a.Name))
				if err != nil {
					t.Errorf("message synced before %s: %v", a.Name, err)
					continue
				}
				if !bytes.Equal(data, a.Data) {
					t.Errorf("%s = %v when message synced, want %v", a.Name, data, a.Data)
				}
			}
			sawAttachedBeforeStore = true
		}
		return file.Sync()
	}

	if _, err := f.svc.Deliver(env); err != nil {
		t.Fatal(err)
	}
	if !sawAttachedBeforeStore {
		t.Fatal("delivery never synced the message after writing attachments")
	}
	sawFileSync := false
	for _, name := range synced {
		if strings.HasPrefix(name, "files/") {
			sawFileSync = true
			break
		}
	}
	if !sawFileSync {
		t.Fatalf("attachments were not synced: %q", synced)
	}

	msg, err := f.st.Resolve("worker", env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.Envelope.Attachments) != 3 {
		t.Fatalf("stored attachments = %+v, want 3", msg.Envelope.Attachments)
	}
	dir := filepath.Join(f.st.Root(), "files", env.ID)
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("message files dir = %v, err=%v, want mode 700", info, err)
	}
	for i, a := range msg.Envelope.Attachments {
		if a.Name != env.Attachments[i].Name || a.Path != filepath.Join(dir, a.Name) || a.Data != nil {
			t.Errorf("stored attachment %d = %+v, want path without bytes", i, a)
		}
		path := filepath.Join(dir, a.Name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o, want 600", a.Name, info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, env.Attachments[i].Data) {
			t.Errorf("%s = %v, want %v", a.Name, data, env.Attachments[i].Data)
		}
	}
	line, err := msg.Envelope.Line()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(line), `"data"`) {
		t.Errorf("stored envelope line = %s, want no bytes", line)
	}
}

func TestIncomingAttachmentWriteFailureStoresNothingAndCleansPartialFiles(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, "")
	env := f.env(t, "remote", "worker", envelope.KindMessage, "look", nil)
	env.Attachments = []envelope.Attachment{
		{Name: "first.txt", Data: []byte("written before failure")},
		{Name: strings.Repeat("x", 300), Data: []byte("cannot be a file name")},
	}
	if _, err := f.svc.Deliver(env); err == nil {
		t.Fatal("Deliver succeeded despite an unwritable attachment name")
	}
	if _, err := f.st.Resolve("worker", env.ID); !errors.Is(err, store.ErrUnknownID) {
		t.Fatalf("failed delivery stored a message: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(f.st.Root(), "files"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("partial files remain: %v", entries)
	}
}

func TestIncomingAttachmentNameValidation(t *testing.T) {
	cases := map[string][]envelope.Attachment{
		"empty name": {{Name: "", Data: []byte("x")}},
		"dot name":   {{Name: ".", Data: []byte("x")}},
		"dotdot":     {{Name: "..", Data: []byte("x")}},
		"slash":      {{Name: "dir/file", Data: []byte("x")}},
		"backslash":  {{Name: `dir\file`, Data: []byte("x")}},
		"control":    {{Name: "bad\nname", Data: []byte("x")}},
		"case clash": {{Name: "Report.md", Data: []byte("a")}, {Name: "report.md", Data: []byte("b")}},
		"over limit": {{Name: "a.bin", Data: bytes.Repeat([]byte("a"), 3<<20)}, {Name: "b.bin", Data: bytes.Repeat([]byte("b"), (2<<20)+1)}},
	}
	for name, attachments := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateIncomingAttachments(attachments); err == nil {
				t.Fatalf("ValidateIncomingAttachments accepted %+v", attachments)
			}
			f := setup(t, false)
			f.register(t, "worker", deadPID, "")
			env := f.env(t, "remote", "worker", envelope.KindMessage, "bad", nil)
			env.Attachments = attachments
			if _, err := f.svc.Deliver(env); err == nil {
				t.Fatal("Deliver accepted invalid attachments")
			}
			if _, err := f.st.Resolve("worker", env.ID); !errors.Is(err, store.ErrUnknownID) {
				t.Fatalf("invalid attachments stored a message: %v", err)
			}
			if _, err := os.Stat(filepath.Join(f.st.Root(), "files", env.ID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid attachments wrote files: err=%v", err)
			}
		})
	}
}

func TestIncomingAttachmentRejectsAPathInsteadOfBytes(t *testing.T) {
	err := ValidateIncomingAttachments([]envelope.Attachment{{Name: "notes.txt", Path: "/tmp/other/notes.txt"}})
	if err == nil || !strings.Contains(err.Error(), "only the receiving machine decides paths") {
		t.Fatalf("ValidateIncomingAttachments = %v, want path rejection", err)
	}
}

func TestIncomingAttachmentReplacesSymlinkPathsWithoutTouchingTargets(t *testing.T) {
	for _, existing := range []string{"directory", "file"} {
		t.Run(existing, func(t *testing.T) {
			f := setup(t, false)
			f.register(t, "worker", deadPID, "")
			env := f.env(t, "remote", "worker", envelope.KindMessage, "look", nil)
			env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
			env.Attachments = []envelope.Attachment{{Name: "escape.txt", Data: []byte("inside")}}
			filesRoot := filepath.Join(f.st.Root(), "files")
			if err := os.MkdirAll(filesRoot, 0o700); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			keep := filepath.Join(outside, "keep.txt")
			if err := os.WriteFile(keep, []byte("untouched"), 0o600); err != nil {
				t.Fatal(err)
			}
			final := filepath.Join(filesRoot, env.ID)
			if existing == "directory" {
				if err := os.MkdirAll(final, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(keep, filepath.Join(final, "escape.txt")); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink(outside, final); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.Deliver(env); err != nil {
				t.Fatalf("Deliver over symlink path: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(final, "escape.txt"))
			if err != nil || string(data) != "inside" {
				t.Fatalf("incoming escape.txt = %q, err=%v, want inside", data, err)
			}
			kept, err := os.ReadFile(keep)
			if err != nil || string(kept) != "untouched" {
				t.Fatalf("symlink target was changed: %q, err=%v", kept, err)
			}
			if _, err := f.st.Resolve("worker", env.ID); err != nil {
				t.Fatalf("delivery over symlink path did not store the message: %v", err)
			}
		})
	}
}

func TestRetryAfterStoringTheMessageFailsSucceeds(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, "")
	env := f.env(t, "remote", "worker", envelope.KindMessage, "retry", nil)
	env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
	env.Attachments = []envelope.Attachment{{Name: "note.txt", Data: []byte("retry payload")}}

	failMailbox := true
	f.st.Fsync = func(file *os.File) error {
		if failMailbox {
			rel, err := filepath.Rel(f.st.Root(), file.Name())
			if err != nil {
				t.Fatal(err)
			}
			if filepath.ToSlash(rel) == "mail/worker/inbox.jsonl" {
				return errSync
			}
		}
		return file.Sync()
	}
	if _, err := f.svc.Deliver(env); !errors.Is(err, errSync) {
		t.Fatalf("first Deliver = %v, want the mailbox sync error", err)
	}
	final := filepath.Join(f.st.Root(), "files", env.ID)
	if _, err := os.Stat(final); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed store left attachment files: err=%v", err)
	}
	if _, err := f.st.Resolve("worker", env.ID); !errors.Is(err, store.ErrUnknownID) {
		t.Fatalf("failed store left a message: %v", err)
	}

	failMailbox = false
	if _, err := f.svc.Deliver(env); err != nil {
		t.Fatalf("retry after failed store: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(final, "note.txt"))
	if err != nil || string(data) != "retry payload" {
		t.Fatalf("retried note.txt = %q, err=%v, want retry payload", data, err)
	}
	if _, err := f.st.Resolve("worker", env.ID); err != nil {
		t.Fatalf("retry did not store the message: %v", err)
	}
}

func TestLookupFailureAfterWritingFilesCleansThem(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, "")
	env := f.env(t, "remote", "worker", envelope.KindMessage, "missing", nil)
	env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
	env.Attachments = []envelope.Attachment{{Name: "note.txt", Data: []byte("payload")}}
	removed := false
	f.st.Fsync = func(file *os.File) error {
		if !removed {
			rel, err := filepath.Rel(f.st.Root(), file.Name())
			if err != nil {
				t.Fatal(err)
			}
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, "files/") && strings.HasSuffix(rel, "/note.txt") {
				removed = true
				if err := os.Remove(filepath.Join(f.st.Root(), "agents", "worker.json")); err != nil {
					t.Fatal(err)
				}
			}
		}
		return file.Sync()
	}
	if _, err := f.svc.Deliver(env); !errors.Is(err, store.ErrUnknownAgent) {
		t.Fatalf("Deliver = %v, want the lookup error", err)
	}
	if !removed {
		t.Fatal("test never removed the agent during attachment writes")
	}
	final := filepath.Join(f.st.Root(), "files", env.ID)
	if _, err := os.Stat(final); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lookup failure left attachment files: err=%v", err)
	}
}

func TestDeliveryClearsLeftoverFilesFromAKilledProcess(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, "")
	env := f.env(t, "remote", "worker", envelope.KindMessage, "fresh", nil)
	env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
	env.Attachments = []envelope.Attachment{{Name: "note.txt", Data: []byte("fresh")}}
	final := filepath.Join(f.st.Root(), "files", env.ID)
	if err := os.MkdirAll(final, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(final, "note.txt"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(final, "old.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Deliver(env); err != nil {
		t.Fatalf("Deliver over a killed process's files: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(final, "note.txt"))
	if err != nil || string(data) != "fresh" {
		t.Fatalf("note.txt = %q, err=%v, want fresh", data, err)
	}
	if _, err := os.Lstat(filepath.Join(final, "old.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leftover old.txt remains: err=%v", err)
	}
	if _, err := f.st.Resolve("worker", env.ID); err != nil {
		t.Fatalf("delivery over leftover files did not store the message: %v", err)
	}
}

func TestFilesNamedByAnotherRecipientAreNeverDeleted(t *testing.T) {
	f := setup(t, false)
	f.register(t, "first", deadPID, "")
	f.register(t, "second", deadPID, "")
	env := f.env(t, "remote", "first", envelope.KindMessage, "first", nil)
	env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
	env.Attachments = []envelope.Attachment{{Name: "note.txt", Data: []byte("first")}}
	if _, err := f.svc.Deliver(env); err != nil {
		t.Fatal(err)
	}
	other := env
	other.To = addr.Local("second")
	other.Attachments = []envelope.Attachment{{Name: "note.txt", Data: []byte("second")}}
	if _, err := f.svc.Deliver(other); err == nil {
		t.Fatal("Deliver overwrote files for a message id another recipient holds")
	}
	data, err := os.ReadFile(filepath.Join(f.st.Root(), "files", env.ID, "note.txt"))
	if err != nil || string(data) != "first" {
		t.Fatalf("stored files = %q, err=%v, want first", data, err)
	}
	if _, err := f.st.Resolve("first", env.ID); err != nil {
		t.Fatalf("first recipient's message was lost: %v", err)
	}
}

func TestRepeatedMessageIDLeavesItsFilesIntact(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, "")
	env := f.env(t, "remote", "worker", envelope.KindMessage, "first", nil)
	env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
	env.Attachments = []envelope.Attachment{{Name: "note.txt", Data: []byte("first")}}
	if _, err := f.svc.Deliver(env); err != nil {
		t.Fatal(err)
	}
	repeat := env
	repeat.Attachments = []envelope.Attachment{{Name: "note.txt", Data: []byte("second")}}
	if _, err := f.svc.Deliver(repeat); err != nil {
		t.Fatalf("repeat delivery failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(f.st.Root(), "files", env.ID, "note.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "first" {
		t.Fatalf("repeat changed attachment to %q, want first", data)
	}
	if _, err := f.st.Resolve("worker", env.ID); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentRecipientsWithSameIDWaitForEachOther(t *testing.T) {
	f := setup(t, false)
	f.register(t, "agent-a", deadPID, "")
	f.register(t, "agent-b", deadPID, "")
	filesRoot := filepath.Join(f.st.Root(), "files")
	aPaused := make(chan struct{})
	releaseA := make(chan struct{})
	var paused atomic.Bool
	f.st.Fsync = func(file *os.File) error {
		if file.Name() == filesRoot && paused.CompareAndSwap(false, true) {
			close(aPaused)
			<-releaseA
		}
		return file.Sync()
	}

	msgID := envelope.NewID()
	envA := f.env(t, "sender", "agent-a", envelope.KindMessage, "for a", nil)
	envA.ID = msgID
	envA.Attachments = []envelope.Attachment{{Name: "a.txt", Data: []byte("from-a")}}
	envB := f.env(t, "sender", "agent-b", envelope.KindMessage, "for b", nil)
	envB.ID = msgID
	envB.Attachments = []envelope.Attachment{{Name: "b.txt", Data: []byte("from-b")}}

	type outcome struct {
		res Result
		err error
	}
	doneA := make(chan outcome, 1)
	go func() {
		res, err := f.svc.Deliver(envA)
		doneA <- outcome{res, err}
	}()
	<-aPaused

	doneB := make(chan outcome, 1)
	go func() {
		res, err := f.svc.Deliver(envB)
		doneB <- outcome{res, err}
	}()
	var b outcome
	bFinished := false
	select {
	case b = <-doneB:
		bFinished = true
	case <-time.After(300 * time.Millisecond):
	}
	close(releaseA)
	a := <-doneA
	if !bFinished {
		b = <-doneB
	}
	if bFinished {
		t.Errorf("recipient B finished while recipient A was still storing its files: %+v", b)
	}
	if a.err != nil {
		t.Fatalf("recipient A Deliver = %v", a.err)
	}
	if len(a.res.Message.Envelope.Attachments) != 1 {
		t.Fatalf("recipient A attachments = %+v, want 1", a.res.Message.Envelope.Attachments)
	}
	path := a.res.Message.Envelope.Attachments[0].Path
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("recipient A attachment is missing after concurrent delivery: %v", err)
	}
	if string(data) != "from-a" {
		t.Fatalf("recipient A attachment = %q, want from-a", data)
	}
	if _, err := f.st.Resolve("agent-a", msgID); err != nil {
		t.Fatalf("recipient A message was not stored: %v", err)
	}
	if b.err == nil {
		if len(b.res.Message.Envelope.Attachments) != 1 {
			t.Fatalf("recipient B attachments = %+v, want 1", b.res.Message.Envelope.Attachments)
		}
		if _, err := os.Stat(b.res.Message.Envelope.Attachments[0].Path); err != nil {
			t.Fatalf("recipient B attachment is missing: %v", err)
		}
	}
}

func TestMessagesWithoutAttachmentBytesSkipTheFilesLock(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, "")
	filesLock, err := store.LockFile(filepath.Join(f.st.Root(), "files.lock"), os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Unlock(filesLock)
	source := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(source, []byte("local"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		env  envelope.Envelope
	}{
		{
			name: "plain message",
			env:  f.env(t, "sender", "worker", envelope.KindMessage, "hello", nil),
		},
		{
			name: "same-machine attachment",
			env: func() envelope.Envelope {
				env := f.env(t, "sender", "worker", envelope.KindMessage, "look", nil)
				env.Attachments = []envelope.Attachment{{Name: "notes.txt", Path: source, Data: []byte("local")}}
				return env
			}(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() {
				_, err := f.svc.Deliver(tc.env)
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Deliver = %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("Deliver waited for the files lock without carrying attachment bytes")
			}
		})
	}
}

func TestAttachmentsToUpstreamTravelInOutbox(t *testing.T) {
	f := setup(t, false)
	to, err := addr.Parse("recado+upstream://host/agent")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "x.txt")
	if err := os.WriteFile(source, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("asker"), to, envelope.KindMessage, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	env.Attachments = []envelope.Attachment{{Name: "x.txt", Path: source, Data: []byte("payload")}}
	if _, err := f.svc.Deliver(env); err != nil {
		t.Fatalf("Deliver = %v, want attachments stored in the outbox", err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	batch, err := f.st.ReadOutbox(0, []string{"host"})
	if err != nil || len(batch.Records) != 1 {
		t.Fatalf("outbox records = %+v, err = %v", batch.Records, err)
	}
	record := batch.Records[0].Envelope
	if record.V != envelope.Version || len(record.Attachments) != 1 {
		t.Fatalf("outbox envelope v=%d attachments=%+v", record.V, record.Attachments)
	}
	got := record.Attachments[0]
	if got.Name != "x.txt" || string(got.Data) != "payload" || got.Path != "" {
		t.Fatalf("outbox attachment = %+v, want name and bytes without the local path", got)
	}
	raw, err := os.ReadFile(filepath.Join(f.st.Root(), "outbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), source) || strings.Contains(string(raw), `"path"`) {
		t.Fatalf("outbox leaked the local path: %s", raw)
	}
	if _, err := os.Stat(filepath.Join(f.st.Root(), "files")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("upstream send created files directory: err=%v", err)
	}

	f.register(t, "worker", deadPID, "")
	fromUpstream, err := addr.Parse("recado+upstream://host/asker")
	if err != nil {
		t.Fatal(err)
	}
	question, err := envelope.New(fromUpstream, addr.Local("worker"), envelope.KindQuestion, "q", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Deliver(question); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Reply(addr.Local("worker"), question.ID, "answer", envelope.Attachment{Name: "x.txt", Path: source, Data: []byte("reply")}); err != nil {
		t.Fatalf("Reply = %v, want attachment stored in the outbox", err)
	}
	batch, err = f.st.ReadOutbox(0, []string{"host"})
	if err != nil || len(batch.Records) != 2 {
		t.Fatalf("outbox records = %+v, err = %v", batch.Records, err)
	}
	reply := batch.Records[1].Envelope
	if len(reply.Attachments) != 1 || reply.Attachments[0].Name != "x.txt" || string(reply.Attachments[0].Data) != "reply" || reply.Attachments[0].Path != "" {
		t.Fatalf("reply attachment = %+v, want name and bytes without path", reply.Attachments)
	}

	plain, err := envelope.New(addr.Local("asker"), to, envelope.KindMessage, "no files", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Deliver(plain); err != nil {
		t.Fatal(err)
	}
	line, err := plain.Line()
	if err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(filepath.Join(f.st.Root(), "outbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), string(line)) {
		t.Fatalf("record without files = %s, want byte-for-byte %s", raw, line)
	}
}
