package deliver

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/vieitesss/recado/internal/attachment"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

// ValidateIncomingAttachments checks an envelope received from another
// machine. Only the receiving machine chooses paths, so attachments carrying a
// path are rejected here; the rest are checked as untrusted names and bytes.
func ValidateIncomingAttachments(attachments []envelope.Attachment) error {
	total := 0
	seen := make(map[string]string, len(attachments))
	for _, a := range attachments {
		if a.Path != "" {
			return fmt.Errorf("attachment %q gives a path; only the receiving machine decides paths", a.Name)
		}
		if err := validAttachmentName(a.Name); err != nil {
			return err
		}
		lower := strings.ToLower(a.Name)
		if previous, ok := seen[lower]; ok {
			return fmt.Errorf("attachment %q clashes with %q in the same envelope", a.Name, previous)
		}
		seen[lower] = a.Name
		total += len(a.Data)
		if total > attachment.MaxBytes {
			return fmt.Errorf("attachment %q takes the attachments over the 5 MB limit (%d bytes)", a.Name, attachment.MaxBytes)
		}
	}
	return nil
}

func validAttachmentName(name string) error {
	if name == "" {
		return fmt.Errorf("attachment name is empty")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("attachment name %q is not a plain file name", name)
	}
	if strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("attachment name %q contains a path separator", name)
	}
	for _, r := range name {
		if r < ' ' || r == 0x7f {
			return fmt.Errorf("attachment name %q contains a control character", name)
		}
	}
	return nil
}

func hasAttachmentPaths(attachments []envelope.Attachment) bool {
	for _, a := range attachments {
		if a.Path != "" {
			return true
		}
	}
	return false
}

func localAttachments(attachments []envelope.Attachment) ([]envelope.Attachment, error) {
	out := make([]envelope.Attachment, len(attachments))
	for i, a := range attachments {
		if a.Path == "" {
			return nil, fmt.Errorf("attachment %q has no path", a.Name)
		}
		out[i] = envelope.Attachment{Name: a.Name, Path: a.Path}
	}
	return out, nil
}

func (s *Service) lockAttachments() (release func(), err error) {
	f, err := store.LockFile(filepath.Join(s.Store.Root(), "files.lock"), os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		return nil, fmt.Errorf("cannot lock attachment files: %w", err)
	}
	return func() { store.Unlock(f) }, nil
}

func (s *Service) hasStoredMessage(recipientID, msgID string) bool {
	if s.Store.MailboxHolds(recipientID, msgID) {
		return true
	}
	damaged := false
	ids, err := s.Store.MessageIDs(func(error) { damaged = true })
	if err != nil || damaged {
		return true
	}
	_, ok := ids[msgID]
	return ok
}

// removeAttachmentDir removes path without ever following a symlink out of it.
func removeAttachmentDir(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return os.Remove(path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := removeAttachmentDir(filepath.Join(path, entry.Name())); err != nil {
			return err
		}
	}
	return os.Remove(path)
}

func hasSymlink(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true, nil
	}
	if !info.IsDir() {
		return false, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		linked, err := hasSymlink(filepath.Join(path, entry.Name()))
		if err != nil || linked {
			return linked, err
		}
	}
	return false, nil
}

func (s *Service) cleanupUnstoredAttachments(recipientID, msgID string) error {
	if s.hasStoredMessage(recipientID, msgID) {
		return nil
	}
	return removeAttachmentDir(filepath.Join(s.Store.Root(), "files", msgID))
}

func attachmentPaths(final string, attachments []envelope.Attachment) []envelope.Attachment {
	stored := make([]envelope.Attachment, 0, len(attachments))
	for _, a := range attachments {
		stored = append(stored, envelope.Attachment{Name: a.Name, Path: filepath.Join(final, a.Name)})
	}
	return stored
}

