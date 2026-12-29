package harness

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
	"github.com/vieitesss/recado/internal/testenv"
)

func TestMain(m *testing.M) {
	os.Unsetenv("REX_SESSION")
	os.Unsetenv("REX_BLOCK")
	// The shim tests run node, and a node on PATH may be a shim that only
	// starts with the owner's home. Ask it where it is while that is HOME.
	if out, err := exec.Command("node", "-p", "process.execPath").Output(); err == nil {
		dir := filepath.Dir(strings.TrimSpace(string(out)))
		os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	os.Exit(testenv.Run(m))
}

func requireNode(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH: the shim tests run the installed shim with it")
	}
	out, err := exec.Command(node, "-p", "process.execPath").Output()
	if err != nil {
		t.Fatalf("node at %s cannot report its own path: %v", node, err)
	}
	real := strings.TrimSpace(string(out))
	if real == "" {
		t.Fatalf("node at %s reported no path", node)
	}
	return real
}

func TestRequireNodeResolvesAShimToTheRealNode(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real-node")
	script := "#!/bin/sh\ncase \"$*\" in\n  \"-p process.execPath\") echo '" + real + "' ;;\n  *) echo 'node is not a valid shim' >&2; exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "node"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	if got := requireNode(t); got != real {
		t.Errorf("requireNode = %q, want %q, the path node reports", got, real)
	}
}

func fakeRecado(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
if [ -n "$ARGS_LOG" ]; then printf '%s\n' "$*" >> "$ARGS_LOG"; fi
case "$FAKE_RECADO" in
stored) printf '{"pushed":[],"pending":[{"text":"handed over by the hook"}]}\n' ;;
turnend) if [ "$3" = "turn-end" ]; then printf '{"pushed":[],"pending":[{"text":"handed over at turn end"}]}\n'; else printf '{"pushed":[],"pending":[]}\n'; fi ;;
fail) echo "recado: the state directory is not writable" >&2; exit 2 ;;
empty) ;;
garbage) printf 'not json\n' ;;
old) if [ "$3" = "message-read" ]; then echo 'Error: unknown flag: --message' >&2; exit 2; fi; printf '{"pushed":[],"pending":[]}\n' ;;
pending) if [ "$3" = "$PENDING_EVENT" ]; then printf '%s\n' "$PENDING"; else printf '{"pushed":[],"pending":[]}\n'; fi ;;
hang) exec sleep 60 ;;
*) printf '{"pushed":[],"pending":[]}\n' ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "recado"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// shimRoot is a short temporary workspace: the shim's unix socket lives under
// its state directory, and a socket path is limited to about a hundred bytes.
func shimRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "recado-shim")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func runShim(t *testing.T, shimName string, shim []byte, runner string, env map[string]string, timeout time.Duration) map[string]any {
	t.Helper()
	root := shimRoot(t)
	return runShimIn(t, root, shimName, shim, runner, env, timeout)
}

func runShimIn(t *testing.T, root, shimName string, shim []byte, runner string, env map[string]string, timeout time.Duration) map[string]any {
	t.Helper()
	node := requireNode(t)
	if err := os.WriteFile(filepath.Join(root, shimName), shim, 0o644); err != nil {
		t.Fatal(err)
	}
	// node reads a .js file as CommonJS unless the directory says otherwise.
	if err := os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"type":"module"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "runner.mjs"), []byte(runner), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "runner.mjs")
	cmd.Dir = root
	cmd.Env = []string{
		"SHIM=" + filepath.Join(root, shimName),
		"HOME=" + filepath.Join(root, "home"),
		"PATH=" + fakeRecado(t) + ":/usr/bin:/bin",
		"FAKE_RECADO=ok",
	}
	if _, ok := env["RECADO_STATE_DIR"]; !ok {
		cmd.Env = append(cmd.Env, "RECADO_STATE_DIR="+filepath.Join(root, "state"))
	}
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("the shim was still running after %s, so it waits on recado forever:\n%s", timeout, out)
	}
	if err != nil {
		t.Fatalf("the shim's runner failed: %v\n%s", err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		payload, ok := strings.CutPrefix(line, "RESULT ")
		if !ok {
			continue
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(payload), &got); err != nil {
			t.Fatalf("result %q is not JSON: %v", line, err)
		}
		return got
	}
	t.Fatalf("the runner printed no RESULT line:\n%s", out)
	return nil
}

