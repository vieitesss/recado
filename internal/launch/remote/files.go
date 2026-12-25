package remote

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

const maxAttachmentBytes = 5 << 20

// Attachment is a checked file to send with a launch.
type Attachment struct {
	Passed string
	Name   string
	Data   []byte
}

// PlacedAttachment is an Attachment after it reached its Host path.
type PlacedAttachment struct {
	Passed string
	Path   string
}

// ReadAttachments checks and reads files for a launch. Relative paths resolve
// against baseDir, the directory launch was run from.
func ReadAttachments(paths []string, baseDir string) ([]Attachment, error) {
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
		remaining := maxAttachmentBytes - total
		data, readErr := io.ReadAll(io.LimitReader(file, int64(remaining)+1))
		closeErr := file.Close()
		if readErr != nil {
			return nil, fmt.Errorf("cannot read attachment %s: %w", raw, readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("cannot read attachment %s: %w", raw, closeErr)
		}
		total += len(data)
		if total > maxAttachmentBytes {
			return nil, fmt.Errorf("attachment %s takes the attachments over the 5 MB limit (%d bytes)", raw, maxAttachmentBytes)
		}
		name := uniqueAttachmentName(filepath.Base(raw), used)
		used[strings.ToLower(name)] = true
		attachments = append(attachments, Attachment{Passed: raw, Name: name, Data: data})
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

const remoteStateRootScript = `if [ -n "${RECADO_STATE_DIR:-}" ]; then
  state="$RECADO_STATE_DIR"
elif [ -n "${XDG_STATE_HOME:-}" ]; then
  state="$XDG_STATE_HOME/recado"
else
  state="$HOME/.local/state/recado"
fi
printf '%s\n' "$state"`

const prepareAttachmentsDirScript = `dir="$1"; name="$2"
[ -n "$dir" ] && [ -n "$name" ] || exit 1
case "$dir" in
  */files/"$name") ;;
  *) printf 'unexpected attachments path %s\n' "$dir" >&2; exit 1 ;;
esac
files="${dir%/*}"
(umask 077; mkdir -p "$files") || exit 1
chmod 700 "$files" || exit 1
rm -rf "$dir" || exit 1
(umask 077; mkdir "$dir") || exit 1
chmod 700 "$dir" || exit 1`

func (r *remoteTarget) copyAttachments(ctx context.Context, name string, attachments []Attachment) ([]PlacedAttachment, string, error) {
	if len(attachments) == 0 {
		return nil, "", nil
	}
	out, err := r.runScript(ctx, nil, nil, remoteStateRootScript)
	if err != nil {
		return nil, "", fmt.Errorf("cannot resolve the recado state directory on %s: %w", r.host, err)
	}
	stateRoot := strings.TrimSuffix(out, "\n")
	if stateRoot == "" || !strings.HasPrefix(stateRoot, "/") {
		return nil, "", fmt.Errorf("ssh %s returned an unusable recado state directory: %s", r.host, stateRoot)
	}
	dir := path.Join(stateRoot, "files", name)
	r.filesDir = dir
	r.createdFiles = true
	if _, err := r.runScript(ctx, nil, []string{dir, name}, prepareAttachmentsDirScript); err != nil {
		return nil, "", fmt.Errorf("cannot prepare attachments directory %s on %s: %w", dir, r.host, err)
	}

	placed := make([]PlacedAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		sum, size, err := checksumBytes(ctx, attachment.Data)
		if err != nil {
			return nil, "", fmt.Errorf("cannot checksum attachment %s locally: %w", attachment.Passed, err)
		}
		dst := path.Join(dir, attachment.Name)
		got, err := r.runScript(ctx, bytes.NewReader(attachment.Data), []string{dst},
			`umask 077; cat > "$1" && chmod 600 "$1" && cksum < "$1"`)
		if err != nil {
			return nil, "", fmt.Errorf("cannot copy attachment %s to %s: %w", attachment.Passed, r.host, err)
		}
		fields := strings.Fields(got)
		if len(fields) < 2 || fields[0] != sum || fields[1] != size {
			return nil, "", fmt.Errorf("attachment %s reached %s damaged; launch again", attachment.Passed, r.host)
		}
		placed = append(placed, PlacedAttachment{Passed: attachment.Passed, Path: dst})
	}
	return placed, dir, nil
}

func checksumBytes(ctx context.Context, data []byte) (string, string, error) {
	cmd := exec.CommandContext(ctx, "cksum")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err != nil {
		return "", "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return "", "", fmt.Errorf("unexpected cksum output: %q", string(out))
	}
	return fields[0], fields[1], nil
}

// DeleteAttachments removes the copied attachment directory a launch created.
func (c Conn) DeleteAttachments(ctx context.Context, dir, name string) error {
	if dir == "" || name == "" {
		return nil
	}
	const script = `dir="$1"; name="$2"; ` +
		`if [ -z "$dir" ] || [ -z "$name" ]; then exit 0; fi; ` +
		`case "$dir" in */files/"$name") ;; *) printf 'refusing to delete unexpected path %s\n' "$dir" >&2; exit 1 ;; esac; ` +
		`rm -rf "$dir"`
	_, err := c.runScript(ctx, nil, []string{dir, name}, script)
	return err
}
