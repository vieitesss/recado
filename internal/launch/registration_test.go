package launch_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

const stateNameLookup = `n=""
for state in %s/*.json; do
    [ -f "$state" ] || continue
    n=$(sed -n 's/.*"name":"\([^"]*\)".*/\1/p' "$state")
done`

func TestLaunchPollsUntilRecadoRegistration(t *testing.T) {
	f := newFixture(t)
	f.setEnv("SUBAGENT_REGISTER_POLLS", "5")
	callsFile := filepath.Join(f.root, "register-calls")
	agentsFile := filepath.Join(f.root, "recado-agents.json")
	body := fmt.Sprintf(`
if [ "${1:-}" = "agents" ]; then
    calls=0
    [ -f %q ] && calls=$(cat %q)
    calls=$((calls + 1))
    printf '%%s\n' "$calls" > %q
    if [ "$calls" -ge 3 ]; then
        `+fmt.Sprintf(stateNameLookup, fmt.Sprintf("%q", f.windowsDir()))+`
        printf '{"agents":[{"id":"%%s","address":"recado://local/%%s","name":"%%s","state":"busy"}]}\n' "$n" "$n" "$n" > %q
    else
        rm -f %q
    fi
fi`, callsFile, callsFile, callsFile, agentsFile, agentsFile)
	wrapRecado(t, f, body)

	stdout, stderr, code := f.runWithStdin("Wait for registration.\n",
		"launch", "--host", "local", "--stage", "build", "--item", "registered")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	parseLaunchJSON(t, stdout)
	if got := strings.TrimSpace(readFileString(t, callsFile)); got != "3" {
		t.Fatalf("registration checks = %q, want 3", got)
	}
	assertNotContains(t, stderr, "hasn't registered")
	assertNotContains(t, stderr, "registration check failed")
	if got := strings.Count(f.readLog("recado.log"), "agents --json"); got != 3 {
		t.Fatalf("recado agents calls = %d, want 3; log:\n%s", got, f.readLog("recado.log"))
	}
}

