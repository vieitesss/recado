package launch_test

import (
	"path/filepath"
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
			if tc.host != "rpi" { // newRemoteFixture holds rpi's already
				holdRelayInstanceLock(t, rf.fixture, tc.host) // start no real Relay
			}

			_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
				"launch", "--host", tc.host, "--stage", "build", "--item", "widget")
			if code != 0 {
				t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
			}
			assertContains(t, rf.readLog("ssh.log"), tc.target)
		})
	}
}

func TestLSAndPlaceReportBrokenMachinesTOML(t *testing.T) {
	const broken = "[machines.rpi]\nkind = \"ssh\"\ntarget = \"-oProxyCommand=evil\"\n"

	t.Run("ls", func(t *testing.T) {
		f := newFixture(t)
		f.writeMachinesTOML(broken)
		_, stderr, code := f.run("ls")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		path := filepath.Join(f.home, ".config", "recado", "machines.toml")
		assertContains(t, stderr, path+":3:")
		assertContains(t, stderr, "invalid machine target")
	})

	t.Run("place", func(t *testing.T) {
		pf := newPlaceFixture(t)
		pf.writeMachinesTOML(broken)
		_, stderr, code := pf.run("place")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		path := filepath.Join(pf.home, ".config", "recado", "machines.toml")
		assertContains(t, stderr, path+":3:")
		assertContains(t, stderr, "invalid machine target")
	})
}

func TestLSAndPlaceKeepMachinesFileOrder(t *testing.T) {
	const content = `
[machines.zeta]
kind = "ssh"
target = "zeta-host"

[machines.alpha]
kind = "ssh"
target = "alpha-host"
`

	t.Run("ls", func(t *testing.T) {
		f := newFixture(t)
		f.writeMachinesTOML(content)
		f.failSSHTarget("zeta-host")
		f.failSSHTarget("alpha-host")
		stdout, stderr, code := f.run("ls")
		if code != 0 {
			t.Fatalf("ls exit code = %d, want 0; stderr:\n%s", code, stderr)
		}
		zeta := strings.Index(stdout, "zeta unreachable")
		alpha := strings.Index(stdout, "alpha unreachable")
		if zeta < 0 || alpha < 0 || zeta > alpha {
			t.Fatalf("expected zeta before alpha in file order, got:\n%s", stdout)
		}
	})

	t.Run("place", func(t *testing.T) {
		pf := newPlaceFixture(t)
		pf.writeMachinesTOML(content)
		stdout, stderr, code := pf.run("place")
		if code != 0 {
			t.Fatalf("place exit code = %d, want 0; stderr:\n%s", code, stderr)
		}
		zeta := strings.Index(stdout, "zeta ")
		alpha := strings.Index(stdout, "alpha ")
		if zeta < 0 || alpha < 0 || zeta > alpha {
			t.Fatalf("expected zeta before alpha in file order, got:\n%s", stdout)
		}
	})
}
