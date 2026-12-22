package harness

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const openCodeRunner = dialJS + `
import { pathToFileURL } from "node:url";
import * as fs from "node:fs";
import * as net from "node:net";

const plugin = (await import(pathToFileURL(process.env.SHIM).href)).default;
const scenario = process.env.SCENARIO;
const prompts = [];
const refused = new Set((process.env.REFUSE ?? "").split(",").filter(Boolean));
const tools = {};
const shells = {};
const events = [];
const failures = [];
const logError = console.error;
console.error = (...args) => { failures.push(args.join(" ")); logError(...args); };

const ctx = {
	session: {
		async prompt({ sessionID, text, delivery }) {
			if (refused.has(sessionID)) throw new Error("session " + sessionID + " is busy");
			prompts.push({ sessionID, text, delivery });
		},
	},
	tool: { async hook(name, fn) { tools[name] = fn; } },
	shell: { async hook(name, fn) { shells[name] = fn; } },
	event: {
		async *subscribe({ signal }) {
			for (;;) {
				if (events.length) {
					const event = events.shift();
					yield event.value;
					event.done();
					continue;
				}
				if (signal.aborted) return;
				await new Promise((resolve) => setTimeout(resolve, 5));
			}
		},
	},
};
const result = (value) => console.log("RESULT " + JSON.stringify(value));
const stop = await plugin.setup(ctx);
const emit = (type, sessionID) => new Promise((done) =>
	events.push({ value: { type, data: { sessionID } }, done }));

const sockPath = process.env.RECADO_STATE_DIR + "/run/opencode-" + process.pid + "-1.sock";
const push = (frame) => dial(sockPath, frameLine(frame)).reply;

const cases = {
	async backlog() {
		await emit("session.created", "worker");
		const end = Date.now() + 4000;
		while (prompts.length === 0 && Date.now() < end) await new Promise((resolve) => setTimeout(resolve, 10));
		await new Promise((resolve) => setTimeout(resolve, 300));
		result({ prompts });
	},

	async unicode() {
		await emit("session.created", "ses_a");
		await dial(sockPath, ...splitInsideEuro({ agent: "ses_a", text: "split € here" })).reply;
		await push({ agent: "ses_a", text: longText });
		result({ split: prompts[0]?.text, long: prompts[1]?.text === longText });
	},

	async refusedBacklog() {
		await emit("session.created", "worker");
		await emit("session.created", "ses_b");
		result({ b: await push({ agent: "ses_b", text: "for B" }), prompts });
	},

	async flush() {
		await emit("session.created", "ses_a");
		await emit("session.created", "ses_b");
		const [a, b] = await Promise.all([
			push({ agent: "ses_a", text: "for A" }),
			push({ agent: "ses_b", text: "for B" }),
		]);
		result({ a, b, prompts });
	},

	async shells() {
		await emit("session.created", "ses_a");
		await emit("session.created", "ses_b");
		tools["execute.before"]({ tool: "bash", sessionID: "ses_a", id: "call1" });
		tools["execute.before"]({ tool: "bash", sessionID: "ses_b", callID: "call2" });
		const ambiguous = { RECADO_ADDR: "launcher", RECADO_HARNESS: "opencode" };
		shells["create.before"]({ command: "recado send", cwd: "/tmp", env: ambiguous });
		tools["execute.after"]({ id: "call1", sessionID: "ses_a" });
		tools["execute.after"]({ callID: "call2", sessionID: "ses_b" });
		tools["execute.before"]({ tool: "bash", sessionID: "ses_a", id: "call3" });
		const single = {};
		shells["create.before"]({ command: "recado send", cwd: "/tmp", env: single });
		result({ ambiguous, single });
	},

	async dir() {
		await emit("session.created", "ses_a");
		result({ mode: (fs.statSync(process.env.RECADO_STATE_DIR + "/run").mode & 0o777).toString(8) });
	},

	async lifecycle() {
		await emit("session.created", "ses_a");
		await emit("session.execution.started", "ses_a");
		await emit("session.execution.succeeded", "ses_a");
		result({ failures });
	},

	async unknown() {
		result({ reply: await push({ agent: "ses_gone", text: "for a session that is gone" }) });
	},

	async identity() {
		await emit("session.created", "ses_a");
		const env = {};
		shells["create.before"]({ command: "recado send", cwd: "/tmp", env });
		result({ addr: env.RECADO_ADDR, harness: env.RECADO_HARNESS });
	},
};

await cases[scenario]();
stop();
process.exit(0);
`

func TestOpenCodeSessionStartDeliversBacklogOnce(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, run := realRecado(t, root)
	state := filepath.Join(root, "state")
	run("worker", "opencode", "hook", "opencode", "session-start")
	run("sender", "opencode", "send", "worker", "waiting before start")
	got := runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "backlog",
		"RECADO_ADDR":      "worker",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 10*time.Second)
	prompts, _ := got["prompts"].([]any)
	if len(prompts) != 1 {
		t.Fatalf("the session received %d turns, want the backlog exactly once: %v", len(prompts), prompts)
	}
	if msg, _ := prompts[0].(map[string]any); !strings.Contains(msg["text"].(string), "waiting before start") {
		t.Errorf("the session received %v, want the backlog", prompts[0])
	}
}