func (s *Service) attachmentsMatch(final string, attachments []envelope.Attachment) bool {
	for _, a := range attachments {
		path := filepath.Join(final, a.Name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(data, a.Data) {
			return false
		}
	}
	return true
}

func (s *Service) existingMessage(id, msgID string) (store.Message, bool, error) {
	if _, err := os.Stat(s.Store.MailboxPath(id)); errors.Is(err, os.ErrNotExist) {
		return store.Message{}, false, nil
	} else if err != nil {
		return store.Message{}, false, err
	}
	msg, err := s.Store.Resolve(id, msgID)
	if err == nil {
		return msg, true, nil
	}
	if errors.Is(err, store.ErrUnknownID) {
		return store.Message{}, false, nil
	}
	return store.Message{}, false, err
}

func (s *Service) storeAttachments(recipientID, msgID string, attachments []envelope.Attachment) ([]envelope.Attachment, error) {
	filesRoot := filepath.Join(s.Store.Root(), "files")
	if err := os.MkdirAll(filesRoot, store.DirMode); err != nil {
		return nil, fmt.Errorf("cannot prepare files directory: %w", err)
	}
	if err := os.Chmod(filesRoot, store.DirMode); err != nil {
		return nil, fmt.Errorf("cannot prepare files directory: %w", err)
	}
	final := filepath.Join(filesRoot, msgID)
	if info, err := os.Lstat(final); err == nil {
		if s.hasStoredMessage(recipientID, msgID) {
			if info.IsDir() && info.Mode()&os.ModeSymlink == 0 && s.attachmentsMatch(final, attachments) {
				return attachmentPaths(final, attachments), nil
			}
			return nil, fmt.Errorf("attachment directory %s already exists", final)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("attachment directory %s already exists", final)
		}
		linked, err := hasSymlink(final)
		if err != nil {
			return nil, fmt.Errorf("cannot inspect leftover attachment directory: %w", err)
		}
		if linked {
			return nil, fmt.Errorf("attachment directory %s already exists", final)
		}
		if err := removeAttachmentDir(final); err != nil {
			return nil, fmt.Errorf("cannot remove leftover attachment directory: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	stage, err := os.MkdirTemp(filesRoot, "."+msgID+".tmp-")
	if err != nil {
		return nil, fmt.Errorf("cannot create attachment directory: %w", err)
	}
	if err := os.Chmod(stage, store.DirMode); err != nil {
		_ = removeAttachmentDir(stage)
		return nil, fmt.Errorf("cannot create attachment directory: %w", err)
	}
	renamed, ok := false, false
	defer func() {
		if ok {
			return
		}
		if renamed {
			if !s.hasStoredMessage(recipientID, msgID) {
				_ = removeAttachmentDir(final)
			}
		} else {
			_ = removeAttachmentDir(stage)
		}
	}()

	for _, a := range attachments {
		path := filepath.Join(stage, a.Name)
		if err := s.writeAttachmentFile(path, a.Data); err != nil {
			return nil, fmt.Errorf("attachment %s: %w", a.Name, err)
		}
	}
	if err := s.syncDir(stage); err != nil {
		return nil, fmt.Errorf("cannot sync attachment directory: %w", err)
	}
	if err := os.Rename(stage, final); err != nil {
		return nil, fmt.Errorf("cannot keep attachment directory: %w", err)
	}
	renamed = true
	if err := s.syncDir(filesRoot); err != nil {
		return nil, fmt.Errorf("cannot sync files directory: %w", err)
	}
	if err := s.syncDir(s.Store.Root()); err != nil {
		return nil, fmt.Errorf("cannot sync state directory: %w", err)
	}
	ok = true
	return attachmentPaths(final, attachments), nil
}

func (s *Service) fsync(f *os.File) error {
	if s.Store.Fsync != nil {
		return s.Store.Fsync(f)
	}
	return f.Sync()
}

func (s *Service) writeAttachmentFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, store.FileMode)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(store.FileMode); err != nil {
		return fail(err)
	}
	if _, err := f.Write(data); err != nil {
		return fail(err)
	}
	if err := s.fsync(f); err != nil {
		return fail(err)
	}
	return f.Close()
}

func (s *Service) syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := s.fsync(d)
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