const piRunner = dialJS + `
import { pathToFileURL } from "node:url";
import { execFile, spawnSync } from "node:child_process";
import * as fs from "node:fs";
import * as net from "node:net";

const extension = (await import(pathToFileURL(process.env.SHIM).href)).default;
const scenario = process.env.SCENARIO;
const handlers = {};
const sends = [];
const errors = [];
let compacting = process.env.ASYNC_REFUSE === "1";
let streaming = false;
let pending = false;
let editor = "";
const pi = {
	on(event, fn) { handlers[event] = fn; },
	sendUserMessage(text, opts) {
		if (process.env.REFUSE === "1") throw new Error("the session is not taking a turn");
		if (compacting) {
			Promise.reject(new Error("Cannot submit a prompt while compaction is in progress")).catch(() => {});
			return;
		}
		sends.push({ text, deliverAs: opts?.deliverAs });
	},
};
const ctxFor = (session) => ({
	mode: process.env.PI_MODE ?? "tui",
	sessionManager: { getSessionId: () => session },
	ui: {
		notify: (message) => errors.push(message),
		getEditorText: process.env.NO_EDITOR === "1" ? undefined : () => editor,
	},
	isIdle: () => !compacting && !streaming,
	hasPendingMessages: process.env.NO_PENDING === "1" ? undefined : () => pending,
	model: process.env.NO_MODEL === "1" ? undefined : { provider: "fake", id: process.env.MODEL_ID ?? "fake-model" },
	modelRegistry: { hasConfiguredAuth: () => process.env.NO_AUTH !== "1" },
});
const fire = async (event, ctx, payload = {}) => { if (handlers[event]) await handlers[event](payload, ctx); };
const result = (value) => console.log("RESULT " + JSON.stringify(value));

const sockPath = process.env.RECADO_STATE_DIR + "/run/pi-" + process.pid + ".sock";
const push = (text) => dial(sockPath, frameLine({ text })).reply;

// recado runs the real CLI as a sender would. It stops this event loop, and
// so the shim, until the command has ended.
function recado(...args) {
	const run = spawnSync("recado", args, { encoding: "utf8", env: { ...process.env, RECADO_ADDR: "sender", RECADO_HARNESS: "pi" } });
	if (run.status !== 0) throw new Error("recado " + args.join(" ") + ": " + run.stderr);
	return run.stdout;
}
// recadoAsync leaves the event loop free, so the shim can accept the push
// while the sender waits for its answer.
const recadoAsync = (...args) => new Promise((resolve, reject) => {
	execFile("recado", args, {
		encoding: "utf8",
		env: { ...process.env, RECADO_ADDR: "sender", RECADO_HARNESS: "pi" },
	}, (err, stdout, stderr) => {
		if (err) reject(new Error("recado " + args.join(" ") + ": " + stderr));
		else resolve(stdout);
	});
});
const waitFor = async (condition, what) => {
	const deadline = Date.now() + 5000;
	while (!condition()) {
		if (Date.now() > deadline) throw new Error("timed out waiting for " + what);
		await new Promise((resolve) => setTimeout(resolve, 10));
	}
};
const dialMessage = () => dial(sockPath, frameLine({ id: "ID-1", text: "for Pi" }));

extension(pi);
const runDir = process.env.RECADO_STATE_DIR + "/run";
const mode = () => (fs.statSync(runDir).mode & 0o777).toString(8);

switch (scenario) {
	case "identity": {
		await fire("session_start", ctxFor("first-session"));
		const first = process.env.RECADO_ADDR;
		await fire("session_start", ctxFor("second-session"));
		const second = process.env.RECADO_ADDR;
		await fire("session_shutdown", ctxFor("second-session"));
		result({ first, second });
		break;
	}
	case "reload-identity": {
		await fire("session_start", ctxFor("first-session"));
		const first = process.env.RECADO_ADDR;
		await fire("session_shutdown", ctxFor("first-session"));
		const reloaded = (await import(pathToFileURL(process.env.SHIM).href + "?reload=1")).default;
		reloaded(pi);
		await fire("session_start", ctxFor("first-session"));
		const afterReload = process.env.RECADO_ADDR;
		await fire("session_shutdown", ctxFor("first-session"));
		await fire("session_start", ctxFor("second-session"));
		const second = process.env.RECADO_ADDR;
		await fire("session_shutdown", ctxFor("second-session"));
		result({ first, afterReload, second });
		break;
	}
	case "backlog": {
		await fire("session_start", ctxFor("worker"));
		await new Promise((resolve) => setTimeout(resolve, 300));
		await fire("session_shutdown", ctxFor("worker"));
		result({ sends });
		break;
	}
	case "turnEvents": {
		const ctx = ctxFor("a-session");
		await fire("session_start", ctx);
		await fire("agent_start", ctx);
		await fire("agent_end", ctx);
		await fire("session_shutdown", ctx);
		result({});
		break;
	}
	case "dir": {
		await fire("session_start", ctxFor("a-session"));
		const observed = mode();
		await fire("session_shutdown", ctxFor("a-session"));
		result({ mode: observed });
		break;
	}
	case "ack": {
		await fire("session_start", ctxFor("a-session"));
		const reply = await push("hello from recado");
		await fire("session_shutdown", ctxFor("a-session"));
		result({ reply, sends });
		break;
	}
	case "unicode": {
		await fire("session_start", ctxFor("a-session"));
		await dial(sockPath, ...splitInsideEuro({ text: "split € here" })).reply;
		await push(longText);
		result({ split: sends[0]?.text, long: sends[1]?.text === longText });
		break;
	}
	case "lateStalled": {
		const ctx = ctxFor("a-session");
		await fire("session_start", ctx);
		// The shim has not read the frame when recado stops waiting for it.
		const sent = JSON.parse(recado("send", "a-session", "for Pi", "--json"));
		await settle();
		await fire("agent_end", ctx); // recado drains the message again
		await settle();
		result({ pushed: sent.pushed, sends, status: recado("status", sent.short).trim() });
		break;
	}
	case "latePending": {
		const ctx = ctxFor("a-session");
		await fire("session_start", ctx);
		const late = dialMessage();
		await settle();
		late.hangUp();
		await fire("agent_end", ctx); // pending lists the same message
		result({ sends });
		break;
	}
	case "refusedRetry": {
		const ctx = ctxFor("a-session");
		await fire("session_start", ctx);
		compacting = true;
		const refused = await dialMessage().reply;
		compacting = false;
		const later = await dialMessage().reply;
		result({ refused, later, sends });
		break;
	}
	case "repeatWaiting": {
		const ctx = ctxFor("a-session");
		compacting = true;
		await fire("session_start", ctx); // pending lists the message, which waits
		const refused = await dialMessage().reply;
		compacting = false;
		const later = await dialMessage().reply;
		result({ refused, later, sends });
		break;
	}
	case "compaction": {
		const ctx = ctxFor("a-session");
		await fire("session_start", ctx);
		compacting = true;
		const refused = await push("during compaction");
		compacting = false;
		const accepted = await push("after compaction");
		await fire("session_shutdown", ctx);
		result({ refused, accepted, sends });
		break;
	}
	case "busy": {
		const ctx = ctxFor("a-session");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const reply = await push("hello from recado");
		await fire("agent_end", ctx);
		streaming = false;
		await fire("session_shutdown", ctx);
		result({ reply, sends });
		break;
	}
	case "steeredTaken":
	case "steeredAborted":
	case "steeredErrored":
	case "steeredWaiting": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		if (scenario !== "steeredWaiting") {
			const message = { role: "user", content: [{ type: "text", text: sends[0].text }] };
			await fire("message_start", ctx, { message });
			await fire("message_end", ctx, { message });
		}
		if (scenario === "steeredTaken") {
			await fire("message_end", ctx, {
				message: { role: "assistant", content: [{ type: "text", text: "answered" }], stopReason: "stop" },
			});
		}
		if (scenario === "steeredAborted" || scenario === "steeredErrored") {
			await fire("message_end", ctx, {
				message: {
					role: "assistant",
					content: [],
					stopReason: scenario === "steeredAborted" ? "aborted" : "error",
				},
			});
		}
		streaming = false;
		await fire("agent_end", ctx);
		const status = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, short: sent.short, status, sends });
		break;
	}
	case "steeredSeveral": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = [];
		for (let i = 0; i < 3; i++) {
			sent.push(JSON.parse(await recadoAsync("send", "bob", "for Pi " + i, "--json")));
		}
		await waitFor(() => sends.length === 3, "the busy session to take three steered messages");
		for (const msg of sends) {
			const message = { role: "user", content: [{ type: "text", text: msg.text }] };
			await fire("message_start", ctx, { message });
			await fire("message_end", ctx, { message });
		}
		const before = sent.map((msg) => recado("status", msg.short).trim());
		await fire("message_end", ctx, {
			message: { role: "assistant", content: [{ type: "text", text: "one answer" }], stopReason: "stop" },
		});
		const statuses = sent.map((msg) => recado("status", msg.short).trim());
		streaming = false;
		await fire("agent_end", ctx);
		await fire("session_shutdown", ctx);
		result({ pushed: sent.map((msg) => msg.pushed), before, statuses, sends });
		break;
	}
	case "steeredNonUser": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		await fire("message_start", ctx, {
			message: { role: "assistant", content: [{ type: "text", text: sends[0].text }] },
		});
		await fire("message_end", ctx, {
			message: { role: "assistant", content: [{ type: "text", text: sends[0].text }], stopReason: "stop" },
		});
		streaming = false;
		await fire("agent_end", ctx);
		const status = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, short: sent.short, status, sends });
		break;
	}
	case "messageRead": {
		const ctx = ctxFor("a-session");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const reply = await dialMessage().reply;
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: "for Pi" }] } });
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		await fire("agent_end", ctx);
		streaming = false;
		await fire("session_shutdown", ctx);
		result({ reply, sends, errors });
		break;
	}
	case "secondSession": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		await settle();
		await fire("session_shutdown", ctx);
		result({ sends });
		break;
	}
	case "newSession": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		const before = recado("status", sent.short).trim();
		// /new replaces the session in the same process.
		await fire("session_shutdown", ctx, { reason: "new" });
		streaming = false;
		await fire("session_start", ctx, { reason: "new" });
		await waitFor(() => sends.length === 2, "the new session to take the queued message");
		const afterNew = recado("status", sent.short).trim();
		await fire("agent_start", ctx);
		const beforeModel = recado("status", sent.short).trim();
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: sends[1].text }] } });
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const afterModel = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, short: sent.short, before, afterNew, beforeModel, afterModel, sends, status: afterModel });
		break;
	}
	case "escapeCleared": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		// Escape clears Pi's queues and aborts the run before the message reaches the model.
		pending = false;
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "aborted" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: true });
		const afterEscape = recado("status", sent.short).trim();
		// The owner clears the restored text and later starts an ordinary turn.
		streaming = true;
		await fire("agent_start", ctx);
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: "hello again" }] } });
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const afterTurn = recado("status", sent.short).trim();
		if (sends.length !== 1) throw new Error("the cleared message was handed over again too early: " + JSON.stringify(sends));
		// The next session takes what is still queued.
		await fire("session_shutdown", ctx, { reason: "new" });
		await fire("session_start", ctx, { reason: "new" });
		await waitFor(() => sends.length === 2, "the next session to take the queued message");
		const afterNew = recado("status", sent.short).trim();
		streaming = true;
		await fire("agent_start", ctx);
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: sends[1].text }] } });
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const final = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, short: sent.short, afterEscape, afterTurn, afterNew, final, sends, status: final });
		break;
	}
	case "escapeRedelivered": {
		const ctx = ctxFor("bob");
		const turn = async (text, stopReason = "stop") => {
			streaming = true;
			await fire("agent_start", ctx);
			await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text }] } });
			await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason } });
			await fire("agent_end", ctx);
			streaming = false;
			await fire("agent_settled", ctx, { aborted: stopReason === "aborted" });
		};
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		// Escape moves the waiting text to the editor, then aborts the run.
		editor = sends[0].text;
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "aborted" } });
		await fire("agent_end", ctx);
		streaming = false;
		await fire("agent_settled", ctx, { aborted: true });
		const atEscape = sends.length;
		editor = "";
		await turn("hello again");
		const afterClear = sends.length;
		const beforeAnswer = recado("status", sent.short).trim();
		await turn(sends[sends.length - 1].text);
		const afterAnswer = recado("status", sent.short).trim();
		await turn("and again");
		await fire("session_shutdown", ctx, { reason: "new" });
		await fire("session_start", ctx, { reason: "new" });
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, atEscape, afterClear, beforeAnswer, afterAnswer, sends });
		break;
	}
	case "escapeHeld": {
		const ctx = ctxFor("bob");
		const held = process.env.HELD;
		const turn = async (text) => {
			streaming = true;
			await fire("agent_start", ctx);
			await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text }] } });
			await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "aborted" } });
			await fire("agent_end", ctx);
			streaming = false;
			await fire("agent_settled", ctx, { aborted: true });
		};
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		pending = held === "waiting";
		if (held === "edited") editor = "look at this first\n" + sends[0].text.split("\n")[0] + " (urgent)\nnot the body";
		// An input extension rewrote the text Pi took.
		if (held === "prefixed") await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: "[tagged] " + sends[0].text }] } });
		await fire("agent_end", ctx);
		streaming = false;
		for (let i = 0; i < 6; i++) await turn(held === "rewritten" ? "translated" : "something else");
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, sends: sends.length, status: recado("status", sent.short).trim() });
		break;
	}
	case "escapeSubmitted": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		pending = false;
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "aborted" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: true });
		// The owner submits the text Pi restored to the editor.
		streaming = true;
		await fire("agent_start", ctx);
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: sends[0].text }] } });
		const beforeAnswer = recado("status", sent.short).trim();
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const afterAnswer = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, short: sent.short, beforeAnswer, afterAnswer, sends, status: afterAnswer });
		break;
	}
	case "escapeRestoredSeveral": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = [];
		sent.push(JSON.parse(await recadoAsync("send", "bob", "first steered", "--json")));
		sent.push(JSON.parse(await recadoAsync("send", "bob", "second steered", "--json")));
		await waitFor(() => sends.length === 2, "the busy session to take two steered messages");
		pending = false;
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "aborted" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: true });
		const afterEscape = sent.map((msg) => recado("status", msg.short).trim());
		streaming = true;
		await fire("agent_start", ctx);
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: sends[0].text + "\n\n" + sends[1].text }] } });
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const afterAnswer = sent.map((msg) => recado("status", msg.short).trim());
		await fire("session_shutdown", ctx);
		result({ pushed: sent.map((msg) => msg.pushed), afterEscape, afterAnswer, sends });
		break;
	}
	case "escapeTypedBefore": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		pending = false;
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "aborted" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: true });
		const afterEscape = recado("status", sent.short).trim();
		streaming = true;
		await fire("agent_start", ctx);
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: "typed before\n\n" + sends[0].text }] } });
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const afterAnswer = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, afterEscape, afterAnswer, sends });
		break;
	}
	case "appendedLine": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: sends[0].text + "\n[tagged]" }] } });
		const beforeAnswer = recado("status", sent.short).trim();
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const afterAnswer = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, beforeAnswer, afterAnswer, sends });
		break;
	}
	case "errorRetry": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: sends[0].text }] } });
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "error" } });
		streaming = false;
		await fire("agent_end", ctx);
		const afterError = recado("status", sent.short).trim();
		streaming = true;
		await fire("agent_start", ctx);
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const afterRetry = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, afterError, afterRetry, sends });
		break;
	}
	case "abortTypedTurn": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: sends[0].text }] } });
		pending = false;
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "aborted" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: true });
		const afterAbort = recado("status", sent.short).trim();
		streaming = true;
		await fire("agent_start", ctx);
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: "hello after abort" }] } });
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const afterTypedTurn = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, afterAbort, afterTypedTurn, sends });
		break;
	}
	case "abortThenNew": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: sends[0].text }] } });
		pending = false;
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "aborted" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: true });
		const afterAbort = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx, { reason: "new" });
		await fire("session_start", ctx, { reason: "new" });
		await waitFor(() => sends.length === 2, "the new session to take the queued message");
		const afterNew = recado("status", sent.short).trim();
		streaming = true;
		await fire("agent_start", ctx);
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: sends[1].text }] } });
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const afterAnswer = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, afterAbort, afterNew, afterAnswer, sends });
		break;
	}
	case "quotesBodyOnly": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		streaming = true;
		await fire("agent_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "the quoted body", "--json"));
		await waitFor(() => sends.length === 1, "the busy session to take the steered message");
		const body = sends[0].text.split("\n").slice(1).join("\n");
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: "quote:\n" + body }] } });
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		streaming = false;
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const afterAnswer = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, afterAnswer, sends });
		break;
	}
	case "idlePush": {
		const ctx = ctxFor("bob");
		await fire("session_start", ctx);
		const sent = JSON.parse(await recadoAsync("send", "bob", "for Pi", "--json"));
		await waitFor(() => sends.length === 1, "the idle session to take the push");
		await fire("agent_start", ctx);
		const afterStart = recado("status", sent.short).trim();
		await fire("message_start", ctx, { message: { role: "user", content: [{ type: "text", text: sends[0].text }] } });
		const beforeAnswer = recado("status", sent.short).trim();
		await fire("message_end", ctx, { message: { role: "assistant", content: [], stopReason: "stop" } });
		const afterAnswer = recado("status", sent.short).trim();
		await fire("agent_end", ctx);
		await fire("agent_settled", ctx, { aborted: false });
		const final = recado("status", sent.short).trim();
		await fire("session_shutdown", ctx);
		result({ pushed: sent.pushed, short: sent.short, afterStart, beforeAnswer, afterAnswer, final, sends, status: final });
		break;
	}
	case "lifecycle": {
		const ctx = ctxFor("a-session");
		await fire("session_start", ctx);
		await fire("agent_start", ctx);
		await fire("agent_end", ctx);
		await fire("session_shutdown", ctx);
		result({ errors, sends });
		break;
	}
	case "promptState": {
		const ctx = ctxFor("a-session");
		const state = () => JSON.parse(recado("agents", "--json")).agents.find((a) => a.id === "a-session")?.state ?? "";
		const hookAs = (addr, event) => {
			const run = spawnSync("recado", ["hook", "pi", event, "--json"], {
				encoding: "utf8",
				env: { ...process.env, RECADO_ADDR: addr, RECADO_HARNESS: "pi" },
			});
			if (run.status !== 0) throw new Error("recado hook " + event + ": " + run.stderr);
		};
		await fire("session_start", ctx);
		const idle = state();
		await fire("ui_prompt_start", ctx);
		const idleAfterPrompt = state();
		await fire("agent_start", ctx);
		const busy = state();
		await fire("ui_prompt_end", ctx);
		const busyAfterEnd = state();
		await fire("ui_prompt_start", ctx);
		const asking = state();
		await fire("ui_prompt_start", ctx);
		const nestedAsking = state();
		await fire("ui_prompt_end", ctx);
		const afterInner = state();
		await fire("ui_prompt_end", ctx);
		const resumed = state();
		await fire("ui_prompt_start", ctx);
		await fire("agent_start", ctx);
		const restartedBusy = state();
		await fire("ui_prompt_start", ctx);
		const restartedAsking = state();
		await fire("ui_prompt_end", ctx);
		const restartedResumed = state();
		await fire("agent_end", ctx);
		const ended = state();
		await fire("agent_start", ctx);
		await fire("ui_prompt_start", ctx);
		await fire("ui_prompt_start", ctx);
		await fire("session_start", ctx);
		hookAs("a-session", "turn-start");
		await fire("ui_prompt_start", ctx);
		const afterSessionResetAsk = state();
		await fire("ui_prompt_end", ctx);
		const afterSessionResetEnd = state();
		await fire("session_shutdown", ctx);
		result({ idle, idleAfterPrompt, busy, busyAfterEnd, asking, nestedAsking, afterInner, resumed, restartedBusy, restartedAsking, restartedResumed, ended, afterSessionResetAsk, afterSessionResetEnd });
		break;
	}
	case "timeout": {
		const started = Date.now();
		await fire("session_start", ctxFor("a-session"));
		result({ elapsed: Date.now() - started, errors });
		break;
	}
	case "stored": {
		await fire("session_start", ctxFor("a-session"));
		result({ sends });
		break;
	}
}
process.exit(0);
`

