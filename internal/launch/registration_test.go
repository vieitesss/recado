package launch_test

import (
	"fmt"
	"os"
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
	f.setEnv("SUBAGENT_POLL_MS", "20")
	f.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "5000")
	done := f.runWithStdinAsync("Wait for registration.\n",
		"launch", "--host", "local", "--stage", "build", "--item", "registered")
	waitForCondition(t, "launch to record its window", func() bool {
		return len(f.readRecords()) == 1
	})
	time.Sleep(100 * time.Millisecond)
	select {
	case res := <-done:
		t.Fatalf("launch returned before the agent registered: exit %d; stderr:\n%s", res.code, res.stderr)
	default:
	}
	rec := f.onlyRecord()
	setRecadoAgent(t, f, rec.Name, rec.Name, "busy")

	var res runResult
	select {
	case res = <-done:
	case <-time.After(testWaitTimeout):
		t.Fatal("launch did not finish after the agent registered")
	}
	if res.code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", res.code, res.stderr)
	}
	parseLaunchJSON(t, res.stdout)
	assertNotContains(t, res.stderr, "hasn't registered")
	assertNotContains(t, res.stderr, "registration check failed")
	assertNotContains(t, f.readLog("recado.log"), "agents --json")
}

func TestLaunchWarnsWhenAgentDoesNotRegister(t *testing.T) {
	f := newFixture(t)
	f.setEnv("SUBAGENT_POLL_MS", "20")
	f.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "300")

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
	assertNotContains(t, f.readLog("recado.log"), "agents --json")
}

func TestLaunchRegistrationCheckFailureIsDistinct(t *testing.T) {
	f := newFixture(t)
	f.setEnv("SUBAGENT_POLL_MS", "20")
	f.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "300")
	breakRecadoRegistry(t, f)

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
	assertNotContains(t, f.readLog("recado.log"), "agents --json")
}

func TestRemoteLaunchChecksRegistrationAfterReturnRoute(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "10000")
	logPath := filepath.Join(rf.root, "recado.log")
	senderPath := filepath.Join(rf.stateDir, "recado", "relay", "rpi.senders")
	wrapRemoteRecado(t, rf, fmt.Sprintf(`
if [ "${1:-}" = agents ]; then
    printf '%%s\n' "$*" >> %q
    if [ -s %q ]; then printf 'return-route-open\n' >> %q; else printf 'return-route-missing\n' >> %q; fi
    %s
    printf '{"agents":[{"id":"%%s","address":"recado://rpi/%%s","name":"%%s","state":"busy","live":true}]}\n' "$n" "$n" "$n"
    exit 0
fi`, logPath, senderPath, logPath, logPath, fmt.Sprintf(stateNameLookup, fmt.Sprintf("%q", rf.windowsDir()))))

	stdout, stderr, code := rf.runInDir(rf.workRepo, "Register remotely.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "registered")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	parseLaunchJSON(t, stdout)
	assertNotContains(t, stderr, "hasn't registered")
	assertNotContains(t, stderr, "registration check failed")

	log := rf.readLog("recado.log")
	assertContains(t, log, "return-route-open")
	assertNotContains(t, log, "return-route-missing")
	assertContains(t, log, "agents --json")
	assertContains(t, rf.readLog("ssh.log"), "recado agents --json")
}

func TestRemoteLaunchWarnsWithMachineWhenUnregistered(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.setEnv("SUBAGENT_POLL_MS", "20")
	rf.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "300")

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
	assertContains(t, rf.readLog("recado.log"), "agents --json")
	assertContains(t, rf.readLog("ssh.log"), "recado agents --json")
}

func TestRemoteLaunchRegistrationCheckFailureNamesCheck(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.setEnv("SUBAGENT_POLL_MS", "20")
	rf.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "300")
	wrapRemoteRecado(t, rf, `
if [ "${1:-}" = agents ]; then
    printf 'Error: machine rpi unreachable\n' >&2
    exit 1
fi`)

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
	sshLog := rf.readLog("ssh.log")
	assertContains(t, sshLog, "recado agents --json")
	if got := strings.Count(sshLog, "recado agents --json"); got < 2 {
		t.Fatalf("remote agents calls after failures = %d, want at least 2; log:\n%s", got, sshLog)
	}
}

