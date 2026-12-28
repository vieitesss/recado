package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/peer"
)

const (
	pinLocalID      = "local-id"
	pinRemoteID     = "remote-id"
	pinLocalListen  = "10.0.0.1:17236"
	pinRemoteListen = "10.0.0.2:17236"
)

type pinFixture struct {
	local      *app
	localPath  string
	remotePath string
	localFP    string
	remoteFP   string
}

func writeMachinesFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func peerConfig(id, listen string) string {
	if listen == "" {
		return fmt.Sprintf("[self]\nid = %q\n", id)
	}
	return fmt.Sprintf("[self]\nid = %q\nlisten = %q\n", id, listen)
}

func newPinFixture(t *testing.T, localConfig, remoteConfig string) *pinFixture {
	t.Helper()
	localHome := t.TempDir()
	remoteHome := t.TempDir()
	localPath := filepath.Join(localHome, "recado", "machines.toml")
	remotePath := filepath.Join(remoteHome, "recado", "machines.toml")
	writeMachinesFile(t, localPath, localConfig)
	writeMachinesFile(t, remotePath, remoteConfig)
	localKey, err := peer.Load(localPath)
	if err != nil {
		t.Fatal(err)
	}
	remoteKey, err := peer.Load(remotePath)
	if err != nil {
		t.Fatal(err)
	}
	local, _ := newTestApp(t, false)
	local.Machines = &machine.Registry{Path: localPath, Kinds: map[string]machine.Kind{
		"fake": func(string) []string {
			return []string{os.Args[0], "-test.run=^TestRemoteDeliverHelper$", "--"}
		},
		"old": func(string) []string {
			return []string{"sh", "-c", `printf '%s\n' 'Manage remote machines' '' 'Usage:' '  recado machine [command]' '' 'Available Commands:' '  add         Add a machine' '  ls          List machines' '  rm          Remove a machine' '' 'Flags:' '  -h, --help   help for machine' '' 'Global Flags:' '      --json   print machine-readable JSON' '' 'Use "recado machine [command] --help" for more information about a command.'; exit 0`}
		},
		"garbage": func(string) []string {
			return []string{"sh", "-c", `printf '%s\n' 'recado machine identify: nothing here'; exit 0`}
		},
		"half": func(string) []string {
			return []string{"sh", "-c", `printf '%s\n' '{"id":"remote-id","listen":"10.0.0.2:17236"}'; exit 0`}
		},
		"hang": func(string) []string {
			return []string{"sh", "-c", `exec sleep 2`}
		},
		"down": func(string) []string {
			return []string{"sh", "-c", `printf '%s\n' 'ssh: connect to host rpi port 22: Connection refused' >&2; exit 255`}
		},
		"missing": func(string) []string {
			return []string{"sh", "-c", `printf '%s\n' 'sh: recado: command not found' >&2; exit 127`}
		},
	}}
	local.hostname = func() (string, error) { return "workstation.example", nil }
	local.stdinTerminal = func(io.Reader) bool { return true }
	t.Setenv("XDG_CONFIG_HOME", remoteHome)
	t.Setenv("RECADO_STATE_DIR", filepath.Join(t.TempDir(), "remote-state"))
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_ADDR", "")
	return &pinFixture{
		local: local, localPath: localPath, remotePath: remotePath,
		localFP: localKey.Fingerprint(), remoteFP: remoteKey.Fingerprint(),
	}
}

func fixtureRegistry(path string) *machine.Registry {
	kinds := machine.DefaultKinds()
	for _, name := range []string{"fake", "old", "garbage", "half", "hang", "down", "missing", "identity", "noisy", "plain", "sabotage", "banner", "holder"} {
		kinds[name] = func(string) []string { return nil }
	}
	return &machine.Registry{Path: path, Kinds: kinds}
}

func setMachineKind(f *pinFixture, name, script string) {
	f.local.Machines.Kinds[name] = func(string) []string { return []string{"sh", "-c", script} }
}

func hasControlChar(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r))
	}) >= 0
}

func installSabotageKind(t *testing.T, f *pinFixture, appendTOML string) {
	t.Helper()
	t.Setenv("PIN_RACE_PATH", f.localPath)
	script := fmt.Sprintf(`%s -test.run=^TestRemoteDeliverHelper$ -- recado "$@"; rc=$?; if [ "$rc" -eq 0 ] && [ "$2" = pin ]; then printf '%%s' %s >> "$PIN_RACE_PATH"; fi; exit $rc`,
		shellQuote(os.Args[0]), shellQuote(appendTOML))
	setMachineKind(f, "sabotage", script)
}

func lookupPeerAt(t *testing.T, path, name string) (machine.Peer, error) {
	t.Helper()
	return fixtureRegistry(path).LookupPeer(name)
}