func TestPiExtensionKeepsTheLauncherAddressOutOfTheDerivedIDs(t *testing.T) {
	t.Run("derived from each session id", func(t *testing.T) {
		got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{"SCENARIO": "identity"}, 60*time.Second)
		for name, want := range map[string]string{"first": "first-session", "second": "second-session"} {
			if got[name] != want {
				t.Errorf("the %s session address = %v, want %q", name, got[name], want)
			}
		}
	})

	t.Run("the launcher's address outlives every session", func(t *testing.T) {
		got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{
			"SCENARIO":    "identity",
			"RECADO_ADDR": "recado://local/boss",
		}, 60*time.Second)
		for _, name := range []string{"first", "second"} {
			if got[name] != "boss" {
				t.Errorf("the %s session address = %v, want the launcher's boss", name, got[name])
			}
		}
	})

	t.Run("an address inherited from a parent session is ignored", func(t *testing.T) {
		for _, marker := range []string{"claude", "pi"} {
			t.Run("marker="+marker, func(t *testing.T) {
				got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{
					"SCENARIO":       "identity",
					"RECADO_HARNESS": marker,
					"RECADO_ADDR":    "recado://local/parent-boss",
				}, 60*time.Second)
				for name, want := range map[string]string{"first": "first-session", "second": "second-session"} {
					if got[name] != want {
						t.Errorf("the %s session address = %v, want %q", name, got[name], want)
					}
				}
			})
		}
	})
}

