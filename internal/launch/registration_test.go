package launch_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const stateNameLookup = `n=""
for state in %s/*.json; do
    [ -f "$state" ] || continue
    n=$(sed -n 's/.*"name":"\([^"]*\)".*/\1/p' "$state")
done`

func TestLaunchPollsUntilRecadoRegistration(t *testing.T) {
	f := newFixture(t)
	f.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "10000")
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
	f.setEnv("SUBAGENT_POLL_MS", "50")
	f.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "2000")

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
	if got := strings.Count(f.readLog("recado.log"), "agents --json"); got < 2 {
		t.Fatalf("recado agents calls = %d, want at least 2 polls; log:\n%s", got, f.readLog("recado.log"))
	}
}

func TestLaunchRegistrationCheckFailureIsDistinct(t *testing.T) {
	f := newFixture(t)
	f.setEnv("SUBAGENT_POLL_MS", "50")
	f.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "2000")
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
	if got := strings.Count(f.readLog("recado.log"), "agents --json"); got < 2 {
		t.Fatalf("recado agents calls after failures = %d, want at least 2; log:\n%s", got, f.readLog("recado.log"))
	}
}

func TestRemoteLaunchChecksRegistrationAfterReturnRoute(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "10000")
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
	rf.setEnv("SUBAGENT_POLL_MS", "50")
	rf.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "2000")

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
	rf.setEnv("SUBAGENT_POLL_MS", "50")
	rf.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "2000")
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
	log := rf.readLog("recado.log")
	assertContains(t, log, "agents --json --machine rpi")
	if got := strings.Count(log, "agents --json --machine rpi"); got < 2 {
		t.Fatalf("remote agents calls after failures = %d, want at least 2; log:\n%s", got, log)
	}
}

func TestLaunchRegistrationRetriesAfterFailedCall(t *testing.T) {
	f := newFixture(t)
	f.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "10000")
	callsFile := filepath.Join(f.root, "retry-calls")
	body := fmt.Sprintf(`
if [ "${1:-}" = "agents" ]; then
    calls=0
    [ -f %q ] && calls=$(cat %q)
    calls=$((calls + 1))
    printf '%%s\n' "$calls" > %q
    if [ "$calls" -eq 1 ]; then
        printf 'Error: temporary failure\n' >&2
        exit 1
    fi
    %s
    printf '{"agents":[{"id":"%%s","address":"recado://local/%%s","name":"%%s","state":"busy"}]}\n' "$n" "$n" "$n"
    exit 0
fi`, callsFile, callsFile, callsFile, fmt.Sprintf(stateNameLookup, fmt.Sprintf("%q", f.windowsDir())))
	wrapRecado(t, f, body)

	stdout, stderr, code := f.runWithStdin("Retry after failure.\n",
		"launch", "--host", "local", "--stage", "build", "--item", "retry")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	parseLaunchJSON(t, stdout)
	if got := strings.TrimSpace(readFileString(t, callsFile)); got != "2" {
		t.Fatalf("registration checks = %q, want 2", got)
	}
	assertNotContains(t, stderr, "registration check failed")
	assertNotContains(t, stderr, "hasn't registered")
}

func TestLaunchRegistrationTimeoutBoundsSlowCall(t *testing.T) {
	f := newFixture(t)
	f.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "80")
	callsFile := filepath.Join(f.root, "slow-calls")
	body := fmt.Sprintf(`
if [ "${1:-}" = "agents" ]; then
    calls=0
    [ -f %q ] && calls=$(cat %q)
    calls=$((calls + 1))
    printf '%%s\n' "$calls" > %q
    if [ "$calls" -eq 1 ]; then exec sleep 30; fi
    printf '{"agents":[]}\n'
    exit 0
fi`, callsFile, callsFile, callsFile)
	wrapRecado(t, f, body)

	start := time.Now()
	stdout, stderr, code := f.runWithStdin("Slow recado.\n",
		"launch", "--host", "local", "--stage", "build", "--item", "slow")
	elapsed := time.Since(start)
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	parseLaunchJSON(t, stdout)
	if elapsed < 50*time.Millisecond || elapsed > 10*time.Second {
		t.Fatalf("launch took %s, want near 80ms registration timeout", elapsed)
	}
	// No earlier call succeeded, so a call cut off by the deadline is a check failure.
	assertContains(t, stderr, "registration check failed")
	assertNotContains(t, stderr, "hasn't registered")
}

func TestLaunchRegistrationTimeoutAfterSuccessWarnsUnregistered(t *testing.T) {
	f := newFixture(t)
	f.setEnv("SUBAGENT_POLL_MS", "50")
	f.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "2000")
	callsFile := filepath.Join(f.root, "slow-after-success-calls")
	body := fmt.Sprintf(`
if [ "${1:-}" = "agents" ]; then
    calls=0
    [ -f %q ] && calls=$(cat %q)
    calls=$((calls + 1))
    printf '%%s\n' "$calls" > %q
    if [ "$calls" -eq 2 ]; then exec sleep 30; fi
    printf '{"agents":[]}\n'
    exit 0
fi`, callsFile, callsFile, callsFile)
	wrapRecado(t, f, body)

	start := time.Now()
	stdout, stderr, code := f.runWithStdin("Slow after success.\n",
		"launch", "--host", "local", "--stage", "build", "--item", "slow-after")
	elapsed := time.Since(start)
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	parseLaunchJSON(t, stdout)
	if elapsed < 1500*time.Millisecond || elapsed > 10*time.Second {
		t.Fatalf("launch took %s, want near 2000ms registration timeout", elapsed)
	}
	// An earlier call succeeded without finding the agent.
	assertContains(t, stderr, "hasn't registered with recado")
	assertNotContains(t, stderr, "registration check failed")
}
