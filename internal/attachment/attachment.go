// Package attachment reads and names files attached to a subagent launch or a
// message.
package attachment

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// MaxBytes is the total attachment size a message or launch may carry.
const MaxBytes = 5 << 20

// Attachment is a checked file read from disk.
type Attachment struct {
	Passed string
	Path   string
	Name   string
	Data   []byte
}

// Read checks and reads files. Relative paths resolve against baseDir, the
// directory the command was run from. Path is the resolved path, absolute when
// baseDir is absolute.
func Read(paths []string, baseDir string) ([]Attachment, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	used := make(map[string]bool, len(paths))
	attachments := make([]Attachment, 0, len(paths))
	total := 0
	for _, raw := range paths {
		source := raw
		if !filepath.IsAbs(source) {
			source = filepath.Join(baseDir, source)
		}
		info, err := os.Stat(source)
		if err != nil {
			return nil, fmt.Errorf("attachment %s: %w", raw, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("attachment %s is not a regular file", raw)
		}
		file, err := os.Open(source)
		if err != nil {
			return nil, fmt.Errorf("cannot read attachment %s: %w", raw, err)
		}
		openedInfo, err := file.Stat()
		if err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("cannot read attachment %s: %w", raw, err)
		}
		if !openedInfo.Mode().IsRegular() {
			_ = file.Close()
			return nil, fmt.Errorf("attachment %s is not a regular file", raw)
		}
		remaining := MaxBytes - total
		data, readErr := io.ReadAll(io.LimitReader(file, int64(remaining)+1))
		closeErr := file.Close()
		if readErr != nil {
			return nil, fmt.Errorf("cannot read attachment %s: %w", raw, readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("cannot read attachment %s: %w", raw, closeErr)
		}
		total += len(data)
		if total > MaxBytes {
			return nil, fmt.Errorf("attachment %s takes the attachments over the 5 MB limit (%d bytes)", raw, MaxBytes)
		}
		name := uniqueAttachmentName(filepath.Base(raw), used)
		used[strings.ToLower(name)] = true
		attachments = append(attachments, Attachment{Passed: raw, Path: source, Name: name, Data: data})
	}
	return attachments, nil
}

func uniqueAttachmentName(base string, used map[string]bool) string {
	if !used[strings.ToLower(base)] {
		return base
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem = base
		ext = ""
	}
	for round := 2; ; round++ {
		candidate := fmt.Sprintf("%s-%d%s", stem, round, ext)
		if !used[strings.ToLower(candidate)] {
			return candidate
		}
	}
}
