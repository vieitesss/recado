package deliver

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

var errSync = errors.New("sync failed")

// watchSyncs replaces the store's sync with saw, which is told what is synced
// by its path from the state root.
func (f *fixture) watchSyncs(t *testing.T, saw func(name string) error) {
	t.Helper()
	f.st.Fsync = func(file *os.File) error {
		name, err := filepath.Rel(f.st.Root(), file.Name())
		if err != nil {
			t.Fatal(err)
		}
		return saw(filepath.ToSlash(name))
	}
}

func (f *fixture) read(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.st.Root(), filepath.FromSlash(name)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return data
}

// sends are the two ways a send stores a message here: in a local mailbox, and
// in the outbox for an upstream machine.
var sends = []struct {
	name, to, file string
	// dirs are what else holds a new file's entry, from its own directory up.
	dirs []string
}{
	{name: "local", to: "recado://local/sub-1", file: "mail/sub-1/inbox.jsonl", dirs: []string{"mail/sub-1", "mail", ".", ".."}},
	{name: "outbox", to: "recado+upstream://host/sub-1", file: "outbox.jsonl", dirs: []string{".", ".."}},
}

func (f *fixture) envTo(t *testing.T, to, body string) envelope.Envelope {
	t.Helper()
	address, err := addr.Parse(to)
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("boss"), address, envelope.KindMessage, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestSendSucceedsOnlyAfterTheMessageIsSynced(t *testing.T) {
	for _, send := range sends {
		t.Run(send.name, func(t *testing.T) {
			f := setup(t, true)
			f.register(t, "sub-1", deadPID, "")
			env := f.envTo(t, send.to, "first")
			var synced []string
			f.watchSyncs(t, func(name string) error {
				// A sync covers only what was written before it.
				if name == send.file && !strings.Contains(string(f.read(t, name)), env.ID) {
					t.Errorf("%s synced before the message was written", name)
				}
				synced = append(synced, name)
				return nil
			})

			if _, err := f.svc.Send(env, nil); err != nil {
				t.Fatal(err)
			}
			if want := append([]string{send.file}, send.dirs...); !slices.Equal(synced, want) {
				t.Fatalf("the first send synced %q, want %q", synced, want)
			}

			synced, env = nil, f.envTo(t, send.to, "second")
			if _, err := f.svc.Send(env, nil); err != nil {
				t.Fatal(err)
			}
			if want := []string{send.file}; !slices.Equal(synced, want) {
				t.Fatalf("a later send synced %q, want %q", synced, want)
			}
		})
	}
}

func TestSendWithAFailingSyncStoresNothing(t *testing.T) {
	for _, send := range sends {
		// The first message's file and every directory above it, and a later
		// message's file.
		cases := []struct {
			fail  string
			after int // messages already stored
		}{{fail: send.file}, {fail: send.file, after: 1}}
		for _, dir := range send.dirs {
			cases = append(cases, struct {
				fail  string
				after int
			}{fail: dir})
		}
		for _, tc := range cases {
			t.Run(send.name+" "+tc.fail, func(t *testing.T) {
				f := setup(t, true)
				f.register(t, "sub-1", deadPID, "")
				for range tc.after {
					if _, err := f.svc.Send(f.envTo(t, send.to, "earlier"), nil); err != nil {
						t.Fatal(err)
					}
				}
				before := f.read(t, send.file)
				f.watchSyncs(t, func(name string) error {
					if name == tc.fail {
						return errSync
					}
					return nil
				})

				if _, err := f.svc.Send(f.envTo(t, send.to, "lost"), nil); !errors.Is(err, errSync) {
					t.Fatalf("Deliver = %v, want the sync's error", err)
				}
				if got := f.read(t, send.file); !bytes.Equal(got, before) {
					t.Fatalf("%s holds %q after the failed send, want %q", send.file, got, before)
				}
			})
		}
	}
}

// Only above the state root may a directory go without its sync.
func TestSendFailsWhenADirectoryInTheStateRootCannotBeSynced(t *testing.T) {
	send := sends[0]
	for _, dir := range send.dirs[:len(send.dirs)-1] {
		for _, refusal := range []error{os.ErrPermission, syscall.EINVAL} {
			t.Run(dir+" "+refusal.Error(), func(t *testing.T) {
				f := setup(t, true)
				f.register(t, "sub-1", deadPID, "")
				f.watchSyncs(t, func(name string) error {
					if name == dir {
						return &os.PathError{Op: "sync", Path: name, Err: refusal}
					}
					return nil
				})

				if _, err := f.svc.Send(f.envTo(t, send.to, "lost"), nil); !errors.Is(err, refusal) {
					t.Fatalf("Deliver = %v, want %v", err, refusal)
				}
				if got := f.read(t, send.file); len(got) != 0 {
					t.Fatalf("%s holds %q after the failed send, want nothing", send.file, got)
				}
			})
		}
	}
}

// The earlier writer of a stored id may have died between its write and its
// sync.
func TestSendOfAStoredIDSyncsItBeforeSucceeding(t *testing.T) {
	f := setup(t, true)
	f.register(t, "sub-1", deadPID, "")
	send := sends[0]
	env := f.envTo(t, send.to, "once")
	if _, err := f.svc.Send(env, nil); err != nil {
		t.Fatal(err)
	}
	stored := f.read(t, send.file)
	var synced []string
	f.watchSyncs(t, func(name string) error {
		synced = append(synced, name)
		return nil
	})

	if _, err := f.svc.Send(env, nil); err != nil {
		t.Fatal(err)
	}
	if want := append([]string{send.file}, send.dirs...); !slices.Equal(synced, want) {
		t.Fatalf("the repeated send synced %q, want %q", synced, want)
	}

	f.watchSyncs(t, func(string) error { return errSync })
	res, err := f.svc.Send(env, nil)
	if !errors.Is(err, errSync) {
		t.Fatalf("Deliver = %v, want the sync's error", err)
	}
	if res.Message.Envelope.ID != "" {
		t.Fatalf("Deliver returned stored message %+v after failed sync, want none", res.Message)
	}
	if got := f.read(t, send.file); !bytes.Equal(got, stored) {
		t.Fatalf("the failed repeat left %q, want %q", got, stored)
	}
}

// The directory that holds the state root may not be recado's to open, or be on
// a filesystem that cannot sync a directory, and neither must stop every first
// send. A failure to sync it still does.
func TestSendAndTheDirectoryAboveTheStateRoot(t *testing.T) {
	for _, tc := range []struct {
		err   error
		fails bool
	}{
		{err: os.ErrPermission},
		{err: syscall.EINVAL},
		{err: syscall.ENOTSUP},
		{err: syscall.EOPNOTSUPP},
		{err: syscall.EIO, fails: true},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			f := setup(t, true)
			f.register(t, "sub-1", deadPID, "")
			f.watchSyncs(t, func(name string) error {
				if name == ".." {
					return &os.PathError{Op: "sync", Path: name, Err: tc.err}
				}
				return nil
			})

			_, err := f.svc.Send(f.envTo(t, sends[0].to, "hi"), nil)
			if tc.fails && !errors.Is(err, tc.err) {
				t.Fatalf("Deliver = %v, want %v", err, tc.err)
			}
			if !tc.fails && err != nil {
				t.Fatal(err)
			}
		})
	}
}
