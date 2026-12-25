package launch_test

import (
	"os"
	"path/filepath"
	"testing"
)

func commitFile(t *testing.T, dir, name, content, message string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s in %s: %v", name, dir, err)
	}
	gitOutput(t, dir, "add", name)
	gitOutput(t, dir, "-c", "user.email=test@example.com", "-c", "user.name=Test", "commit", "-q", "-m", message)
	return gitOutput(t, dir, "rev-parse", "HEAD")
}

func TestLaunchRecordsBaseCommit(t *testing.T) {
	t.Parallel()

	t.Run("local launch records cwd HEAD", func(t *testing.T) {
		f := newFixture(t)
		want := gitOutput(t, f.repoDir, "rev-parse", "HEAD")
		_, stderr, code := f.runWithStdin("Do work.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "base-local")
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		if got := f.onlyRecord().Base; got != want {
			t.Fatalf("recorded base = %q, want %q", got, want)
		}
	})

	t.Run("local launch with worktree cwd records that HEAD", func(t *testing.T) {
		f := newFixture(t)
		wt := filepath.Join(f.root, "worktree-base")
		gitOutput(t, f.repoDir, "worktree", "add", "-q", "-b", "base-work", wt)
		want := commitFile(t, wt, "work.txt", "work\n", "work commit")
		if mainHead := gitOutput(t, f.repoDir, "rev-parse", "HEAD"); mainHead == want {
			t.Fatalf("test setup failed: worktree HEAD equals main HEAD %s", mainHead)
		}
		_, stderr, code := f.runWithStdin("Do work.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "base-wt", "--cwd", wt)
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		if got := f.onlyRecord().Base; got != want {
			t.Fatalf("recorded base = %q, want worktree HEAD %q", got, want)
		}
	})

	t.Run("local launch outside a git checkout leaves base empty and still launches", func(t *testing.T) {
		f := newFixture(t)
		plain := filepath.Join(f.root, "plain")
		if err := os.MkdirAll(plain, 0o755); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := f.runWithStdin("Do work.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "base-plain", "--cwd", plain)
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		resp := parseLaunchJSON(t, stdout)
		if resp.Report == "" {
			t.Fatalf("expected a report path for non-git launch")
		}
		if got := f.onlyRecord().Base; got != "" {
			t.Fatalf("recorded base = %q, want empty", got)
		}
	})

	t.Run("remote launch records local cwd HEAD", func(t *testing.T) {
		rf := newRemoteFixture(t)
		want := gitOutput(t, rf.workRepo, "rev-parse", "HEAD")
		launchRemoteForReturn(t, rf, "base-remote")
		if got := rf.onlyRecord().Base; got != want {
			t.Fatalf("recorded base = %q, want %q", got, want)
		}
	})
}
