package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/store"
)

// requireArchived checks where id's one entry is.
func requireArchived(t *testing.T, a *app, id string, archived bool) {
	t.Helper()
	there, gone := filepath.Join(a.Root, "agents", id+".json"), filepath.Join(a.Root, "agents", "gone", id+".json")
	if archived {
		there, gone = gone, there
	}
	if _, err := os.Stat(there); err != nil {
		t.Errorf("entry of %s: %v", id, err)
	}
	if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("second entry of %s at %s: %v", id, gone, err)
	}
}

func TestSendToAnArchivedAgentIsDeliveredWhenItResumes(t *testing.T) {
	a, fake := newTestApp(t, false)
	namedAgent(t, a, "worker-1", "sb", "/work/recado", deadPID)
	startSession(t, a, "asker")
	requireArchived(t, a, "worker-1", true)

	mustExec(t, a, "", "send", "worker-1", "after the archive")
	requireArchived(t, a, "worker-1", true)

	t.Setenv("RECADO_ADDR", "worker-1")
	mustExec(t, a, "", "hook", "fake", "session-start")
	if texts, err := fake.Texts(); err != nil || len(texts) != 1 || !strings.Contains(texts[0], "after the archive") {
		t.Errorf("handed to the resumed agent = %q, %v; want the stored message", texts, err)
	}
	requireArchived(t, a, "worker-1", false)
}

func TestAgentsWithoutAllReadsNoArchivedEntry(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "dead-1", fmt.Sprintf(`{"harness":"fake","pid":%d}`, deadPID))
	startSession(t, a, "asker")
	requireArchived(t, a, "dead-1", true)
	// Reading it would warn.
	if err := os.WriteFile(filepath.Join(a.Root, "agents", "gone", "dead-1.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, stderr, err := execStreams(t, a, "", "agents"); err != nil || stderr != "" {
		t.Errorf("agents: stderr %q, %v; want the archive left unread", stderr, err)
	}
	if _, stderr, err := execStreams(t, a, "", "agents", "--all"); err != nil || !strings.Contains(stderr, "agents/gone/dead-1.json") {
		t.Errorf("agents --all: stderr %q, %v; want the damaged file named", stderr, err)
	}
}

func TestAgentsAllIsTheSameOnceArchived(t *testing.T) {
	local, remote := remotePair(t)
	startSession(t, remote, "manager")
	namedAgent(t, remote, "live-4123", "sb", "/work/recado", os.Getppid())
	namedAgent(t, remote, "dead-4123", "sb", "/work/recado", deadPID)
	writeAgent(t, remote, "aaaa-dead", fmt.Sprintf(`{"harness":"fake","pid":%d,"state":"busy","rex_session":"r1","rex_block":"b1"}`, deadPID))
	writeAgent(t, remote, "zzzz-retired", fmt.Sprintf(`{"harness":"fake","pid":%d,"retired":true}`, os.Getppid()))
	writeAgent(t, remote, "broken-1", "{")

	commands := [][]string{
		{"agents"}, {"agents", "--all"}, {"agents", "--all", "--json"},
		{"agents", "--machine", "rpi"}, {"agents", "--machine", "rpi", "--all"}, {"agents", "--machine", "rpi", "--all", "--json"},
	}
	run := func() []string {
		t.Helper()
		var out []string
		for _, args := range commands {
			// Without --machine the command lists the registry the pair calls rpi.
			app := remote
			if len(args) > 1 && args[1] == "--machine" {
				app = local
			}
			stdout, stderr, err := execStreams(t, app, "", args...)
			if err != nil {
				t.Fatalf("recado %v: %v", args, err)
			}
			out = append(out, fmt.Sprintf("%v\n%s--- stderr\n%s", args, stdout, stderr))
		}
		return out
	}
	before := run()
	if !strings.Contains(before[2], "dead-4123") || !strings.Contains(before[2], "agent not listed: agents/broken-1.json") {
		t.Fatalf("agents --all = %s; want the gone and the damaged ones", before[2])
	}

	startSession(t, remote, "manager")
	for _, id := range []string{"dead-4123", "aaaa-dead", "zzzz-retired"} {
		requireArchived(t, remote, id, true)
	}
	requireArchived(t, remote, "broken-1", false)

	started := regexp.MustCompile(`"started": "[^"]+"`)
	for i, got := range run() {
		if started.ReplaceAllString(got, `"started": "<session start>"`) != started.ReplaceAllString(before[i], `"started": "<session start>"`) {
			t.Errorf("after archiving:\n%s\nbefore:\n%s", got, before[i])
		}
	}
}

func TestAnArchiveThatIsNotADirectoryHoldsNoAgent(t *testing.T) {
	a, _ := newTestApp(t, false)
	startSession(t, a, "live-1")
	writeAgent(t, a, "dead-1", fmt.Sprintf(`{"harness":"fake","pid":%d}`, deadPID))
	archive := filepath.Join(a.Root, "agents", "gone")
	if err := os.WriteFile(archive, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, hook := range [][]string{{"new-1", "session-start"}, {"live-1", "turn-start"}} {
		t.Setenv("RECADO_ADDR", hook[0])
		if out, err := exec(t, a, "", "hook", "fake", hook[1]); err != nil {
			t.Errorf("%s of %s: %v\n%s", hook[1], hook[0], err, out)
		}
	}
	if _, err := exec(t, a, "", "send", "nobody99", "hi"); !errors.Is(err, store.ErrUnknownAgent) {
		t.Errorf("send to an unknown name: %v, want unknown agent", err)
	}
	out, err := exec(t, a, "", "agents", "--all")
	for _, id := range []string{"live-1", "new-1", "dead-1"} {
		if err != nil || !strings.Contains(out, id) {
			t.Errorf("agents --all = %q, %v; want %s listed", out, err, id)
		}
	}
	if data, err := os.ReadFile(archive); err != nil || string(data) != "kept" {
		t.Errorf("the file at agents/gone = %q, %v; want it left alone", data, err)
	}
}

func TestAnUnreadableArchiveIsStillReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any directory")
	}
	a, _ := newTestApp(t, false)
	startSession(t, a, "live-1")
	archive := filepath.Join(a.Root, "agents", "gone")
	if err := os.MkdirAll(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(archive, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(archive, 0o700) })

	for _, args := range [][]string{{"send", "nobody99", "hi"}, {"agents", "--all"}} {
		if _, err := exec(t, a, "", args...); !errors.Is(err, os.ErrPermission) {
			t.Errorf("recado %v: %v, want the permission error", args, err)
		}
	}
}