func mustPeerAt(t *testing.T, path, name string) machine.Peer {
	t.Helper()
	p, err := lookupPeerAt(t, path, name)
	if err != nil {
		t.Fatalf("LookupPeer(%q) at %s: %v", name, path, err)
	}
	return p
}

func mustNoPeerAt(t *testing.T, path, name string) {
	t.Helper()
	if _, err := lookupPeerAt(t, path, name); !errors.Is(err, machine.ErrUnknownPeer) {
		t.Fatalf("LookupPeer(%q) at %s = %v, want ErrUnknownPeer", name, path, err)
	}
}

func mustMachineAt(t *testing.T, path, name string) machine.Machine {
	t.Helper()
	m, err := fixtureRegistry(path).Lookup(name)
	if err != nil {
		t.Fatalf("Lookup(%q) at %s: %v", name, path, err)
	}
	return m
}

type pinAddJSON struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Peer   bool   `json:"peer"`
}

func TestMachineAddPinsBothSidesAsPeers(t *testing.T) {
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
	f.local.hostname = func() (string, error) { return "My-Workstation.corp.example", nil }
	localKeyBefore, err := os.ReadFile(peer.KeyPath(f.localPath))
	if err != nil {
		t.Fatal(err)
	}
	remoteKeyBefore, err := os.ReadFile(peer.KeyPath(f.remotePath))
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi", "--json")
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(stdout), &fields); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	if len(fields) != 4 {
		t.Fatalf("machine add --json fields = %v, want name, kind, target, peer", fields)
	}
	got := decode[pinAddJSON](t, stdout)
	if got != (pinAddJSON{Name: "rpi", Kind: "fake", Target: "rpi", Peer: true}) {
		t.Fatalf("machine add --json = %+v", got)
	}
	const remoteName = "my-workstation"
	remotePeer := mustPeerAt(t, f.remotePath, remoteName)
	wantRemote := machine.Peer{Name: remoteName, ID: pinLocalID, Address: pinLocalListen, Key: f.localFP}
	if remotePeer != wantRemote {
		t.Fatalf("remote peer = %+v, want %+v", remotePeer, wantRemote)
	}
	localPeer := mustPeerAt(t, f.localPath, "rpi")
	wantLocal := machine.Peer{Name: "rpi", ID: pinRemoteID, Address: pinRemoteListen, Key: f.remoteFP}
	if localPeer != wantLocal {
		t.Fatalf("local peer = %+v, want %+v", localPeer, wantLocal)
	}
	for _, want := range []string{"rpi", remoteName, pinLocalID, pinRemoteID, pinLocalListen, pinRemoteListen, f.localFP, f.remoteFP, "y/N"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to contain %q", stderr, want)
		}
	}
	if strings.Contains(stdout, "y/N") || strings.Contains(stdout, "not pinned") {
		t.Errorf("stdout = %q, want the prompt on stderr only", stdout)
	}
	output := stdout + stderr
	if strings.Contains(output, "PRIVATE KEY") || strings.Contains(output, string(localKeyBefore)) || strings.Contains(output, string(remoteKeyBefore)) {
		t.Errorf("output leaked a private key: %q", output)
	}
	localKeyAfter, err := os.ReadFile(peer.KeyPath(f.localPath))
	if err != nil || string(localKeyAfter) != string(localKeyBefore) {
		t.Errorf("local private key changed: %v", err)
	}
	remoteKeyAfter, err := os.ReadFile(peer.KeyPath(f.remotePath))
	if err != nil || string(remoteKeyAfter) != string(remoteKeyBefore) {
		t.Errorf("remote private key changed: %v", err)
	}
}

func TestMachineAddAcceptsYes(t *testing.T) {
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
	if _, _, err := execStreams(t, f.local, "yes\n", "machine", "add", "rpi", "fake", "rpi"); err != nil {
		t.Fatalf("machine add: %v", err)
	}
	mustPeerAt(t, f.localPath, "rpi")
	mustPeerAt(t, f.remotePath, "workstation")
}

func TestMachineAddRefusalAndEndOfInputLeaveNotPinned(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
	}{
		{name: "no", input: "n\n"},
		{name: "empty line", input: "\n"},
		{name: "other answer", input: "yep\n"},
		{name: "end of input", input: ""},
		{name: "yes without newline", input: "y"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
			stdout, stderr, err := execStreams(t, f.local, tc.input, "machine", "add", "rpi", "fake", "rpi", "--json")
			if err != nil || exitCode(err) != 0 {
				t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
			}
			got := decode[pinAddJSON](t, stdout)
			if got != (pinAddJSON{Name: "rpi", Kind: "fake", Target: "rpi", Peer: false}) {
				t.Fatalf("machine add --json = %+v", got)
			}
			if !strings.Contains(stderr, "y/N") || !strings.Contains(stderr, "not pinned") {
				t.Fatalf("stderr = %q, want prompt and not pinned", stderr)
			}
			mustMachineAt(t, f.localPath, "rpi")
			mustNoPeerAt(t, f.localPath, "rpi")
			mustNoPeerAt(t, f.remotePath, "workstation")
		})
	}
}

