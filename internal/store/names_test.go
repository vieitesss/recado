package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDeriveNameFromGitRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sb")
	work := filepath.Join(root, "internal", "store")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := DeriveName(work); got != "sb" {
		t.Errorf("DeriveName(%q) = %q, want the git work-tree root's name", work, got)
	}
}

func TestDeriveNameWithoutGitUsesCWD(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plain", "sub")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := DeriveName(dir); got != "sub" {
		t.Errorf("DeriveName(%q) = %q, want the directory's own name", dir, got)
	}
}

func TestDeriveNameSanitises(t *testing.T) {
	cases := []struct{ base, want string }{
		{"sb", "sb"},
		{"SB", "sb"},
		{"my repo", "my-repo"},
		{"repo: v2", "repo-v2"},
		{"sub.1_x", "sub.1_x"},
		{".config", "config"},
		{"...", ""},
	}
	for _, c := range cases {
		if got := DeriveName(filepath.Join("/tmp/x", c.base)); got != c.want {
			t.Errorf("DeriveName(base %q) = %q, want %q", c.base, got, c.want)
		}
	}
	if got := DeriveName(""); got != "" {
		t.Errorf("DeriveName(\"\") = %q, want no name", got)
	}
}

func agent(id, name string, pid int) Agent {
	return Agent{ID: id, Name: name, Harness: "fake", PID: pid, CWD: "/work/" + id, Started: time.Now().UTC()}
}

func TestNamesSuffixLiveAgentsSharingABase(t *testing.T) {
	agents := []Agent{
		agent("sub-4123", "sb", os.Getpid()),
		agent("sub-4188", "sb", os.Getpid()),
		agent("sub-9999", "sb", deadPID),
		agent("manager-1", "manager", os.Getpid()),
		agent("nameless", "", os.Getpid()),
	}
	nameAgents(agents)
	want := map[string]string{
		"sub-4123":  "sb-23",
		"sub-4188":  "sb-88",
		"sub-9999":  "sb",
		"manager-1": "manager",
		"nameless":  "",
	}
	for _, a := range agents {
		if a.Display != want[a.ID] {
			t.Errorf("%s displays as %q, want %q", a.ID, a.Display, want[a.ID])
		}
	}
}

func TestNamesGrowTheSuffixUntilUnique(t *testing.T) {
	agents := []Agent{
		agent("sub-xa", "sb", os.Getpid()),
		agent("cob-xa", "sb", os.Getpid()),
	}
	nameAgents(agents)
	if agents[0].Display != "sb-ub-xa" || agents[1].Display != "sb-ob-xa" {
		t.Errorf("displays = %q and %q, want the shortest telling suffixes", agents[0].Display, agents[1].Display)
	}
}

