package relay

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/lifecycle"
	"github.com/vieitesss/recado/internal/store"
)

// OldFollow is an outbox follow process setup ended, or could not end.
type OldFollow struct {
	PID int
	Err error
}

// EndOutboxFollows sends SIGTERM to every running `recado outbox --follow
// --json` process of this user whose environment settles the same state
// directory as root. A process whose environment cannot be read or does not
// settle a directory is left alone. A process that has already gone is not an
// error.
func EndOutboxFollows(root string) ([]OldFollow, error) {
	pids, err := lifecycle.ProcessPIDs()
	if err != nil {
		return nil, err
	}
	slices.Sort(pids)
	var done []OldFollow
	for _, pid := range pids {
		if !isOutboxFollow(pid, root) {
			continue
		}
		err := syscall.Kill(pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			done = append(done, OldFollow{PID: pid, Err: fmt.Errorf("end outbox follow process %d: %w", pid, err)})
			continue
		}
		done = append(done, OldFollow{PID: pid})
	}
	return done, nil
}

func isOutboxFollow(pid int, root string) bool {
	if pid <= 1 || pid == os.Getpid() {
		return false
	}
	if uid, ok := lifecycle.ProcessUID(pid); !ok || uid != os.Getuid() {
		return false
	}
	args, ok := lifecycle.ProcessArgs(pid)
	if !ok || len(args) < 2 || args[1] != "outbox" {
		return false
	}
	rest := args[2:]
	if !slices.Contains(rest, "--follow") || !slices.Contains(rest, "--json") {
		return false
	}
	env, ok := lifecycle.ProcessEnv(pid)
	if !ok {
		return false
	}
	dir, err := store.DefaultRootFromEnv(func(name string) string {
		v, _ := harness.LookupEnv(env, name)
		return v
	})
	return err == nil && sameDir(dir, root)
}

// sameDir reports whether processDir, from another process's environment,
// settles the directory root, setup's own. A relative processDir does not
// settle anything: it would be relative to setup's working directory, not that
// process's. root may be relative to setup's working directory.
func sameDir(processDir, root string) bool {
	if !filepath.IsAbs(processDir) {
		return false
	}
	ra, ok := resolvedDir(processDir)
	if !ok {
		return false
	}
	rb, ok := resolvedDir(root)
	return ok && ra == rb
}

func resolvedDir(path string) (string, bool) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", false
	}
	return resolved, true
}
