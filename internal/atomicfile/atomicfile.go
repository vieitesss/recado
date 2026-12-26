// Package atomicfile replaces files so that a reader sees the old one or the
// new one, and a power cut leaves one of the two.
package atomicfile

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"
)

// MaxTempBase is how many bytes of the target's base name a temporary name
// carries, so that the name stays within file name limits.
const MaxTempBase = 100

// Write replaces the file at path, or creates it, with data and exactly mode.
// Its directory must exist. A symlink at path is replaced: see FollowLinks.
func Write(path string, data []byte, mode os.FileMode) error {
	pending, err := Prepare(path, data, mode)
	if err != nil {
		return err
	}
	defer pending.Discard()
	return pending.Commit()
}

// Pending is a replacement that is on disk and not yet in place, so that a
// caller can take a lock for Commit alone.
type Pending struct{ tmp, path string }

// Prepare does the slow part of Write: it writes and syncs a hidden temporary
// file next to path.
func Prepare(path string, data []byte, mode os.FileMode) (Pending, error) {
	return PrepareWithSync(path, data, mode, (*os.File).Sync)
}

// PrepareWithSync is Prepare with sync in place of the temporary file's Sync.
func PrepareWithSync(path string, data []byte, mode os.FileMode, sync func(*os.File) error) (Pending, error) {
	_, base := filepath.Split(path)
	// macOS refuses a name that is not UTF-8, so drop a rune cut in two.
	base = strings.ToValidUTF8(base[:min(len(base), MaxTempBase)], "")
	// The file starts private, so it is never more open than mode.
	f, err := os.CreateTemp(Dir(path), "."+base+".*")
	if err != nil {
		return Pending{}, err
	}
	p := Pending{f.Name(), path}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = sync(f)
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		p.Discard()
		return Pending{}, err
	}
	return p, nil
}

// Commit puts the new file in place of the old one.
func (p Pending) Commit() error { return os.Rename(p.tmp, p.path) }

// Discard removes the temporary file, if Commit has not taken it.
func (p Pending) Discard() { _ = os.Remove(p.tmp) }

// FollowLinks follows path's symlinks to the file they finally name, which need not
// exist. No path here is cleaned: the kernel has to resolve a ".." that follows
// a linked directory.
func FollowLinks(path string) string {
	for range 40 { // the kernel's own limit on a chain
		target, err := os.Readlink(path)
		if err != nil {
			break
		}
		if !filepath.IsAbs(target) {
			dir, _ := filepath.Split(path)
			target = dir + target
		}
		path = target
	}
	return path
}

// Dir is the directory of path, not cleaned either.
func Dir(path string) string {
	dir, _ := filepath.Split(path)
	// A bare name is in the working directory; CreateTemp takes "" for /tmp.
	return cmp.Or(dir, "."+string(filepath.Separator))
}