func TestDisplayedNameIsNotStored(t *testing.T) {
	s, root := open(t)
	if err := s.Register(agent("sub-4123", "sb", os.Getpid())); err != nil {
		t.Fatal(err)
	}
	list, _, err := s.List(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Display != "sb" {
		t.Fatalf("List = %+v, want one agent displayed as sb", list)
	}
	data, err := os.ReadFile(filepath.Join(root, "agents", "sub-4123.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "display") {
		t.Errorf("registry entry stored the displayed name: %s", data)
	}
}

func TestResolveRecipientExactIDWins(t *testing.T) {
	s, _ := open(t)
	if err := s.Register(agent("sb", "old", deadPID)); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(agent("sub-4123", "sb", os.Getpid())); err != nil {
		t.Fatal(err)
	}
	got, err := s.ResolveRecipient("sb")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "sb" {
		t.Errorf("ResolveRecipient(sb) = %q, want the registered id sb", got.ID)
	}
}

func TestResolveRecipientByName(t *testing.T) {
	s, _ := open(t)
	if err := s.Register(agent("sub-4123", "sb", os.Getpid())); err != nil {
		t.Fatal(err)
	}
	got, err := s.ResolveRecipient("sb")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "sub-4123" {
		t.Errorf("ResolveRecipient(sb) = %q, want the one live agent's id", got.ID)
	}
	if _, err := s.ResolveRecipient("nobody"); !errors.Is(err, ErrUnknownAgent) {
		t.Errorf("ResolveRecipient(nobody) = %v, want ErrUnknownAgent", err)
	}
}

func TestResolveRecipientAmbiguousName(t *testing.T) {
	s, _ := open(t)
	if err := s.Register(agent("sub-4123", "sb", os.Getpid())); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(agent("sub-4188", "sb", os.Getpid())); err != nil {
		t.Fatal(err)
	}
	_, err := s.ResolveRecipient("sb")
	if !errors.Is(err, ErrAmbiguousName) {
		t.Fatalf("ResolveRecipient(sb) = %v, want ErrAmbiguousName", err)
	}
	if !strings.Contains(err.Error(), "sb-23 sub-4123 /work/sub-4123") ||
		!strings.Contains(err.Error(), "sb-88 sub-4188 /work/sub-4188") {
		t.Errorf("ambiguity error = %q, want each match as name id cwd", err)
	}

	got, err := s.ResolveRecipient("sb-23")
	if err != nil {
		t.Fatalf("ResolveRecipient(sb-23): %v", err)
	}
	if got.ID != "sub-4123" {
		t.Errorf("ResolveRecipient(sb-23) = %q, want sub-4123", got.ID)
	}
}

func TestResolveMailbox(t *testing.T) {
	register := func(t *testing.T, s *Store, id, name string, pid int) {
		t.Helper()
		if err := s.Register(agent(id, name, pid)); err != nil {
			t.Fatal(err)
		}
	}
	mailbox := func(t *testing.T, s *Store, id string) {
		t.Helper()
		if _, err := s.Mailbox(id, MailboxOptions{}); err != nil {
			t.Fatalf("create mailbox %s: %v", id, err)
		}
	}
	twoNamed := func(t *testing.T, s *Store, root string) {
		t.Helper()
		register(t, s, "sub-4123", "sb", os.Getpid())
		register(t, s, "sub-4188", "sb", os.Getpid())
	}
	long := strings.Repeat("a", 300)
	cases := []struct {
		name        string
		setup       func(t *testing.T, s *Store, root string)
		query       string
		own         bool
		want        string
		wantErr     error
		wantErrText string
	}{
		{
			name: "exact registered id wins",
			setup: func(t *testing.T, s *Store, root string) {
				register(t, s, "worker", "other", os.Getpid())
				register(t, s, "sub-9", "worker", os.Getpid())
			},
			query: "worker",
			want:  "worker",
		},
		{
			name: "resolution error is returned",
			setup: func(t *testing.T, s *Store, root string) {
				register(t, s, "broken-77", "broken", os.Getpid())
				if err := os.WriteFile(filepath.Join(root, "agents", "broken-77.json"), []byte("{not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			query:       "broken-77",
			wantErrText: "broken-77.json",
		},
		{
			name: "mailbox id wins over another agent name",
			setup: func(t *testing.T, s *Store, root string) {
				register(t, s, "sub-4123", "collide", os.Getpid())
				mailbox(t, s, "collide")
			},
			query: "collide",
			want:  "collide",
		},
		{
			name: "name resolves to its agent id",
			setup: func(t *testing.T, s *Store, root string) {
				register(t, s, "sub-4123", "sb", os.Getpid())
			},
			query: "sb",
			want:  "sub-4123",
		},
		{
			name:  "own unknown mailbox is readable",
			query: "solo",
			own:   true,
			want:  "solo",
		},
		{
			name:  "own ambiguous name is readable",
			setup: twoNamed,
			query: "sb",
			own:   true,
			want:  "sb",
		},
		{
			name:    "ambiguous name stays an error",
			setup:   twoNamed,
			query:   "sb",
			wantErr: ErrAmbiguousName,
		},
		{
			name: "unknown id with a mailbox is readable",
			setup: func(t *testing.T, s *Store, root string) {
				mailbox(t, s, "ghost-1")
			},
			query: "ghost-1",
			want:  "ghost-1",
		},
		{
			name:    "unknown id without a mailbox is unknown",
			query:   "ghost-1",
			wantErr: ErrUnknownAgent,
		},
		{
			name: "overlong id keeps its unknown error",
			setup: func(t *testing.T, s *Store, root string) {
				mailbox(t, s, "other")
			},
			query:   long,
			wantErr: ErrUnknownAgent,
		},
		{
			name: "other mailbox stat error is returned",
			setup: func(t *testing.T, s *Store, root string) {
				if err := os.WriteFile(filepath.Join(root, "mail"), []byte("not a directory"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			query:   "ghost-1",
			wantErr: syscall.ENOTDIR,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, root := open(t)
			if tc.setup != nil {
				tc.setup(t, s, root)
			}
			got, err := s.ResolveMailbox(tc.query, tc.own)
			if tc.wantErrText != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrText) {
					t.Fatalf("ResolveMailbox(%q, %v) error = %v, want error containing %q", tc.query, tc.own, err, tc.wantErrText)
				}
				return
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ResolveMailbox(%q, %v) error = %v, want %v", tc.query, tc.own, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveMailbox(%q, %v): %v", tc.query, tc.own, err)
			}
			if got != tc.want {
				t.Errorf("ResolveMailbox(%q, %v) = %q, want %q", tc.query, tc.own, got, tc.want)
			}
		})
	}
}

func TestResolveRecipientByIDPrefix(t *testing.T) {
	s, _ := open(t)
	if err := s.Register(agent("01a20e40-6e38-7366-a2f5-a1375264f7d4", "manager", os.Getpid())); err != nil {
		t.Fatal(err)
	}
	got, err := s.ResolveRecipient("01a20e40")
	if err != nil {
		t.Fatalf("ResolveRecipient(01a20e40): %v", err)
	}
	if got.ID != "01a20e40-6e38-7366-a2f5-a1375264f7d4" {
		t.Errorf("ResolveRecipient(01a20e40) = %q, want full id", got.ID)
	}
	if _, err := s.ResolveRecipient("01a"); !errors.Is(err, ErrUnknownAgent) {
		t.Errorf("ResolveRecipient(01a) = %v, want ErrUnknownAgent", err)
	}
}

func TestResolveRecipientByIDSuffix(t *testing.T) {
	s, _ := open(t)
	if err := s.Register(agent("01a20e40-6e38-7366-a2f5-a1375264f7d4", "manager", os.Getpid())); err != nil {
		t.Fatal(err)
	}
	got, err := s.ResolveRecipient("5264f7d4")
	if err != nil {
		t.Fatalf("ResolveRecipient(5264f7d4): %v", err)
	}
	if got.ID != "01a20e40-6e38-7366-a2f5-a1375264f7d4" {
		t.Errorf("ResolveRecipient(5264f7d4) = %q, want full id", got.ID)
	}
}

func TestResolveRecipientAmbiguousIDPrefix(t *testing.T) {
	s, _ := open(t)
	if err := s.Register(agent("01a20e40-aaaa", "mgr-a", os.Getpid())); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(agent("01a20e40-bbbb", "mgr-b", os.Getpid())); err != nil {
		t.Fatal(err)
	}
	_, err := s.ResolveRecipient("01a20e40")
	if !errors.Is(err, ErrAmbiguousName) {
		t.Fatalf("ResolveRecipient(01a20e40) = %v, want ErrAmbiguousName", err)
	}
	if !strings.Contains(err.Error(), "mgr-a 01a20e40-aaaa /work/01a20e40-aaaa") ||
		!strings.Contains(err.Error(), "mgr-b 01a20e40-bbbb /work/01a20e40-bbbb") {
		t.Errorf("ambiguity error = %q, want each match as name id cwd", err)
	}
}

func TestResolveRecipientIDPrefixPrefersLiveOverGone(t *testing.T) {
	s, _ := open(t)
	if err := s.Register(agent("01a20e40-dead", "old", deadPID)); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(agent("01a20e40-live", "cur", os.Getpid())); err != nil {
		t.Fatal(err)
	}
	got, err := s.ResolveRecipient("01a20e40")
	if err != nil {
		t.Fatalf("ResolveRecipient(01a20e40): %v", err)
	}
	if got.ID != "01a20e40-live" {
		t.Errorf("ResolveRecipient(01a20e40) = %q, want live agent 01a20e40-live", got.ID)
	}
	got, err = s.ResolveRecipient("dead")
	if err != nil {
		t.Fatalf("ResolveRecipient(dead): %v", err)
	}
	if got.ID != "01a20e40-dead" {
		t.Errorf("ResolveRecipient(dead) = %q, want gone agent 01a20e40-dead", got.ID)
	}
}