func TestMachineAddNonTerminalDoesNotAskOrPin(t *testing.T) {
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
	f.local.stdinTerminal = nil // default: execStreams' strings.Reader is not a terminal
	stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi", "--json")
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
	}
	got := decode[pinAddJSON](t, stdout)
	if got != (pinAddJSON{Name: "rpi", Kind: "fake", Target: "rpi", Peer: false}) {
		t.Fatalf("machine add --json = %+v", got)
	}
	if strings.Contains(stderr, "y/N") {
		t.Errorf("stderr = %q, non-terminal stdin must not ask", stderr)
	}
	for _, want := range []string{"not pinned", "not a terminal", "recado machine add rpi fake rpi"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to contain %q", stderr, want)
		}
	}
	mustMachineAt(t, f.localPath, "rpi")
	mustNoPeerAt(t, f.localPath, "rpi")
	mustNoPeerAt(t, f.remotePath, "workstation")
}

func TestMachineAddWithoutListenIsNotAPeer(t *testing.T) {
	for _, tc := range []struct {
		name         string
		localConfig  string
		remoteConfig string
		reason       string
	}{
		{
			name:         "here",
			localConfig:  peerConfig(pinLocalID, ""),
			remoteConfig: peerConfig(pinRemoteID, pinRemoteListen),
			reason:       "this machine has no [self] listen address",
		},
		{
			name:         "there",
			localConfig:  peerConfig(pinLocalID, pinLocalListen),
			remoteConfig: peerConfig(pinRemoteID, ""),
			reason:       `machine "rpi" has no [self] listen address`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPinFixture(t, tc.localConfig, tc.remoteConfig)
			stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi", "--json")
			if err != nil || exitCode(err) != 0 {
				t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
			}
			got := decode[pinAddJSON](t, stdout)
			if got.Peer {
				t.Fatalf("machine add --json = %+v, want not a Peer", got)
			}
			if strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, "not a Peer") || !strings.Contains(stderr, tc.reason) {
				t.Fatalf("stderr = %q, want one line saying why it is not a Peer", stderr)
			}
			mustMachineAt(t, f.localPath, "rpi")
			mustNoPeerAt(t, f.localPath, "rpi")
			mustNoPeerAt(t, f.remotePath, "workstation")
		})
	}
}

func TestMachineAddOlderOrUnreachableIsNotAPeer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   string
		reason string
	}{
		{name: "older recado help", kind: "old", reason: "too old"},
		{name: "non-identity answer", kind: "garbage", reason: "wasn't understood"},
		{name: "identity missing fingerprint", kind: "half", reason: "wasn't understood"},
		{name: "unreachable", kind: "down", reason: "Connection refused"},
		{name: "recado missing", kind: "missing", reason: "not installed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
			stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", tc.kind, "rpi", "--json")
			if err != nil || exitCode(err) != 0 {
				t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
			}
			got := decode[pinAddJSON](t, stdout)
			if got != (pinAddJSON{Name: "rpi", Kind: tc.kind, Target: "rpi", Peer: false}) {
				t.Fatalf("machine add --json = %+v", got)
			}
			if strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, "not a Peer") || !strings.Contains(stderr, tc.reason) {
				t.Fatalf("stderr = %q, want one line with %q", stderr, tc.reason)
			}
			mustMachineAt(t, f.localPath, "rpi")
			mustNoPeerAt(t, f.localPath, "rpi")
			mustNoPeerAt(t, f.remotePath, "workstation")
		})
	}
}

