// Package rexcli builds the rex commands recado runs about something it names
// by id or label.
package rexcli

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// Command is exec.CommandContext for rex, without REX_BLOCK and REX_SESSION.
// Inside Rex they say where the caller sits, and rex then looks a block or a
// window up only in that session. A call that asks where the caller is, such as
// whoami, must not use Command.
func Command(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == "REX_BLOCK" || name == "REX_SESSION"
	})
	return cmd
}