// nestedParent registers a live parent session of harness with a message
// waiting. The returned check fails the test if its entry or mailbox changed.
func nestedParent(t *testing.T, state, harness string, run func(string, string, ...string) string) func() {
	t.Helper()
	run("boss", harness, "hook", harness, "session-start")
	short := strings.Fields(run("sender", harness, "send", "boss", "for the parent"))[0]
	st, err := store.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	before, err := st.Lookup("boss")
	if err != nil {
		t.Fatal(err)
	}
	status := run("sender", harness, "status", short)
	return func() {
		t.Helper()
		after, err := st.Lookup("boss")
		if err != nil {
			t.Fatal(err)
		}
		if after != before {
			t.Errorf("the parent's entry after the nested session = %+v, want %+v", after, before)
		}
		if got := run("sender", harness, "status", short); got != status {
			t.Errorf("the parent's message after the nested session = %q, want %q", got, status)
		}
	}
}

func TestNestedPiSessionLeavesItsParentAlone(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, run := realRecado(t, root)
	state := filepath.Join(root, "state")
	parentUntouched := nestedParent(t, state, "pi", run)

	got := runShimIn(t, root, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO":         "backlog",
		"RECADO_HARNESS":   "pi",
		"RECADO_ADDR":      "boss",
		"RECADO_MANAGER":   "recado://local/manager",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 10*time.Second)
	if sends, _ := got["sends"].([]any); len(sends) != 0 {
		t.Errorf("the nested session received %v, want none of the parent's messages", sends)
	}
	parentUntouched()
	st, err := store.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	nested, err := st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if nested.LaunchedBy != "" {
		t.Errorf("nested launched_by = %q, want none: its parent inherited RECADO_MANAGER", nested.LaunchedBy)
	}
	if nested.Model != "fake-model" {
		t.Errorf("nested model = %q, want the model Pi reported", nested.Model)
	}
}

func TestPiExtensionRecordsLaunchedModelAndCreator(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	got := runShimIn(t, root, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO":         "lifecycle",
		"RECADO_ADDR":      "recado://local/worker",
		"RECADO_MANAGER":   "recado://local/manager",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 10*time.Second)
	if errors, _ := got["errors"].([]any); len(errors) != 0 {
		t.Errorf("the lifecycle left notices: %v", errors)
	}
	st, err := store.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	launched, err := st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if launched.LaunchedBy != "recado://local/manager" {
		t.Errorf("launched_by = %q, want the creating manager address", launched.LaunchedBy)
	}
	if launched.Model != "fake-model" {
		t.Errorf("model = %q, want the model Pi reported", launched.Model)
	}
}

