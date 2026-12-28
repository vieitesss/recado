package shell

import (
	"strings"

	"github.com/vieitesss/recado/internal/launch/state"
)

// DeleteTempDirScript returns the POSIX shell script that deletes one
// Subagent's TMPDIR under $HOME. The suffix is passed as $1 and validated here.
// Symlinks at ~/.cache and ~/.cache/recado are followed; symlinks at tmp and at
// the suffix folder are refused.
func DeleteTempDirScript() string {
	parts := strings.Split(state.TempDirRel, "/")
	var b strings.Builder
	b.WriteString(`suffix="$1"
case "$suffix" in
  `)
	b.WriteString(strings.Repeat("["+state.SuffixAlphabet+"]", state.SuffixLen))
	b.WriteString(`) ;;
  *) printf 'refusing to delete temp directory: invalid suffix\n' >&2; exit 1 ;;
esac
[ -n "${HOME:-}" ] || exit 0
`)
	for i := 1; i < len(parts); i++ {
		b.WriteString(`if [ ! -d "$HOME/` + strings.Join(parts[:i], "/") + `" ]; then exit 0; fi` + "\n")
	}
	b.WriteString(`dir="$HOME/` + state.TempDirRel + `"
child="$dir/$suffix"
if [ -L "$dir" ]; then
  printf 'refusing to delete %s: symlink\n' "$dir" >&2
  exit 1
fi
if [ ! -e "$dir" ]; then exit 0; fi
if [ ! -d "$dir" ]; then exit 0; fi
if [ -L "$child" ]; then
  printf 'refusing to delete %s: symlink\n' "$child" >&2
  exit 1
fi
if [ ! -e "$child" ]; then exit 0; fi
if [ ! -d "$child" ]; then
  printf 'refusing to delete %s: not a directory\n' "$child" >&2
  exit 1
fi
find "$child" -type d -exec chmod u+w {} + 2>/dev/null || true
rm -rf "$child" || { printf 'could not delete %s\n' "$child" >&2; exit 1; }
exit 0
`)
	return b.String()
}
