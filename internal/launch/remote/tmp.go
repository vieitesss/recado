package remote

import (
	"context"

	"github.com/vieitesss/recado/internal/launch/state"
)

// DeleteTempDir removes one Subagent's TMPDIR on the remote Host.
// A missing directory is not an error; symlinks and non-directories are refused.
func (c Conn) DeleteTempDir(ctx context.Context, name string) error {
	suffix, ok := state.SubagentSuffix(name)
	if !ok {
		return nil
	}
	const script = `suffix="$1"
dir="$HOME/.cache/recado/tmp"
child="$dir/$suffix"
for path in "$HOME/.cache" "$HOME/.cache/recado" "$dir" "$child"; do
  if [ -L "$path" ]; then
    printf 'refusing to delete %s: symlink\n' "$path" >&2
    exit 1
  fi
  if [ ! -e "$path" ]; then
    exit 0
  fi
  if [ "$path" = "$child" ]; then
    if [ ! -d "$path" ]; then
      printf 'refusing to delete %s: not a directory\n' "$path" >&2
      exit 1
    fi
    rm -rf "$path" || { printf 'could not delete %s\n' "$path" >&2; exit 1; }
  elif [ ! -d "$path" ]; then
    exit 0
  fi
done
exit 0
`
	_, err := c.runScript(ctx, nil, []string{suffix}, script)
	return err
}