func TestPiExtensionWithAnEmptyLauncherAddressDoesNotRecordCreator(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	got := runShimIn(t, root, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO":         "lifecycle",
		"RECADO_ADDR":      "",
		"RECADO_MANAGER":   "recado://local/manager",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 10*time.Second)
	if errors, _ := got["errors"].([]any); len(errors) != 0 {
		t.Errorf("the lifecycle left notices: %v", errors)
	}
	st, err := store.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := st.Lookup("a-session")
	if err != nil {
		t.Fatal(err)
	}
	if agent.LaunchedBy != "" {
		t.Errorf("launched_by = %q, want none: an empty RECADO_ADDR is unset", agent.LaunchedBy)
	}
}

func TestPiExtensionReloadKeepsLauncherAndSessionAddressesSeparate(t *testing.T) {
	for _, c := range []struct {
		name    string
		address string
		harness string
		first   string
		second  string
	}{
		{"derived", "", "", "first-session", "second-session"},
		{"launcher", "recado://local/boss", "", "boss", "boss"},
		{"nested", "recado://local/boss", "pi", "first-session", "second-session"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := map[string]string{"SCENARIO": "reload-identity"}
			if c.address != "" {
				env["RECADO_ADDR"] = c.address
			}
			if c.harness != "" {
				env["RECADO_HARNESS"] = c.harness
			}
			got := runShim(t, "recado.ts", Extension(), piRunner, env, 10*time.Second)
			for name, want := range map[string]string{"first": c.first, "afterReload": c.first, "second": c.second} {
				if got[name] != want {
					t.Errorf("the %s session address = %v, want %q", name, got[name], want)
				}
			}
		})
	}
}

func realRecado(t *testing.T, root string) (string, func(string, string, ...string) string) {
	t.Helper()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "recado"), "../../cmd/recado")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build recado: %v\n%s", err, out)
	}
	state := filepath.Join(root, "state")
	config := filepath.Join(root, "config")
	run := func(agent, harness string, args ...string) string {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, "recado"), args...)
		cmd.Env = append(os.Environ(), "RECADO_STATE_DIR="+state, "XDG_CONFIG_HOME="+config, "RECADO_ADDR="+agent, "RECADO_HARNESS="+harness)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("recado %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	return bin, run
}

func TestPiSessionStartDeliversBacklogOnce(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, run := realRecado(t, root)
	state := filepath.Join(root, "state")
	run("worker", "pi", "hook", "pi", "session-start")
	run("sender", "pi", "send", "worker", "waiting before start")
	got := runShimIn(t, root, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO":         "backlog",
		"RECADO_ADDR":      "worker",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 10*time.Second)
	sends, _ := got["sends"].([]any)
	if len(sends) != 1 {
		t.Fatalf("the session received %d turns, want the backlog exactly once: %v", len(sends), sends)
	}
	if msg, _ := sends[0].(map[string]any); !strings.Contains(msg["text"].(string), "waiting before start") {
		t.Errorf("the session received %v, want the backlog", sends[0])
	}
}

func TestPiRefusedBacklogRemainsStoredUntilRetry(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, run := realRecado(t, root)
	state := filepath.Join(root, "state")
	run("worker", "pi", "hook", "pi", "session-start")
	short := strings.Fields(run("sender", "pi", "send", "worker", "refused backlog"))[0]
	env := map[string]string{
		"SCENARIO":         "backlog",
		"RECADO_ADDR":      "worker",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
		"REFUSE":           "1",
	}
	got := runShimIn(t, root, "recado.ts", Extension(), piRunner, env, 10*time.Second)
	if sends, _ := got["sends"].([]any); len(sends) != 0 {
		t.Errorf("the refusing session received %v, want no turns", sends)
	}
	if status := strings.TrimSpace(run("worker", "pi", "status", short)); status != short+" stored" {
		t.Errorf("status = %q, want the refused backlog stored", status)
	}
	delete(env, "REFUSE")
	got = runShimIn(t, root, "recado.ts", Extension(), piRunner, env, 10*time.Second)
	if sends, _ := got["sends"].([]any); len(sends) != 1 {
		t.Errorf("the retry received %v, want the backlog exactly once", sends)
	}
	if status := strings.TrimSpace(run("worker", "pi", "status", short)); status != short+" queued" {
		t.Errorf("status = %q, want the accepted backlog queued", status)
	}
}

func TestPiAsyncCompactionRefusalRemainsStoredUntilRetry(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, run := realRecado(t, root)
	state := filepath.Join(root, "state")
	run("worker", "pi", "hook", "pi", "session-start")
	short := strings.Fields(run("sender", "pi", "send", "worker", "compaction backlog"))[0]
	env := map[string]string{
		"SCENARIO":         "backlog",
		"RECADO_ADDR":      "worker",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
		"ASYNC_REFUSE":     "1",
	}
	got := runShimIn(t, root, "recado.ts", Extension(), piRunner, env, 10*time.Second)
	if sends, _ := got["sends"].([]any); len(sends) != 0 {
		t.Errorf("the compacting session received %v, want no turns", sends)
	}
	if status := strings.TrimSpace(run("worker", "pi", "status", short)); status != short+" stored" {
		t.Errorf("status = %q, want the asynchronously refused backlog stored", status)
	}
	delete(env, "ASYNC_REFUSE")
	got = runShimIn(t, root, "recado.ts", Extension(), piRunner, env, 10*time.Second)
	if sends, _ := got["sends"].([]any); len(sends) != 1 {
		t.Errorf("the retry received %v, want the backlog exactly once", sends)
	}
	if status := strings.TrimSpace(run("worker", "pi", "status", short)); status != short+" queued" {
		t.Errorf("status = %q, want the accepted backlog queued", status)
	}
}