func TestLaunchRegistrationRetriesAfterFailedCall(t *testing.T) {
	f := newFixture(t)
	f.setEnv("SUBAGENT_POLL_MS", "20")
	f.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "5000")
	breakRecadoRegistry(t, f)

	done := f.runWithStdinAsync("Retry after failure.\n",
		"launch", "--host", "local", "--stage", "build", "--item", "retry")
	waitForCondition(t, "launch to record its window", func() bool {
		return len(f.readRecords()) == 1
	})
	time.Sleep(80 * time.Millisecond)
	select {
	case res := <-done:
		t.Fatalf("launch returned while registration checks failed: exit %d; stderr:\n%s", res.code, res.stderr)
	default:
	}
	healRecadoRegistry(t, f)
	rec := f.onlyRecord()
	setRecadoAgent(t, f, rec.Name, rec.Name, "busy")

	var res runResult
	select {
	case res = <-done:
	case <-time.After(testWaitTimeout):
		t.Fatal("launch did not finish after the registry recovered")
	}
	if res.code != 0 {
		t.Fatalf("launch exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
	}
	parseLaunchJSON(t, res.stdout)
	assertNotContains(t, res.stderr, "registration check failed")
	assertNotContains(t, res.stderr, "hasn't registered")
	assertNotContains(t, f.readLog("recado.log"), "agents --json")
}

// hangUntilTestOver returns shell text for a stand-in that must outlast the
// call to it. The call's cancellation may not reach the stand-in (see
// keepRemoteShellAsParent), so it blocks on a gate the test's cleanup releases.
func hangUntilTestOver(t *testing.T, rf *remoteFixture) string {
	t.Helper()
	gate := filepath.Join(rf.root, "hang-gate")
	t.Cleanup(newFIFOGate(t, gate))
	return fmt.Sprintf("read _ < %q || true\n    exit 1", gate)
}

// keepRemoteShellAsParent makes the ssh stand-in outlive the remote command's
// shell, as dash does where it is /bin/sh: cancelling an ssh call then kills
// only the parent, and whatever it started runs on.
func keepRemoteShellAsParent(t *testing.T, rf *remoteFixture) {
	t.Helper()
	path := filepath.Join(rf.binDir, "ssh")
	stub, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read ssh stub: %v", err)
	}
	const replacing = `exec /bin/sh -c "$*"`
	if !strings.Contains(string(stub), replacing) {
		t.Fatalf("ssh stub does not run %s", replacing)
	}
	writeExe(t, path, strings.Replace(string(stub), replacing, `/bin/sh -c "$*"; exit $?`, 1))
}

func TestLaunchRegistrationTimeoutBoundsSlowCall(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "80")
	keepRemoteShellAsParent(t, rf)
	wrapRemoteRecado(t, rf, fmt.Sprintf(`
if [ "${1:-}" = agents ]; then
    %s
fi`, hangUntilTestOver(t, rf)))

	start := time.Now()
	stdout, stderr, code := rf.runInDir(rf.workRepo, "Slow recado.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "slow")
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
	rf := newRemoteFixture(t)
	rf.setEnv("SUBAGENT_POLL_MS", "50")
	rf.setEnv("SUBAGENT_REGISTER_TIMEOUT_MS", "1000")
	keepRemoteShellAsParent(t, rf)
	counter := filepath.Join(rf.root, "slow-after-success-calls")
	wrapRemoteRecado(t, rf, fmt.Sprintf(`
if [ "${1:-}" = agents ]; then
    calls=0
    [ -f %q ] && calls=$(cat %q)
    calls=$((calls + 1))
    printf '%%s\n' "$calls" > %q
    if [ "$calls" -eq 1 ]; then
        printf '{"agents":[]}\n'
        exit 0
    fi
    %s
fi`, counter, counter, counter, hangUntilTestOver(t, rf)))

	start := time.Now()
	stdout, stderr, code := rf.runInDir(rf.workRepo, "Slow after success.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "slow-after")
	elapsed := time.Since(start)
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	parseLaunchJSON(t, stdout)
	if elapsed < 700*time.Millisecond || elapsed > 10*time.Second {
		t.Fatalf("launch took %s, want near 1000ms registration timeout", elapsed)
	}
	// An earlier call succeeded without finding the agent.
	assertContains(t, stderr, "hasn't registered with recado")
	assertNotContains(t, stderr, "registration check failed")
}
