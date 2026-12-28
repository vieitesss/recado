package remote

import (
	"context"

	"github.com/vieitesss/recado/internal/launch/shell"
	"github.com/vieitesss/recado/internal/launch/state"
)

// DeleteTempDir removes one Subagent's TMPDIR on the remote Machine.
// A missing directory is not an error; symlinks at tmp and the suffix folder
// and non-directories are refused.
func (c Conn) DeleteTempDir(ctx context.Context, name string) error {
	suffix, ok := state.SubagentSuffix(name)
	if !ok {
		return nil
	}
	_, err := c.runScript(ctx, nil, []string{suffix}, shell.DeleteTempDirScript())
	return err
}
