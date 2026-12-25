package launch_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoteLaunchProbesRecadoAttachmentsOnce(t *testing.T) {
	rf := newRemoteFixture(t)
	stdout, stderr, code := rf.runInDir(rf.workRepo, "Build the probed widget.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "probed")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	parseLaunchJSON(t, stdout)
	probeLog := rf.readLog("recado.log")
	if got := strings.Count(probeLog, "outbox --attachments --help"); got != 1 {
		t.Fatalf("remote recado probe ran %d times, want 1; log:\n%s", got, probeLog)
	}
	rec := rf.onlyRecord()
	sendLine := completionCommand(t, rf.readLog("prompt.md"))
	if !strings.Contains(sendLine, " --file "+rec.RemoteReport+" ") {
		t.Fatalf("completion command = %q, want --file %s", sendLine, rec.RemoteReport)
	}
	assertNotContains(t, stderr, "update recado")
}

func TestRemoteLaunchFallbackWhenRecadoProbeFails(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		stderrLine string
	}{
		{"old recado exits 2 with unknown flag", 2, "recado: unknown flag: --attachments"},
		{"other probe failure exits 1", 1, "recado: probe failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rf := newRemoteFixture(t)
			probeLog := filepath.Join(rf.root, "remote-recado.log")
			remoteLocalBin := filepath.Join(rf.remoteHome, ".local", "bin")
			if err := os.MkdirAll(remoteLocalBin, 0o755); err != nil {
				t.Fatalf("mkdir remote local bin: %v", err)
			}
			// Place it in ~/.local/bin, which the Subagent's shell puts first
			// through shell.PathPrefix, ahead of the fixture's recent recado.
			writeExe(t, filepath.Join(remoteLocalBin, "recado"), fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
printf '%%s\n' %q >&2
exit %d
`, probeLog, tc.stderrLine, tc.status))

			stdout, stderr, code := rf.runInDir(rf.workRepo, "Build with failing probe.\n",
				"launch", "--host", "rpi", "--stage", "build", "--item", "oldrecado")
			if code != 0 {
				t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
			}
			parseLaunchJSON(t, stdout)
			prompt := rf.readLog("prompt.md")
			sendLine := completionCommand(t, prompt)
			assertNotContains(t, sendLine, "--file")
			assertNotContains(t, prompt, "on the launching machine")

			var warnings []string
			for _, line := range strings.Split(strings.TrimRight(stderr, "\n"), "\n") {
				if strings.Contains(line, "update recado") {
					warnings = append(warnings, line)
				}
			}
			if len(warnings) != 1 {
				t.Fatalf("stderr has %d update-recado lines, want 1:\n%s", len(warnings), stderr)
			}
			assertContains(t, warnings[0], "rpi")
			assertContains(t, warnings[0], "reports attached")

			data, err := os.ReadFile(probeLog)
			if err != nil {
				t.Fatalf("read remote recado probe log: %v", err)
			}
			if got := strings.TrimSpace(string(data)); got != "outbox --attachments --help" {
				t.Fatalf("remote recado probe args = %q, want %q", got, "outbox --attachments --help")
			}
			assertContains(t, rf.readLog("ssh.log"), "outbox --attachments --help")
		})
	}
}
