package main

import (
	"bytes"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
)

const installURL = "https://recado.vieitesss.eu/install"

const mainModule = "github.com/vieitesss/recado"

const defaultInstallCmd = `set -e; f=$(mktemp); trap 'rm -f "$f"' EXIT; curl -fsSL ` + installURL + ` -o "$f"; sh "$f"`

// mainInstallCmd builds main from source and moves it over the running binary.
// It builds into a temp directory inside the install dir, as install.sh does:
// writing the install dir directly replaces a running binary in place when the
// directory is not writable, and macOS then kills that binary at the next run.
const mainInstallCmd = `set -e; d=$(mktemp -d "$RECADO_INSTALL_DIR/.recado.XXXXXX"); trap 'rm -rf "$d"' EXIT; GOBIN="$d" go install github.com/vieitesss/recado/cmd/recado@main; mv -f "$d/recado" "$RECADO_INSTALL_DIR/${RECADO_INSTALL_NAME:-recado}"`

func (a *app) newUpdateCmd() *cobra.Command {
	var fromMain bool
	update := &cobra.Command{
		Use:     "update",
		Aliases: []string{"upgrade"},
		Short:   "Install the latest recado and refresh its skill and shims",
		Long: `Install the latest recado over the running binary, then run "recado skill setup"
with the new binary, so the skill stubs and shims match it. Setup also
restarts every running relay of this state directory with that binary, after
any push it has in progress. A relay it cannot stop is left running, with a
warning that says how to stop it. Setup also ends every running Outbox follow
of this state directory, so a Relay reconnects with the new binary, and warns
of a follow it cannot end.

The install command is $RECADO_INSTALL_CMD, else the install script at
` + installURL + `. It runs with RECADO_INSTALL_DIR set to the running
binary's directory and RECADO_INSTALL_NAME to its file name.

With --main the install command is ` + mainInstallCmd + ` instead, so
the binary is built from the main branch and needs the Go toolchain on
PATH. It fetches recado itself from GitHub, keeping any GONOPROXY or
GOPRIVATE patterns already set. $RECADO_INSTALL_CMD overrides both.`,
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			bin, err := a.runningBinary()
			if err != nil {
				return err
			}
			dir := filepath.Dir(bin)
			before, statErr := os.Stat(bin)
			install := os.Getenv("RECADO_INSTALL_CMD")
			if install == "" {
				install = defaultInstallCmd
				if fromMain {
					if _, err := osexec.LookPath("go"); err != nil {
						return fmt.Errorf("--main builds recado from source and needs the Go toolchain: %w", err)
					}
					install = mainInstallCmd
				}
			}
			c := osexec.Command("sh", "-c", install)
			c.Env = append(os.Environ(), "RECADO_INSTALL_DIR="+dir, "RECADO_INSTALL_NAME="+filepath.Base(bin), "RECADO_UPDATING=1")
			if fromMain {
				c.Env = append(c.Env, "GOBIN="+dir,
					// Build for the running binary's platform: a caller's
					// cross-compilation cannot install into GOBIN. An empty
					// GOFLAGS would fall back to a "go env -w" value, so a
					// vendor flag in the caller's shell is overridden.
					"GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH, "GOFLAGS=-mod=mod",
					"GONOPROXY="+mainGonoproxy())
			}
			c.Stdout, c.Stderr = out, cmd.ErrOrStderr()
			if err := a.runCmd(c); err != nil {
				return fmt.Errorf("install failed (%s): %w", install, err)
			}
			unchanged := false
			if statErr == nil {
				if after, err := os.Stat(bin); err == nil {
					unchanged = os.SameFile(before, after) && before.ModTime().Equal(after.ModTime()) && before.Size() == after.Size()
				}
			}
			setup := osexec.Command(bin, "skill", "setup")
			setup.Stdout, setup.Stderr = out, cmd.ErrOrStderr()
			if err := a.runCmd(setup); err != nil {
				return fmt.Errorf("%s skill setup failed: %w", bin, err)
			}
			if unchanged {
				fmt.Fprintf(out, "install succeeded but %s did not change: the install script may be older and ignore RECADO_INSTALL_NAME\n", bin)
				return nil
			}
			var versionOut bytes.Buffer
			vc := osexec.Command(bin, "--version")
			vc.Stdout = &versionOut
			vc.Stderr = cmd.ErrOrStderr()
			if err := a.runCmd(vc); err != nil {
				return fmt.Errorf("%s --version failed: %w", bin, err)
			}
			installed := strings.TrimSpace(versionOut.String())
			installed = strings.TrimPrefix(installed, "recado ")
			if installed == "" {
				fmt.Fprintf(out, "updated  %s\n", bin)
				return nil
			}
			fmt.Fprintf(out, "updated  %s (%s)\n", bin, installed)
			return nil
		}),
	}
	update.Flags().BoolVar(&fromMain, "main", false, "build and install the main branch from source (needs Go)")
	return update
}

// mainGonoproxy returns the GONOPROXY for a --main build: the patterns the
// owner already has in effect, including those set with "go env -w", plus the
// recado module so Go fetches main from GitHub instead of a proxy's cached copy.
func mainGonoproxy() string {
	existing := ""
	if out, err := osexec.Command("go", "env", "GONOPROXY").Output(); err == nil {
		existing = strings.TrimSpace(string(out))
	} else {
		existing = strings.TrimSpace(os.Getenv("GONOPROXY"))
		if existing == "" {
			existing = strings.TrimSpace(os.Getenv("GOPRIVATE"))
		}
	}
	var patterns []string
	found := false
	for _, p := range strings.Split(existing, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if p == mainModule {
			found = true
		}
		patterns = append(patterns, p)
	}
	if !found {
		patterns = append(patterns, mainModule)
	}
	return strings.Join(patterns, ",")
}

func (a *app) runCmd(c *osexec.Cmd) error {
	if a.execCmd != nil {
		return a.execCmd(c)
	}
	return c.Run()
}

func (a *app) runningBinary() (string, error) {
	exe := os.Executable
	if a.executable != nil {
		exe = a.executable
	}
	path, err := exe()
	if err != nil {
		return "", fmt.Errorf("find the running recado: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return path, nil
}