func TestPiExtensionAnswersEachPush(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{"SCENARIO": "ack"}, 60*time.Second)
		if got["reply"] != `{"ok":true}` {
			t.Errorf("the answer to an accepted push = %v, want an acceptance", got["reply"])
		}
		sends, _ := got["sends"].([]any)
		if len(sends) != 1 {
			t.Fatalf("the session took %d messages, want 1", len(sends))
		}
		if msg, _ := sends[0].(map[string]any); msg["text"] != "hello from recado" || msg["deliverAs"] != "steer" {
			t.Errorf("the session was given %v, want the pushed text, sent as steer", sends[0])
		}
	})

	t.Run("refused", func(t *testing.T) {
		got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{
			"SCENARIO": "ack",
			"REFUSE":   "1",
		}, 60*time.Second)
		reply, _ := got["reply"].(string)
		if !strings.Contains(reply, `"ok":false`) || !strings.Contains(reply, "not taking a turn") {
			t.Errorf("the answer to a refused push = %v, want a refusal carrying the reason", got["reply"])
		}
	})

	t.Run("compaction refuses before admitting the next push", func(t *testing.T) {
		got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{"SCENARIO": "compaction"}, 10*time.Second)
		if reply, _ := got["refused"].(string); !strings.Contains(reply, `"ok":false`) {
			t.Errorf("the answer during compaction = %v, want a refusal", got["refused"])
		}
		if got["accepted"] != `{"ok":true}` {
			t.Errorf("the answer after compaction = %v, want an acceptance", got["accepted"])
		}
		sends, _ := got["sends"].([]any)
		if len(sends) != 1 {
			t.Fatalf("the session received %v, want only the post-compaction message", sends)
		}
		if msg, _ := sends[0].(map[string]any); msg["text"] != "after compaction" {
			t.Errorf("the session received %v, want the post-compaction message", msg)
		}
	})

	t.Run("busy turn accepts a steered message", func(t *testing.T) {
		got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{"SCENARIO": "busy"}, 10*time.Second)
		if got["reply"] != `{"ok":true}` {
			t.Errorf("the answer while the agent is busy = %v, want an acceptance", got["reply"])
		}
		if sends, _ := got["sends"].([]any); len(sends) != 1 {
			t.Errorf("the busy session received %v, want one steered message", sends)
		}
	})

	t.Run("turn-end drain accepts a steered message", func(t *testing.T) {
		got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{
			"SCENARIO": "busy", "FAKE_RECADO": "turnend",
		}, 10*time.Second)
		sends, _ := got["sends"].([]any)
		if len(sends) != 2 {
			t.Fatalf("the session received %v, want the push and turn-end backlog", sends)
		}
		if msg, _ := sends[1].(map[string]any); msg["text"] != "handed over at turn end" || msg["deliverAs"] != "steer" {
			t.Errorf("the turn-end backlog = %v, want it sent as steer", sends[1])
		}
	})

	for _, c := range []struct{ name, env, reason string }{
		{"no model", "NO_MODEL", "no model"},
		{"no authentication", "NO_AUTH", "no configured model authentication"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{
				"SCENARIO": "ack", c.env: "1",
			}, 10*time.Second)
			reply, _ := got["reply"].(string)
			if !strings.Contains(reply, `"ok":false`) || !strings.Contains(reply, c.reason) {
				t.Errorf("the answer = %v, want a refusal explaining %s", got["reply"], c.reason)
			}
			if sends, _ := got["sends"].([]any); len(sends) != 0 {
				t.Errorf("the session received %v, want no turns", sends)
			}
		})
	}
}

func TestPiExtensionHandsOverWhatTheHookCouldNotPush(t *testing.T) {
	got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO":    "stored",
		"FAKE_RECADO": "stored",
	}, 60*time.Second)
	sends, _ := got["sends"].([]any)
	if len(sends) != 1 {
		t.Fatalf("the session took %d messages, want the 1 the hook handed over: %v", len(sends), got["sends"])
	}
	if msg, _ := sends[0].(map[string]any); msg["text"] != "handed over by the hook" {
		t.Errorf("the session was given %v, want the hook's stored message", sends[0])
	}
}

func TestPiExtensionGivesUpOnAWedgeRecado(t *testing.T) {
	got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO":    "timeout",
		"FAKE_RECADO": "hang",
	}, 30*time.Second)
	elapsed, _ := got["elapsed"].(float64)
	if elapsed > 15_000 {
		t.Errorf("a wedge recado held the session for %.0fms, want the hook bounded", elapsed)
	}
	if errors, _ := got["errors"].([]any); len(errors) == 0 {
		t.Error("a wedge recado left no notice for the human")
	} else if notice, _ := errors[0].(string); !strings.Contains(notice, "did not answer") {
		t.Errorf("the notice = %q, want it to say recado did not answer", notice)
	}
}

func TestPiExtensionCompletesALifecycleWithTheRealCLI(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	got := runShimIn(t, root, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO":         "lifecycle",
		"RECADO_STATE_DIR": filepath.Join(root, "state"),
		"PATH":             bin + ":/usr/bin:/bin",
	}, 10*time.Second)
	if errors, _ := got["errors"].([]any); len(errors) != 0 {
		t.Errorf("the lifecycle left notices: %v", errors)
	}
}

// piSteeredSessions runs one busy Pi session that receives a steered message,
// then a fresh session with the same session id.
func piSteeredSessions(t *testing.T, scenario string) (map[string]any, map[string]any) {
	t.Helper()
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	first := runShimIn(t, root, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO":         scenario,
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 30*time.Second)
	next := runShimIn(t, root, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO":         "secondSession",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 10*time.Second)
	return first, next
}

func TestPiSteeredMessageTakenIsReadByTurnEnd(t *testing.T) {
	first, next := piSteeredSessions(t, "steeredTaken")
	if first["pushed"] != true {
		t.Fatalf("the busy turn = %v, want the shim to accept the steered push", first)
	}
	if sends, _ := first["sends"].([]any); len(sends) != 1 {
		t.Fatalf("the busy turn received %v, want the steered message once", sends)
	}
	if status, _ := first["status"].(string); !strings.HasSuffix(status, " read") {
		t.Errorf("status at turn end = %q, want read: Pi took the steered message", status)
	}
	if sends, _ := next["sends"].([]any); len(sends) != 0 {
		t.Errorf("the next session received %v, want nothing: the taken message is read", sends)
	}
}

func TestPiSteeredMessageAbortedOrErroredAfterTakeStaysQueued(t *testing.T) {
	for _, scenario := range []string{"steeredAborted", "steeredErrored"} {
		t.Run(scenario, func(t *testing.T) {
			first, next := piSteeredSessions(t, scenario)
			if first["pushed"] != true {
				t.Fatalf("the busy turn = %v, want the shim to accept the steered push", first)
			}
			if status, _ := first["status"].(string); !strings.HasSuffix(status, " queued") {
				t.Errorf("status at turn end = %q, want queued: no completed answer followed the steered message", status)
			}
			sends, _ := next["sends"].([]any)
			if len(sends) != 1 {
				t.Fatalf("the next session received %v, want the message once", sends)
			}
			if msg, _ := sends[0].(map[string]any); !strings.Contains(msg["text"].(string), "for Pi") {
				t.Errorf("the next session received %v, want the steered message", msg)
			}
		})
	}
}

func TestPiSeveralSteeredMessagesBecomeReadWithOneAnswer(t *testing.T) {
	first, next := piSteeredSessions(t, "steeredSeveral")
	before, _ := first["before"].([]any)
	if len(before) != 3 {
		t.Fatalf("the busy turn = %v, want statuses for three steered messages before the answer", first)
	}
	for i, status := range before {
		if s, _ := status.(string); !strings.HasSuffix(s, " queued") {
			t.Errorf("before the answer, message %d status = %q, want queued", i, s)
		}
	}
	statuses, _ := first["statuses"].([]any)
	if len(statuses) != 3 {
		t.Fatalf("the busy turn = %v, want statuses for three steered messages", first)
	}
	for i, status := range statuses {
		if s, _ := status.(string); !strings.HasSuffix(s, " read") {
			t.Errorf("after one answer, message %d status = %q, want read", i, s)
		}
	}
	if sends, _ := next["sends"].([]any); len(sends) != 0 {
		t.Errorf("the next session received %v, want nothing: all three messages are read", sends)
	}
}

func TestPiNonUserMessageDoesNotMarkASteeredMessageRead(t *testing.T) {
	first, next := piSteeredSessions(t, "steeredNonUser")
	if status, _ := first["status"].(string); !strings.HasSuffix(status, " queued") {
		t.Errorf("status at turn end = %q, want queued: an assistant message is not the user message Pi took", status)
	}
	sends, _ := next["sends"].([]any)
	if len(sends) != 1 {
		t.Fatalf("the next session received %v, want the steered message once", sends)
	}
}

func TestPiSteeredMessageNotTakenStaysQueued(t *testing.T) {
	first, next := piSteeredSessions(t, "steeredWaiting")
	if first["pushed"] != true {
		t.Fatalf("the busy turn = %v, want the shim to accept the steered push", first)
	}
	if status, _ := first["status"].(string); !strings.HasSuffix(status, " queued") {
		t.Errorf("status at turn end = %q, want queued: Pi left the message waiting", status)
	}
	sends, _ := next["sends"].([]any)
	if len(sends) != 1 {
		t.Fatalf("the next session received %v, want the waiting message once", sends)
	}
	if msg, _ := sends[0].(map[string]any); !strings.Contains(msg["text"].(string), "for Pi") {
		t.Errorf("the next session received %v, want the waiting message", msg)
	}
}

func TestPiNewSessionInTheSameProcessTakesAQueuedMessageOnce(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "newSession")
	if got["pushed"] != true {
		t.Fatalf("the busy push = %v, want the shim to accept it", got)
	}
	for key, want := range map[string]string{
		"before":      "queued",
		"afterNew":    "queued",
		"beforeModel": "queued",
		"afterModel":  "read",
	} {
		if status, _ := got[key].(string); !strings.HasSuffix(status, " "+want) {
			t.Errorf("%s = %q, want %s", key, status, want)
		}
	}
	sends, _ := got["sends"].([]any)
	if len(sends) != 2 {
		t.Fatalf("the sessions received %v, want the old steer then one delivery to the new session", sends)
	}
	if msg, _ := sends[1].(map[string]any); !strings.Contains(msg["text"].(string), "for Pi") {
		t.Errorf("the new session received %v, want the queued message", msg)
	}
}