func TestLaunchWarnsWhenAgentDoesNotRegister(t *testing.T) {
	f := newFixture(t)
	f.setEnv("SUBAGENT_REGISTER_POLLS", "2")

	stdout, stderr, code := f.runWithStdin("Never registers.\n",
		"launch", "--host", "local", "--stage", "build", "--item", "unregistered")
	if code != 0 {
		t.Fatalf("launch exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	resp := parseLaunchJSON(t, stdout)

	var warningLines []string
	for _, line := range strings.Split(strings.TrimSuffix(stderr, "\n"), "\n") {
		if strings.Contains(line, "hasn't registered") {
			warningLines = append(warningLines, line)
		}
	}
	if len(warningLines) != 1 {
		t.Fatalf("got %d unregistered warnings, want 1; stderr:\n%s", len(warningLines), stderr)
	}
	warning := warningLines[0]
	for _, want := range []string{
		resp.Name,
		resp.Window,
		"on local",
		"hasn't registered with recado",
		"messages can't reach it",
		"look at the window",
	} {
		assertContains(t, warning, want)
	}
	if got := strings.Count(f.readLog("recado.log"), "agents --json"); got != 3 {
		t.Fatalf("recado agents calls = %d, want 3 (initial check plus 2 polls); log:\n%s", got, f.readLog("recado.log"))
	}
}

func TestLaunchRegistrationCheckFailureIsDistinct(t *testing.T) {
	f := newFixture(t)
	f.setEnv("SUBAGENT_REGISTER_POLLS", "2")
	f.writeFixtureFile("recado-agents-fail", "1")

	stdout, stderr, code := f.runWithStdin("Recado agents fails.\n",
		"launch", "--host", "local", "--stage", "build", "--item", "check-fails")
	if code != 0 {
		t.Fatalf("launch exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	resp := parseLaunchJSON(t, stdout)

	var failureLines []string
	for _, line := range strings.Split(strings.TrimSuffix(stderr, "\n"), "\n") {
		if strings.Contains(line, "registration check failed") {
			failureLines = append(failureLines, line)
		}
	}
	if len(failureLines) != 1 {
		t.Fatalf("got %d check-failure lines, want 1; stderr:\n%s", len(failureLines), stderr)
	}
	failure := failureLines[0]
	for _, want := range []string{resp.Name, resp.Window, "on local", "registration check failed"} {
		assertContains(t, failure, want)
	}
	assertNotContains(t, stderr, "hasn't registered with recado")
	assertNotContains(t, stderr, "messages can't reach it")
}

func TestRemoteLaunchChecksRegistrationAfterReturnRoute(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.setEnv("SUBAGENT_REGISTER_POLLS", "5")
	agentsFile := filepath.Join(rf.root, "recado-agents-rpi.json")
	body := fmt.Sprintf(`
if [ "${1:-}" = "agents" ]; then
    `+fmt.Sprintf(stateNameLookup, fmt.Sprintf("%q", rf.windowsDir()))+`
    printf '{"agents":[{"id":"%%s","address":"recado://rpi/%%s","name":"%%s","state":"busy"}]}\n' "$n" "$n" "$n" > %q
fi`, agentsFile)
	wrapRecado(t, rf.fixture, body)

	stdout, stderr, code := rf.runInDir(rf.workRepo, "Register remotely.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "registered")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	resp := parseLaunchJSON(t, stdout)
	assertNotContains(t, stderr, "hasn't registered")
	assertNotContains(t, stderr, "registration check failed")

	log := rf.readLog("recado.log")
	returnRoute := "send recado://rpi/" + resp.Name + " Return route open. This is not a reply to any question. Carry on with your brief."
	registration := "agents --json --machine rpi"
	assertContains(t, log, returnRoute)
	assertContains(t, log, registration)
	if strings.Index(log, returnRoute) > strings.Index(log, registration) {
		t.Fatalf("registration check ran before return route opened; log:\n%s", log)
	}
}

func TestRemoteLaunchWarnsWithMachineWhenUnregistered(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.setEnv("SUBAGENT_REGISTER_POLLS", "1")

	stdout, stderr, code := rf.runInDir(rf.workRepo, "Never registers remotely.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "unregistered")
	if code != 0 {
		t.Fatalf("launch exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	resp := parseLaunchJSON(t, stdout)

	var warningLines []string
	for _, line := range strings.Split(strings.TrimSuffix(stderr, "\n"), "\n") {
		if strings.Contains(line, "hasn't registered") {
			warningLines = append(warningLines, line)
		}
	}
	if len(warningLines) != 1 {
		t.Fatalf("got %d unregistered warnings, want 1; stderr:\n%s", len(warningLines), stderr)
	}
	warning := warningLines[0]
	for _, want := range []string{resp.Name, resp.Window, "on rpi", "hasn't registered with recado", "messages can't reach it", "look at the window"} {
		assertContains(t, warning, want)
	}
	assertContains(t, rf.readLog("recado.log"), "agents --json --machine rpi")
}

func TestRemoteLaunchRegistrationCheckFailureNamesCheck(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.setEnv("SUBAGENT_REGISTER_POLLS", "2")
	wrapRecado(t, rf.fixture, fmt.Sprintf(`
if [ "${1:-}" = "agents" ]; then
    printf '%%s\n' "$*" >> %q
    printf 'Error: machine rpi unreachable\n' >&2
    exit 1
fi`, filepath.Join(rf.root, "recado.log")))

	stdout, stderr, code := rf.runInDir(rf.workRepo, "Unreachable machine.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "unreachable")
	if code != 0 {
		t.Fatalf("launch exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	resp := parseLaunchJSON(t, stdout)

	var failureLines []string
	for _, line := range strings.Split(strings.TrimSuffix(stderr, "\n"), "\n") {
		if strings.Contains(line, "registration check failed") {
			failureLines = append(failureLines, line)
		}
	}
	if len(failureLines) != 1 {
		t.Fatalf("got %d check-failure lines, want 1; stderr:\n%s", len(failureLines), stderr)
	}
	failure := failureLines[0]
	for _, want := range []string{resp.Name, resp.Window, "on rpi", "registration check failed", "machine rpi unreachable"} {
		assertContains(t, failure, want)
	}
	assertNotContains(t, stderr, "hasn't registered with recado")
	assertNotContains(t, stderr, "messages can't reach it")
	assertContains(t, rf.readLog("recado.log"), "agents --json --machine rpi")
}
