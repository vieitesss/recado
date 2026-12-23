package main

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/vieitesss/recado/internal/launch"
)

// newSubagentCmd hands its arguments to the Launcher as they are: it parses its
// own flags and has its own exit codes.
func newSubagentCmd() *cobra.Command {
	return &cobra.Command{
		Use:                "subagent COMMAND",
		Short:              "Launch subagents and follow their work",
		Long:               launch.Usage,
		DisableFlagParsing: true,
		Run:                func(_ *cobra.Command, args []string) { os.Exit(launch.Main(args)) },
	}
}