func TestPiHandsNothingOverAgainWhileItMayStillHaveTheMessage(t *testing.T) {
	for held, sends := range map[string]float64{
		"edited":   1,
		"waiting":  1,
		"prefixed": 1,
		// A rewrite of the whole message hides it, so the repeats are bounded.
		"rewritten": 4,
	} {
		t.Run(held, func(t *testing.T) {
			got := runShimWithRecado(t, shimsUnderTest()[0], "escapeHeld", "HELD="+held)
			if got["pushed"] != true || got["sends"] != sends {
				t.Errorf("got %v, want an accepted push and %v sends", got, sends)
			}
			checkShimStatus(t, got, "status", "queued")
		})
	}
}

func TestPiThatCannotTellLeavesAClearedMessageToTheNextSession(t *testing.T) {
	for _, without := range []string{"NO_EDITOR=1", "NO_PENDING=1", "PI_MODE=rpc"} {
		t.Run(without, func(t *testing.T) {
			checkClearedReachesTheNextSession(t, runShimWithRecado(t, shimsUnderTest()[0], "escapeCleared", without))
		})
	}
}

func checkClearedReachesTheNextSession(t *testing.T, got map[string]any) {
	t.Helper()
	if got["pushed"] != true {
		t.Fatalf("the busy push = %v, want the shim to accept it", got)
	}
	for key, want := range map[string]string{
		"afterEscape": "queued",
		"afterTurn":   "queued",
		"afterNew":    "queued",
		"final":       "read",
	} {
		if status, _ := got[key].(string); !strings.HasSuffix(status, " "+want) {
			t.Errorf("%s = %q, want %s", key, status, want)
		}
	}
	sends, _ := got["sends"].([]any)
	if len(sends) != 2 {
		t.Fatalf("the session received %v, want the cleared message only in the next session", sends)
	}
	if msg, _ := sends[1].(map[string]any); !strings.Contains(msg["text"].(string), "for Pi") {
		t.Errorf("the next session received %v, want the queued message", msg)
	}
}

func TestPiEscapeThenClearedMessageIsHandedOverAgainInTheSameSession(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "escapeRedelivered")
	if got["pushed"] != true {
		t.Fatalf("the busy push = %v, want the shim to accept it", got)
	}
	if got["atEscape"] != float64(1) {
		t.Errorf("sends when the escaped turn ended = %v, want 1: the text is in the editor", got["atEscape"])
	}
	if got["afterClear"] != float64(2) {
		t.Errorf("sends after the turn that followed the clear = %v, want 2", got["afterClear"])
	}
	checkShimStatus(t, got, "beforeAnswer", "queued")
	checkShimStatus(t, got, "afterAnswer", "read")
	sends, _ := got["sends"].([]any)
	if len(sends) != 2 || !reflect.DeepEqual(sends[0], sends[1]) {
		t.Errorf("the session received %v, want the same message once more and never again", sends)
	}
}

func TestPiEscapeThenSubmittedTextCountsAsReadWithoutAnotherDelivery(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "escapeSubmitted")
	if got["pushed"] != true {
		t.Fatalf("the busy push = %v, want the shim to accept it", got)
	}
	if status, _ := got["beforeAnswer"].(string); !strings.HasSuffix(status, " queued") {
		t.Errorf("before the answer = %q, want queued", status)
	}
	if status, _ := got["afterAnswer"].(string); !strings.HasSuffix(status, " read") {
		t.Errorf("after the answer = %q, want read", status)
	}
	sends, _ := got["sends"].([]any)
	if len(sends) != 1 {
		t.Fatalf("the session received %v, want the original steer only: submitting the restored text counts as read", sends)
	}
}

func checkShimStatus(t *testing.T, got map[string]any, key, want string) {
	t.Helper()
	status, _ := got[key].(string)
	if !strings.HasSuffix(status, " "+want) {
		t.Errorf("%s = %q, want %s", key, status, want)
	}
}

func TestPiTwoRestoredMessagesSubmittedTogetherCountAsRead(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "escapeRestoredSeveral")
	if pushed, _ := got["pushed"].([]any); len(pushed) != 2 || pushed[0] != true || pushed[1] != true {
		t.Fatalf("the busy pushes = %v, want both accepted", pushed)
	}
	for _, c := range []struct{ key, want string }{{"afterEscape", "queued"}, {"afterAnswer", "read"}} {
		statuses, _ := got[c.key].([]any)
		if len(statuses) != 2 {
			t.Fatalf("%s = %v, want a status for each restored message", c.key, got[c.key])
		}
		for i, status := range statuses {
			if s, _ := status.(string); !strings.HasSuffix(s, " "+c.want) {
				t.Errorf("%s[%d] = %q, want %s", c.key, i, s, c.want)
			}
		}
	}
	if sends, _ := got["sends"].([]any); len(sends) != 2 {
		t.Fatalf("the session received %v, want the two original steers only", sends)
	}
}

func TestPiRestoredMessageAfterTypedTextCountsAsRead(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "escapeTypedBefore")
	if got["pushed"] != true {
		t.Fatalf("the busy push = %v, want the shim to accept it", got)
	}
	checkShimStatus(t, got, "afterEscape", "queued")
	checkShimStatus(t, got, "afterAnswer", "read")
	if sends, _ := got["sends"].([]any); len(sends) != 1 {
		t.Fatalf("the session received %v, want the original steer only", sends)
	}
}