func TestMachineAddNamesThisMachineThere(t *testing.T) {
	t.Run("short valid hostname keeps existing machine table", func(t *testing.T) {
		remoteConfig := peerConfig(pinRemoteID, pinRemoteListen) + "\n[machines.workstation]\nkind = \"ssh\"\ntarget = \"old-host\"\n"
		f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), remoteConfig)
		if _, _, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi"); err != nil {
			t.Fatalf("machine add: %v", err)
		}
		remotePeer := mustPeerAt(t, f.remotePath, "workstation")
		if remotePeer.ID != pinLocalID || remotePeer.Key != f.localFP {
			t.Fatalf("remote peer = %+v", remotePeer)
		}
		if m := mustMachineAt(t, f.remotePath, "workstation"); m.Kind != "ssh" || m.Target != "old-host" {
			t.Fatalf("existing remote machine = %+v, want kept", m)
		}
	})

	t.Run("invalid hostname characters are made valid", func(t *testing.T) {
		f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
		f.local.hostname = func() (string, error) { return "Dan's Laptop!.corp.example", nil }
		if _, _, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi"); err != nil {
			t.Fatalf("machine add: %v", err)
		}
		mustPeerAt(t, f.remotePath, "dan-s-laptop")
		mustPeerAt(t, f.localPath, "rpi")
	})

	t.Run("as chooses the name", func(t *testing.T) {
		f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
		stderrOut, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "--as", "chosen", "rpi", "fake", "rpi", "--json")
		if err != nil {
			t.Fatalf("machine add --as: %v, stderr %q", err, stderr)
		}
		if strings.Contains(stderrOut+stderr, "workstation") {
			t.Errorf("output mentions hostname despite --as: %q", stderrOut+stderr)
		}
		remotePeer := mustPeerAt(t, f.remotePath, "chosen")
		if remotePeer.ID != pinLocalID || remotePeer.Key != f.localFP {
			t.Fatalf("remote peer = %+v", remotePeer)
		}
		mustNoPeerAt(t, f.remotePath, "workstation")
	})
}

func TestMachineAddClashOnOtherSideNamesClash(t *testing.T) {
	conflictKey := "sha256:" + strings.Repeat("ab", 32)
	remoteConfig := peerConfig(pinRemoteID, pinRemoteListen) +
		"\n[peers.chosen]\nid = \"other-id\"\naddress = \"10.0.0.9:17236\"\nkey = " + strconv.Quote(conflictKey) + "\n"
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), remoteConfig)
	stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "--as", "chosen", "rpi", "fake", "rpi", "--json")
	if err == nil {
		t.Fatalf("machine add --as chosen succeeded, want clash error; stderr %q", stderr)
	}
	if exitCode(err) != 2 {
		t.Errorf("exit code = %d, want 2 (error %v)", exitCode(err), err)
	}
	for _, want := range []string{"chosen", "other-id", "already belongs"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty on error", stdout)
	}
	if !strings.Contains(stderr, "y/N") {
		t.Errorf("stderr = %q, want the prompt before the clash", stderr)
	}
	mustMachineAt(t, f.localPath, "rpi")
	mustNoPeerAt(t, f.localPath, "rpi")
	old := mustPeerAt(t, f.remotePath, "chosen")
	if old.ID != "other-id" || old.Key != conflictKey {
		t.Fatalf("remote peer changed on clash: %+v", old)
	}
}

func TestMachineAddAgainPinsAgainAndMarksChangedFingerprint(t *testing.T) {
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
	if _, _, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi"); err != nil {
		t.Fatalf("first machine add: %v", err)
	}
	oldFP := f.remoteFP
	if err := os.Remove(peer.KeyPath(f.remotePath)); err != nil {
		t.Fatal(err)
	}
	newRemoteKey, err := peer.Load(f.remotePath)
	if err != nil {
		t.Fatal(err)
	}
	newFP := newRemoteKey.Fingerprint()
	if newFP == oldFP {
		t.Fatal("remote key did not change")
	}
	stdout, stderr, err := execStreams(t, f.local, "yes\n", "machine", "add", "rpi", "fake", "rpi", "--json")
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("second machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
	}
	got := decode[pinAddJSON](t, stdout)
	if !got.Peer {
		t.Fatalf("machine add --json = %+v, want peer true", got)
	}
	for _, want := range []string{newFP, oldFP, "differs from pinned"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want changed fingerprint marker containing %q", stderr, want)
		}
	}
	localPeer := mustPeerAt(t, f.localPath, "rpi")
	if localPeer.Key != newFP || localPeer.ID != pinRemoteID || localPeer.Address != pinRemoteListen {
		t.Fatalf("local peer after repin = %+v, want new remote key", localPeer)
	}
	remotePeer := mustPeerAt(t, f.remotePath, "workstation")
	if remotePeer.Key != f.localFP || remotePeer.ID != pinLocalID {
		t.Fatalf("remote peer after repin = %+v", remotePeer)
	}
	for _, args := range [][]string{
		{"machine", "add", "rpi", "fake", "other"},
		{"machine", "add", "rpi", "old", "rpi"},
	} {
		_, stderr, err := execStreams(t, f.local, "y\n", args...)
		if err == nil || exitCode(err) != 2 || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("%v: exit %d, err %v, want existing machine error", args, exitCode(err), err)
		}
		if strings.Contains(stderr, "y/N") {
			t.Errorf("%v prompted before refusing different kind or target: %q", args, stderr)
		}
	}
	if m := mustMachineAt(t, f.localPath, "rpi"); m.Kind != "fake" || m.Target != "rpi" {
		t.Fatalf("machine changed after refused adds: %+v", m)
	}
	if p := mustPeerAt(t, f.localPath, "rpi"); p.Key != newFP {
		t.Fatalf("peer changed after refused adds: %+v", p)
	}
}

