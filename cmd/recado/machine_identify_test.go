package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/peer"
)

func identifyApp(t *testing.T, config string) (*app, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "recado", "machines.toml")
	writeMachinesFile(t, path, config)
	a, _ := newTestApp(t, false)
	a.Machines = &machine.Registry{Path: path, Kinds: machine.DefaultKinds()}
	return a, path
}

// The owner compares this line with the one machine add printed for this
// machine, so both use the same words.
func TestMachineIdentifyPrintsWhatMachineAddPrints(t *testing.T) {
	a, path := identifyApp(t, peerConfig(pinLocalID, "192.0.2.10"))
	stdout, stderr, err := execStreams(t, a, "", "machine", "identify")
	if err != nil || stderr != "" {
		t.Fatalf("machine identify: err %v, stderr %q", err, stderr)
	}
	key, err := peer.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "this machine: id " + pinLocalID + ", address 192.0.2.10:17236, fingerprint " + key.Fingerprint() + "\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func TestMachineIdentifyWithoutListenSaysWhatToSet(t *testing.T) {
	for name, config := range map[string]string{"no file content": "", "self without listen": peerConfig(pinLocalID, "")} {
		t.Run(name, func(t *testing.T) {
			a, path := identifyApp(t, config)
			stdout, stderr, err := execStreams(t, a, "", "machine", "identify")
			if err != nil || stderr != "" {
				t.Fatalf("machine identify: err %v, stderr %q", err, stderr)
			}
			want := "this machine has no [self] listen address; set listen under [self] in " + path +
				" to this machine's IP address on the network the two machines share\n"
			if stdout != want {
				t.Errorf("stdout = %q, want %q", stdout, want)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != config {
				t.Errorf("machines.toml = %q, %v; want it unchanged", data, err)
			}
		})
	}
}

func TestMachineIdentifyJSONIsWhatOtherMachinesRead(t *testing.T) {
	a, path := identifyApp(t, peerConfig(pinLocalID, "192.0.2.10"))
	key, err := peer.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"id\": \"" + pinLocalID + "\",\n  \"listen\": \"192.0.2.10:17236\",\n  \"fingerprint\": \"" + key.Fingerprint() + "\"\n}\n"
	if stdout := mustExec(t, a, "", "machine", "identify", "--json"); stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	a, _ = identifyApp(t, "")
	want = "{\n  \"id\": \"\",\n  \"listen\": \"\",\n  \"fingerprint\": \"\"\n}\n"
	if stdout := mustExec(t, a, "", "machine", "identify", "--json"); stdout != want {
		t.Errorf("stdout without listen = %q, want %q", stdout, want)
	}
}

func TestMachineHelpListsIdentify(t *testing.T) {
	a, _ := identifyApp(t, "")
	if stdout := mustExec(t, a, "", "machine", "--help"); !strings.Contains(stdout, "\n  identify ") {
		t.Errorf("machine --help lacks identify:\n%s", stdout)
	}
}