func TestOpenCodePluginCompletesALifecycleWithTheRealCLI(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	got := runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "lifecycle",
		"RECADO_STATE_DIR": filepath.Join(root, "state"),
		"PATH":             bin + ":/usr/bin:/bin",
	}, 10*time.Second)
	if failures, _ := got["failures"].([]any); len(failures) != 0 {
		t.Errorf("the lifecycle logged failures: %v", failures)
	}
}

func TestOpenCodeRefusedBacklogRemainsStoredWithoutBlockingOtherSessions(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, run := realRecado(t, root)
	state := filepath.Join(root, "state")
	run("worker", "opencode", "hook", "opencode", "session-start")
	short := strings.Fields(run("sender", "opencode", "send", "worker", "refused backlog"))[0]
	got := runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "refusedBacklog",
		"REFUSE":           "worker",
		"RECADO_ADDR":      "worker",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 10*time.Second)
	if got["b"] != `{"ok":true}` {
		t.Errorf("reply for B = %v, want an acceptance despite worker's refusal", got["b"])
	}
	if status := strings.TrimSpace(run("worker", "opencode", "status", short)); status != short+" stored" {
		t.Errorf("status = %q, want the refused backlog stored", status)
	}
}

func TestOpenCodePluginKeepsDeliveringAfterARefusedPrompt(t *testing.T) {
	got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO": "flush",
		"REFUSE":   "ses_a",
	}, 60*time.Second)
	if reply, _ := got["a"].(string); !strings.Contains(reply, `"ok":false`) || !strings.Contains(reply, "busy") {
		t.Errorf("the answer to the refused frame = %v, want a refusal carrying the reason", got["a"])
	}
	if got["b"] != `{"ok":true}` {
		t.Errorf("the answer to the frame behind it = %v, want an acceptance", got["b"])
	}
	prompts, _ := got["prompts"].([]any)
	if len(prompts) != 1 {
		t.Fatalf("the sessions were prompted %d times, want only the accepted one: %v", len(prompts), prompts)
	}
	if prompt, _ := prompts[0].(map[string]any); prompt["sessionID"] != "ses_b" || prompt["text"] != "for B" || prompt["delivery"] != "queue" {
		t.Errorf("the session was given %v, want B's text as a queued turn", prompts[0])
	}
}

func TestOpenCodePluginAttributesAShellToItsSession(t *testing.T) {
	got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{"SCENARIO": "shells"}, 60*time.Second)
	ambiguous, _ := got["ambiguous"].(map[string]any)
	if addr, ok := ambiguous["RECADO_ADDR"]; ok {
		t.Errorf("an ambiguous shell was given RECADO_ADDR %q, want none", addr)
	}
	single, _ := got["single"].(map[string]any)
	if single["RECADO_ADDR"] != "ses_a" || single["RECADO_HARNESS"] != "opencode" {
		t.Errorf("the shell's environment = %v, want ses_a's address", single)
	}
}

func TestOpenCodePluginRefusesAFrameForAnUnknownSession(t *testing.T) {
	got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{"SCENARIO": "unknown"}, 60*time.Second)
	reply, _ := got["reply"].(string)
	if !strings.Contains(reply, `"ok":false`) || !strings.Contains(reply, "ses_gone") {
		t.Errorf("the answer = %v, want a refusal naming the unknown session", got["reply"])
	}
}

func TestNestedOpenCodeSessionLeavesItsParentAlone(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, run := realRecado(t, root)
	state := filepath.Join(root, "state")
	parentUntouched := nestedParent(t, state, "opencode", run)

	got := runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "backlog",
		"RECADO_HARNESS":   "opencode",
		"RECADO_ADDR":      "boss",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	if prompts, _ := got["prompts"].([]any); len(prompts) != 0 {
		t.Errorf("the nested session received %v, want none of the parent's messages", prompts)
	}
	parentUntouched()
}

func TestOpenCodePluginIgnoresAnInheritedAddress(t *testing.T) {
	for _, c := range []struct {
		name    string
		harness string
		want    string
	}{
		{"foreign harness", "pi", "ses_a"},
		{"launcher without harness", "", "boss"},
		{"parent opencode session", "opencode", "ses_a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := map[string]string{
				"SCENARIO":    "identity",
				"RECADO_ADDR": "recado://local/boss",
			}
			if c.harness != "" {
				env["RECADO_HARNESS"] = c.harness
			}
			got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, env, 60*time.Second)
			if got["addr"] != c.want || got["harness"] != "opencode" {
				t.Errorf("identity = %v, want addr=%q harness=\"opencode\"", got, c.want)
			}
		})
	}
}