func TestMachineAddRejectsBadRemoteIdentityBeforePrompt(t *testing.T) {
	validKey := "sha256:" + strings.Repeat("ab", 32)
	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "control characters in id",
			body: `{"id":"remote-id\u001b]52;c;cHduZWQ=\u0007","listen":"10.0.0.2:17236","fingerprint":"` + validKey + `"}`,
		},
		{
			name: "control characters in address",
			body: `{"id":"remote-id","listen":"10.0.0.2:17236\nmachine rpi: FAKE LINE","fingerprint":"` + validKey + `"}`,
		},
		{
			name: "invalid id",
			body: `{"id":"Bad Id","listen":"10.0.0.2:17236","fingerprint":"` + validKey + `"}`,
		},
		{
			name: "invalid address",
			body: `{"id":"remote-id","listen":"bad address","fingerprint":"` + validKey + `"}`,
		},
		{
			name: "invalid fingerprint",
			body: `{"id":"remote-id","listen":"10.0.0.2:17236","fingerprint":"sha256:nothex"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
			setMachineKind(f, "identity", fmt.Sprintf("printf '%%s\\n' %s", shellQuote(tc.body)))
			stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "identity", "rpi", "--json")
			if err != nil || exitCode(err) != 0 {
				t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
			}
			got := decode[pinAddJSON](t, stdout)
			if got.Peer {
				t.Fatalf("machine add --json = %+v, want not a Peer", got)
			}
			if strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, "not a Peer") {
				t.Fatalf("stderr = %q, want one line saying why it is not a Peer", stderr)
			}
			if hasControlChar(stderr) {
				t.Errorf("stderr = %q, want no control characters", stderr)
			}
			if strings.Contains(stderr, "y/N") {
				t.Errorf("stderr = %q, want no prompt before refusing a bad identity", stderr)
			}
			mustMachineAt(t, f.localPath, "rpi")
			mustNoPeerAt(t, f.localPath, "rpi")
			mustNoPeerAt(t, f.remotePath, "workstation")
		})
	}
}

func TestMachineAddNoisyLoginShellDoesNotSayTooOld(t *testing.T) {
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
	script := fmt.Sprintf(`echo Welcome to far; exec %s -test.run=^TestRemoteDeliverHelper$ -- recado "$@"`, shellQuote(os.Args[0]))
	setMachineKind(f, "banner", script)
	stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "banner", "rpi", "--json")
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
	}
	if decode[pinAddJSON](t, stdout).Peer {
		t.Fatalf("machine add --json = %s, want not a Peer", stdout)
	}
	if strings.Contains(stderr, "too old") {
		t.Errorf("stderr = %q, want no too-old claim for a shell banner", stderr)
	}
	for _, want := range []string{"not a Peer", "wasn't understood", "shell"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to contain %q", stderr, want)
		}
	}
	mustNoPeerAt(t, f.localPath, "rpi")
	mustNoPeerAt(t, f.remotePath, "workstation")
}

func TestMachineAddSanitizesRemoteStderr(t *testing.T) {
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
	setMachineKind(f, "noisy", `printf 'boom \033]0;OWNED\007 bad\nsecond \033[31mline\n' >&2; exit 255`)
	stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "noisy", "rpi", "--json")
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
	}
	got := decode[pinAddJSON](t, stdout)
	if got.Peer {
		t.Fatalf("machine add --json = %+v, want not a Peer", got)
	}
	if strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, "not a Peer") || !strings.Contains(stderr, "boom") {
		t.Fatalf("stderr = %q, want one line with the remote failure", stderr)
	}
	if hasControlChar(stderr) {
		t.Errorf("stderr = %q, want no control characters", stderr)
	}
	mustMachineAt(t, f.localPath, "rpi")
}

func TestMachineAddLocalConflictRefusedBeforePrompt(t *testing.T) {
	blockerKey := "sha256:" + strings.Repeat("cd", 32)
	localConfig := peerConfig(pinLocalID, pinLocalListen) +
		"\n[peers.blocker]\nid = \"" + pinRemoteID + "\"\naddress = \"10.0.0.9:17236\"\nkey = " + strconv.Quote(blockerKey) + "\n"
	f := newPinFixture(t, localConfig, peerConfig(pinRemoteID, pinRemoteListen))
	stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi", "--json")
	if err == nil {
		t.Fatalf("machine add succeeded, want local conflict error; stderr %q", stderr)
	}
	if exitCode(err) != 2 {
		t.Errorf("exit code = %d, want 2 (error %v)", exitCode(err), err)
	}
	for _, want := range []string{"already used by peer", "blocker"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty on error", stdout)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing printed before the conflict error", stderr)
	}
	mustMachineAt(t, f.localPath, "rpi")
	mustNoPeerAt(t, f.localPath, "rpi")
	mustNoPeerAt(t, f.remotePath, "workstation")
	if blocker := mustPeerAt(t, f.localPath, "blocker"); blocker.ID != pinRemoteID || blocker.Key != blockerKey {
		t.Fatalf("local blocker changed: %+v", blocker)
	}
}

func TestMachineAddIdentifyCreatesNothingWithoutListen(t *testing.T) {
	for _, tc := range []struct {
		name         string
		remoteConfig string
	}{
		{name: "no self id", remoteConfig: ""},
		{name: "self id but no listen", remoteConfig: peerConfig(pinRemoteID, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), tc.remoteConfig)
			if err := os.Remove(peer.KeyPath(f.remotePath)); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(f.remotePath)
			if err != nil {
				t.Fatal(err)
			}
			stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi", "--json")
			if err != nil || exitCode(err) != 0 {
				t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
			}
			got := decode[pinAddJSON](t, stdout)
			if got.Peer {
				t.Fatalf("machine add --json = %+v, want not a Peer", got)
			}
			if strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, "not a Peer") || !strings.Contains(stderr, "no [self] listen address") {
				t.Fatalf("stderr = %q, want one line saying there is no listen address", stderr)
			}
			after, err := os.ReadFile(f.remotePath)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(before) {
				t.Errorf("remote machines.toml changed:\n%s\nwant:\n%s", after, before)
			}
			if _, err := os.Stat(peer.KeyPath(f.remotePath)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("remote peer.key stat = %v, want it not created", err)
			}
			mustMachineAt(t, f.localPath, "rpi")
			mustNoPeerAt(t, f.localPath, "rpi")
		})
	}
}

func TestMachineAddInvalidHostnameNonTerminalAddsAndHints(t *testing.T) {
	t.Run("non-terminal adds and hints with --as NAME", func(t *testing.T) {
		f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
		f.local.hostname = func() (string, error) { return "local", nil }
		f.local.stdinTerminal = nil
		stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi", "--json")
		if err != nil || exitCode(err) != 0 {
			t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
		}
		got := decode[pinAddJSON](t, stdout)
		if got != (pinAddJSON{Name: "rpi", Kind: "fake", Target: "rpi", Peer: false}) {
			t.Fatalf("machine add --json = %+v", got)
		}
		if strings.Contains(stderr, "y/N") {
			t.Errorf("stderr = %q, non-terminal stdin must not ask", stderr)
		}
		for _, want := range []string{"not pinned", "not a terminal", "--as NAME", "rpi fake rpi"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, want)
			}
		}
		mustMachineAt(t, f.localPath, "rpi")
		mustNoPeerAt(t, f.localPath, "rpi")
		mustNoPeerAt(t, f.remotePath, "workstation")
	})

	t.Run("terminal refuses before the prompt", func(t *testing.T) {
		f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
		f.local.hostname = func() (string, error) { return "local", nil }
		stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi", "--json")
		if err == nil {
			t.Fatalf("machine add succeeded, want invalid hostname error; stderr %q", stderr)
		}
		if exitCode(err) != 1 {
			t.Errorf("exit code = %d, want 1 (error %v)", exitCode(err), err)
		}
		for _, want := range []string{"does not make a valid name", "--as"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to contain %q", err, want)
			}
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty on error", stdout)
		}
		if strings.Contains(stderr, "y/N") {
			t.Errorf("stderr = %q, want no prompt before the hostname error", stderr)
		}
		mustMachineAt(t, f.localPath, "rpi")
		mustNoPeerAt(t, f.localPath, "rpi")
		mustNoPeerAt(t, f.remotePath, "workstation")
	})
}

func TestMachineAddMarksLocalFingerprintChangedOnOtherSide(t *testing.T) {
	oldKey := "sha256:" + strings.Repeat("ef", 32)
	remoteConfig := peerConfig(pinRemoteID, pinRemoteListen) +
		"\n[peers.workstation]\nid = \"" + pinLocalID + "\"\naddress = \"10.0.0.9:17236\"\nkey = " + strconv.Quote(oldKey) + "\n"
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), remoteConfig)
	stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi", "--json")
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
	}
	if !decode[pinAddJSON](t, stdout).Peer {
		t.Fatalf("machine add --json = %s, want peer true", stdout)
	}
	var localLine string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "machine workstation:") {
			localLine = line
		}
	}
	for _, want := range []string{"machine workstation:", pinLocalID, pinLocalListen, f.localFP, "differs from pinned", oldKey} {
		if !strings.Contains(localLine, want) {
			t.Errorf("local prompt line = %q, want it to contain %q", localLine, want)
		}
	}
	remotePeer := mustPeerAt(t, f.remotePath, "workstation")
	wantRemote := machine.Peer{Name: "workstation", ID: pinLocalID, Address: pinLocalListen, Key: f.localFP}
	if remotePeer != wantRemote {
		t.Fatalf("remote peer = %+v, want %+v", remotePeer, wantRemote)
	}
	mustPeerAt(t, f.localPath, "rpi")
}

func TestMachineAddIdentityWithoutPinnedInfoMakesNoMark(t *testing.T) {
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
	body := `{"id":"remote-id","listen":"10.0.0.2:17236","fingerprint":"` + f.remoteFP + `"}`
	setMachineKind(f, "plain", fmt.Sprintf("printf '%%s\\n' %s", shellQuote(body)))
	_, stderr, err := execStreams(t, f.local, "n\n", "machine", "add", "rpi", "plain", "rpi", "--json")
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
	}
	if strings.Contains(stderr, "differs from pinned") {
		t.Fatalf("stderr = %q, want no differs mark without pinned information", stderr)
	}
}

func TestMachineAddInvalidPinnedEntryIsIgnoredAndNotPrinted(t *testing.T) {
	bad := "\x1b\x07\n\u202e"
	validKey := "sha256:" + strings.Repeat("ab", 32)
	for _, tc := range []struct {
		name   string
		mutate func(*machine.Peer)
	}{
		{name: "key", mutate: func(p *machine.Peer) { p.Key = bad }},
		{name: "name", mutate: func(p *machine.Peer) { p.Name = bad }},
		{name: "address", mutate: func(p *machine.Peer) { p.Address = bad }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
			entry := machine.Peer{Name: "workstation", ID: pinLocalID, Address: "10.0.0.9:17236", Key: validKey}
			tc.mutate(&entry)
			payload, err := json.Marshal(struct {
				ID          string         `json:"id"`
				Listen      string         `json:"listen"`
				Fingerprint string         `json:"fingerprint"`
				Pinned      []machine.Peer `json:"pinned"`
			}{pinRemoteID, pinRemoteListen, f.remoteFP, []machine.Peer{entry}})
			if err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf(`case "$*" in *identify*) printf '%%s\n' %s ;; *) exec %s -test.run=^TestRemoteDeliverHelper$ -- recado "$@" ;; esac`,
				shellQuote(string(payload)), shellQuote(os.Args[0]))
			setMachineKind(f, "identity", script)
			stdout, stderr, err := execStreams(t, f.local, "yes\n", "machine", "add", "rpi", "identity", "rpi", "--json")
			if err != nil || exitCode(err) != 0 {
				t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
			}
			if !decode[pinAddJSON](t, stdout).Peer {
				t.Fatalf("machine add --json = %s, want peer true", stdout)
			}
			if hasControlChar(stderr) {
				t.Errorf("stderr = %q, want no control or format characters from the pinned entry", stderr)
			}
			if strings.Count(stderr, "\n") != 2 {
				t.Errorf("stderr = %q, want exactly the two summary lines before the prompt", stderr)
			}
			if strings.Contains(stderr, "differs from pinned") {
				t.Errorf("stderr = %q, want an invalid pinned entry treated as absent", stderr)
			}
			localPeer := mustPeerAt(t, f.localPath, "rpi")
			if localPeer.Key != f.remoteFP || localPeer.ID != pinRemoteID || localPeer.Address != pinRemoteListen {
				t.Fatalf("local peer = %+v, want the remote's valid identity", localPeer)
			}
			remotePeer := mustPeerAt(t, f.remotePath, "workstation")
			if remotePeer.Key != f.localFP || remotePeer.ID != pinLocalID || remotePeer.Address != pinLocalListen {
				t.Fatalf("remote peer = %+v, want the pin written as a new one", remotePeer)
			}
		})
	}
}

func TestMachineAddIdentifyTimesOutAsUnreachable(t *testing.T) {
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
	f.local.peerTimeout = 100 * time.Millisecond
	start := time.Now()
	stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "hang", "rpi", "--json")
	elapsed := time.Since(start)
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("machine add took %s, want the identity wait bounded", elapsed)
	}
	got := decode[pinAddJSON](t, stdout)
	if got.Peer {
		t.Fatalf("machine add --json = %+v, want not a Peer", got)
	}
	for _, want := range []string{"not a Peer", "timed out", "deadline exceeded"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to contain %q", stderr, want)
		}
	}
	if strings.Contains(stderr, "too old") {
		t.Errorf("stderr = %q, want timeout unreachable, not too old", stderr)
	}
	mustMachineAt(t, f.localPath, "rpi")
	mustNoPeerAt(t, f.localPath, "rpi")
	mustNoPeerAt(t, f.remotePath, "workstation")
}

func TestMachineAddIdentifyDoesNotWaitForStderrHolder(t *testing.T) {
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
	f.local.peerTimeout = 200 * time.Millisecond
	pidFile := filepath.Join(t.TempDir(), "holder.pid")
	f.local.Machines.Kinds["holder"] = func(string) []string {
		script := fmt.Sprintf(`sleep 3 >/dev/null & echo $! > %s; exec sleep 3`, shellQuote(pidFile))
		return []string{"sh", "-c", script}
	}
	t.Cleanup(func() {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		var pid int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid); err != nil {
			return
		}
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	})
	start := time.Now()
	stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "holder", "rpi", "--json")
	elapsed := time.Since(start)
	if err != nil || exitCode(err) != 0 {
		t.Fatalf("machine add: exit %d, err %v, stderr %q", exitCode(err), err, stderr)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("machine add took %s, want the timeout plus a short WaitDelay while stderr is still held", elapsed)
	}
	if decode[pinAddJSON](t, stdout).Peer {
		t.Fatalf("machine add --json = %s, want not a Peer", stdout)
	}
	for _, want := range []string{"not a Peer", "timed out"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to contain %q", stderr, want)
		}
	}
	mustNoPeerAt(t, f.localPath, "rpi")
	mustNoPeerAt(t, f.remotePath, "workstation")
}

func TestMachineAddFailureHereAfterWritingThere(t *testing.T) {
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
	racerKey := "sha256:" + strings.Repeat("cd", 32)
	installSabotageKind(t, f, "\n[peers.racer]\nid = \""+pinRemoteID+"\"\naddress = \"10.0.0.8:17236\"\nkey = "+strconv.Quote(racerKey)+"\n")
	stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "sabotage", "rpi", "--json")
	if err == nil {
		t.Fatalf("machine add succeeded, want failure after writing the other side; stderr %q", stderr)
	}
	if exitCode(err) != 2 {
		t.Errorf("exit code = %d, want 2 (error %v)", exitCode(err), err)
	}
	for _, want := range []string{"[peers.workstation]", "rpi", "machines.toml", "remove", pinLocalID, pinLocalListen, f.localFP, "racer"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty on error", stdout)
	}
	if !strings.Contains(stderr, "y/N") {
		t.Errorf("stderr = %q, want the prompt before the failure", stderr)
	}
	remotePeer := mustPeerAt(t, f.remotePath, "workstation")
	wantRemote := machine.Peer{Name: "workstation", ID: pinLocalID, Address: pinLocalListen, Key: f.localFP}
	if remotePeer != wantRemote {
		t.Fatalf("remote peer = %+v, want %+v", remotePeer, wantRemote)
	}
	mustNoPeerAt(t, f.localPath, "rpi")
	if racer := mustPeerAt(t, f.localPath, "racer"); racer.ID != pinRemoteID || racer.Key != racerKey {
		t.Fatalf("local racer changed: %+v", racer)
	}
}

func TestMachineAddFailureHereRestoresPreviousRemotePin(t *testing.T) {
	oldAddress := "10.0.0.9:17236"
	oldKey := "sha256:" + strings.Repeat("ef", 32)
	remoteConfig := peerConfig(pinRemoteID, pinRemoteListen) +
		"\n[peers.workstation]\nid = \"" + pinLocalID + "\"\naddress = " + strconv.Quote(oldAddress) + "\nkey = " + strconv.Quote(oldKey) + "\n"
	f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), remoteConfig)
	racerKey := "sha256:" + strings.Repeat("cd", 32)
	installSabotageKind(t, f, "\n[peers.racer]\nid = \""+pinRemoteID+"\"\naddress = \"10.0.0.8:17236\"\nkey = "+strconv.Quote(racerKey)+"\n")
	stdout, stderr, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "sabotage", "rpi", "--json")
	if err == nil {
		t.Fatalf("machine add succeeded, want failure after writing the other side; stderr %q", stderr)
	}
	if exitCode(err) != 2 {
		t.Errorf("exit code = %d, want 2 (error %v)", exitCode(err), err)
	}
	for _, want := range []string{"[peers.workstation]", "rpi", "machines.toml", "restore", oldAddress, oldKey} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "remove that table") {
		t.Errorf("error = %q, want restore advice for a replaced pin, not removal", err)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty on error", stdout)
	}
	remotePeer := mustPeerAt(t, f.remotePath, "workstation")
	wantRemote := machine.Peer{Name: "workstation", ID: pinLocalID, Address: pinLocalListen, Key: f.localFP}
	if remotePeer != wantRemote {
		t.Fatalf("remote peer = %+v, want %+v", remotePeer, wantRemote)
	}
	mustNoPeerAt(t, f.localPath, "rpi")
}