func TestPiMessageWithALineAppendedByAnExtensionCountsAsRead(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "appendedLine")
	if got["pushed"] != true {
		t.Fatalf("the busy push = %v, want the shim to accept it", got)
	}
	checkShimStatus(t, got, "beforeAnswer", "queued")
	checkShimStatus(t, got, "afterAnswer", "read")
	if sends, _ := got["sends"].([]any); len(sends) != 1 {
		t.Fatalf("the session received %v, want the steered message once", sends)
	}
}

func TestPiMessageTakenThenErroredIsReadByTheRetry(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "errorRetry")
	if got["pushed"] != true {
		t.Fatalf("the busy push = %v, want the shim to accept it", got)
	}
	checkShimStatus(t, got, "afterError", "queued")
	checkShimStatus(t, got, "afterRetry", "read")
	if sends, _ := got["sends"].([]any); len(sends) != 1 {
		t.Fatalf("the session received %v, want the steered message once", sends)
	}
}

func TestPiMessageTakenThenAbortedIsReadByATypedTurn(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "abortTypedTurn")
	if got["pushed"] != true {
		t.Fatalf("the busy push = %v, want the shim to accept it", got)
	}
	checkShimStatus(t, got, "afterAbort", "queued")
	checkShimStatus(t, got, "afterTypedTurn", "read")
	if sends, _ := got["sends"].([]any); len(sends) != 1 {
		t.Fatalf("the session received %v, want the steered message once", sends)
	}
}

func TestPiMessageTakenThenAbortedIsDeliveredOnceInTheNewSession(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "abortThenNew")
	if got["pushed"] != true {
		t.Fatalf("the busy push = %v, want the shim to accept it", got)
	}
	checkShimStatus(t, got, "afterAbort", "queued")
	checkShimStatus(t, got, "afterNew", "queued")
	checkShimStatus(t, got, "afterAnswer", "read")
	sends, _ := got["sends"].([]any)
	if len(sends) != 2 {
		t.Fatalf("the sessions received %v, want the old steer then one delivery to the new session", sends)
	}
	if msg, _ := sends[1].(map[string]any); !strings.Contains(msg["text"].(string), "for Pi") {
		t.Errorf("the new session received %v, want the queued message", msg)
	}
}

func TestPiQuotingAMessagesBodyWithoutItsFirstLineDoesNotCountAsIt(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "quotesBodyOnly")
	if got["pushed"] != true {
		t.Fatalf("the busy push = %v, want the shim to accept it", got)
	}
	checkShimStatus(t, got, "afterAnswer", "queued")
	if sends, _ := got["sends"].([]any); len(sends) != 1 {
		t.Fatalf("the session received %v, want the steered message once", sends)
	}
}

func TestPiIdlePushIsReadOnlyAfterAnAssistantAnswerAndDeliveredOnce(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "idlePush")
	if got["pushed"] != true {
		t.Fatalf("the idle push = %v, want the shim to accept it", got)
	}
	for key, want := range map[string]string{
		"afterStart":   "queued",
		"beforeAnswer": "queued",
		"afterAnswer":  "read",
		"final":        "read",
	} {
		if status, _ := got[key].(string); !strings.HasSuffix(status, " "+want) {
			t.Errorf("%s = %q, want %s", key, status, want)
		}
	}
	sends, _ := got["sends"].([]any)
	if len(sends) != 1 {
		t.Fatalf("the session received %v, want the idle push once", sends)
	}
}

func TestPiExtensionIgnoresAnOlderRecadoOnMessageRead(t *testing.T) {
	argsLog := filepath.Join(t.TempDir(), "args")
	got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO":    "messageRead",
		"FAKE_RECADO": "old",
		"ARGS_LOG":    argsLog,
	}, 10*time.Second)
	if got["reply"] != `{"ok":true}` {
		t.Errorf("the answer to the steered push = %v, want an acceptance", got["reply"])
	}
	if sends, _ := got["sends"].([]any); len(sends) != 1 {
		t.Errorf("the session received %v, want the steered message once", sends)
	}
	if errors, _ := got["errors"].([]any); len(errors) != 0 {
		t.Errorf("the older recado left notices: %v", errors)
	}
	log, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "message-read") || !strings.Contains(string(log), "--message ID-1") {
		t.Errorf("recado was called with %q, want the message-read report for ID-1", string(log))
	}
}

func TestPiExtensionPromptEventsSetAndClearAskingDuringARun(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	got := runShimIn(t, root, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO":         "promptState",
		"RECADO_STATE_DIR": filepath.Join(root, "state"),
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	for key, want := range map[string]string{
		"idle": "", "idleAfterPrompt": "", "busy": "busy",
		"busyAfterEnd": "busy", "asking": "asking", "nestedAsking": "asking",
		"afterInner": "asking", "resumed": "busy", "restartedBusy": "busy",
		"restartedAsking": "asking", "restartedResumed": "busy", "ended": "idle",
		"afterSessionResetAsk": "asking", "afterSessionResetEnd": "busy",
	} {
		if got[key] != want {
			t.Errorf("%s = %v, want %s (all: %v)", key, got[key], want, got)
		}
	}
}

func TestPiExtensionNamesWhyAHookFailed(t *testing.T) {
	for _, c := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"recado is missing", map[string]string{"PATH": t.TempDir()}, "not on PATH"},
		{"recado fails", map[string]string{"FAKE_RECADO": "fail"}, "the state directory is not writable"},
		{"recado prints nothing", map[string]string{"FAKE_RECADO": "empty"}, "unusable response"},
		{"recado prints garbage", map[string]string{"FAKE_RECADO": "garbage"}, "unusable response"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := map[string]string{"SCENARIO": "timeout"}
			for name, value := range c.env {
				env[name] = value
			}
			got := runShim(t, "recado.ts", Extension(), piRunner, env, 10*time.Second)
			errors, _ := got["errors"].([]any)
			if len(errors) != 1 {
				t.Fatalf("the notices = %v, want one", got["errors"])
			}
			notice, _ := errors[0].(string)
			if !strings.Contains(notice, c.want) {
				t.Errorf("the notice = %q, want it to contain %q", notice, c.want)
			}
			if strings.Contains(c.want, "PATH") != strings.Contains(notice, "PATH") {
				t.Errorf("the notice = %q blames PATH for the wrong failure", notice)
			}
		})
	}
}

func TestShimsEnforceTheRunDirectoryMode(t *testing.T) {
	cases := []struct {
		name, shim, runner string
		content            []byte
	}{
		{"pi", "recado.ts", piRunner, Extension()},
		{"opencode", "recado-plugin.js", openCodeRunner, Plugin()},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := shimRoot(t)
			run := filepath.Join(root, "state", "run")
			if err := os.MkdirAll(run, 0o755); err != nil {
				t.Fatal(err)
			}
			// MkdirAll's mode is subject to the umask, so set it explicitly.
			if err := os.Chmod(run, 0o755); err != nil {
				t.Fatal(err)
			}
			got := runShimIn(t, root, c.shim, c.content, c.runner, map[string]string{
				"SCENARIO":         "dir",
				"RECADO_STATE_DIR": filepath.Join(root, "state"),
			}, 60*time.Second)
			if got["mode"] != "700" {
				t.Errorf("run/ mode = %v, want 700", got["mode"])
			}
		})
	}
}
