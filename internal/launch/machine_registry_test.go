package launch_test

import (
	"strings"
	"testing"
)

var machineNameCases = []struct {
	name    string
	content string
	host    string
	target  string
}{
	{
		name:    "dotted name",
		content: "[machines.\"my.box\"]\nkind = \"ssh\"\ntarget = \"box-ssh\"\n",
		host:    "my.box",
		target:  "box-ssh",
	},
	{
		name:    "BOM before first machine",
		content: "\ufeff[machines.rpi]\nkind = \"ssh\"\ntarget = \"pi-ssh\"\n",
		host:    "rpi",
		target:  "pi-ssh",
	},
}

func TestLSReadsDottedAndBOMHosts(t *testing.T) {
	for _, tc := range machineNameCases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.writeMachinesTOML(tc.content)
			f.failSSHTarget(tc.target)

			stdout, stderr, code := f.run("ls")
			if code != 0 {
				t.Fatalf("ls exit code = %d, want 0; stderr:\n%s", code, stderr)
			}
			want := tc.host + " unreachable"
			for _, line := range strings.Split(stdout, "\n") {
				if line == want {
					return
				}
			}
			t.Fatalf("ls output has no %q line:\n%s", want, stdout)
		})
	}
}

func TestPlaceReadsDottedAndBOMHosts(t *testing.T) {
	for _, tc := range machineNameCases {
		t.Run(tc.name, func(t *testing.T) {
			pf := newPlaceFixture(t)
			pf.writeMachinesTOML(tc.content)

			stdout, stderr, code := pf.run("place")
			if code != 0 {
				t.Fatalf("place exit code = %d, want 0; stderr:\n%s", code, stderr)
			}
			if hostLine(stdout, tc.host) == "" {
				t.Fatalf("place output has no %s host line:\n%s", tc.host, stdout)
			}
			assertContains(t, pf.readLog("ssh.log"), tc.target)
		})
	}
}

func TestRemoteLaunchLooksUpDottedAndBOMHosts(t *testing.T) {
	for _, tc := range machineNameCases {
		t.Run(tc.name, func(t *testing.T) {
			rf := newRemoteFixture(t)
			rf.writeMachinesTOML(tc.content)

			_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
				"launch", "--host", tc.host, "--stage", "build", "--item", "widget")
			if code != 0 {
				t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
			}
			assertContains(t, rf.readLog("ssh.log"), tc.target)
		})
	}
}
