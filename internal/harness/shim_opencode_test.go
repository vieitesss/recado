package harness

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

const openCodeRunner = dialJS + `
import { pathToFileURL } from "node:url";
import { execFile } from "node:child_process";
import * as fs from "node:fs";
import * as net from "node:net";

const plugin = (await import(pathToFileURL(process.env.SHIM).href)).default;
const scenario = process.env.SCENARIO;
const attempts = [];
const prompts = [];
const refused = new Set((process.env.REFUSE ?? "").split(",").filter(Boolean));
const tools = {};
const shells = {};
const events = [];
const failures = [];
const held = new Map();
const locations = {};
const sessionModels = {};
const logError = console.error;
console.error = (...args) => { failures.push(args.join(" ")); logError(...args); };

const ctx = {
	session: {
		async get({ sessionID }) {
			if (process.env.SESSION_GET_FAILS === "1" || sessionID === "ses_fail") throw new Error("session " + sessionID + " is gone");
			if (sessionID === "ses_hang") return new Promise(() => {});
			const session = { location: { directory: locations[sessionID] ?? "" } };
			if (sessionModels[sessionID]) session.model = sessionModels[sessionID];
			return session;
		},
		async prompt({ sessionID, text, delivery }) {
			attempts.push({ sessionID, text });
			if (refused.has(sessionID)) throw new Error("session " + sessionID + " is busy");
			const wait = held.get(sessionID);
			if (wait) await wait();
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
const emit = (type, sessionID, data = {}) => new Promise((done) =>
	events.push({ value: { type, data: { sessionID, ...data } }, done }));
const emitRaw = (type, data) => new Promise((done) =>
	events.push({ value: { type, data }, done }));

const sockPath = process.env.RECADO_STATE_DIR + "/run/opencode-" + process.pid + "-1.sock";
const push = (frame) => dial(sockPath, frameLine(frame)).reply;
const forB = { agent: "ses_b", id: "ID-B", text: "for B" };
const promptsForB = () => prompts.filter((p) => p.sessionID === "ses_b").length;
const twoSessions = async () => {
	await emit("session.created", "ses_a");
	await emit("session.created", "ses_b");
};

// hold makes the session's next prompt wait until the scenario settles it.
function hold(sessionID) {
	let enter, release, refuse;
	const entered = new Promise((resolve) => { enter = resolve; });
	const outcome = new Promise((resolve, reject) => {
		release = resolve;
		refuse = () => reject(new Error("session " + sessionID + " is busy"));
	});
	held.set(sessionID, () => { held.delete(sessionID); enter(); return outcome; });
	return { entered, release, refuse };
}

// occupy puts a prompt for ses_a in front of the queue, so what follows waits.
async function occupy() {
	const gate = hold("ses_a");
	push({ agent: "ses_a", text: "for A" });
	await gate.entered;
	return gate;
}

const recado = (...args) => new Promise((resolve, reject) =>
	execFile("recado", args, { encoding: "utf8", env: { ...process.env, RECADO_ADDR: "sender", RECADO_HARNESS: "opencode" } },
		(err, stdout, stderr) => err ? reject(new Error(stderr)) : resolve(stdout)));
const recadoAs = (addr, ...args) => new Promise((resolve, reject) => {
	const child = execFile("recado", args, { encoding: "utf8", env: { ...process.env, RECADO_ADDR: addr, RECADO_HARNESS: "opencode" } },
		(err, stdout, stderr) => err ? reject(new Error(stderr)) : resolve(stdout));
	child.stdin?.on("error", () => {});
	child.stdin?.end("{}");
});
const waitFor = async (ready, ms = 4000) => {
	const end = Date.now() + ms;
	while (!ready() && Date.now() < end) await new Promise((resolve) => setTimeout(resolve, 10));
};

// retried has recado drain the message to B again, and reports how it ended.
async function retried(sent) {
	await emit("session.execution.succeeded", "ses_b");
	await settle();
	result({ pushed: sent.pushed, b: promptsForB(), status: (await recado("status", sent.short)).trim() });
}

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

	async lateQueued() {
		await twoSessions();
		const a = await occupy();
		const sent = JSON.parse(await recado("send", "ses_b", "for B", "--json"));
		a.release();
		await settle();
		await retried(sent);
	},

	async lateSubmitting() {
		await twoSessions();
		const b = hold("ses_b");
		const sent = JSON.parse(await recado("send", "ses_b", "for B", "--json"));
		b.release();
		await settle();
		await retried(sent);
	},

	async latePending() {
		await twoSessions();
		const waiting = process.env.HOLD === "waiting";
		const gate = waiting ? await occupy() : hold("ses_b");
		const late = dial(sockPath, frameLine(forB));
		await (waiting ? settle() : gate.entered);
		late.hangUp();
		await emit("session.execution.succeeded", "ses_b"); // pending lists ID-B
		gate.release();
		await settle();
		await emit("session.execution.succeeded", "ses_b"); // and lists it again
		await settle();
		result({ b: promptsForB() });
	},

	async repeat() {
		await twoSessions();
		const waiting = process.env.HOLD === "waiting";
		const gate = waiting ? await occupy() : hold("ses_b");
		const first = push(forB);
		await (waiting ? settle() : gate.entered);
		const second = push(forB);
		await settle();
		gate.release();
		result({ first: await first, second: await second, b: promptsForB() });
	},

	async refusedRepeat() {
		await twoSessions();
		const waiting = process.env.HOLD === "waiting";
		const a = waiting ? await occupy() : undefined;
		const b = hold("ses_b");
		const first = push(forB);
		await (waiting ? settle() : b.entered);
		const second = push(forB);
		await settle();
		a?.release();
		await b.entered;
		b.refuse();
		const replies = [await first, await second];
		result({ replies, later: await push(forB), b: promptsForB() });
	},

	async senderGone() {
		await twoSessions();
		const a = await occupy();
		const late = dial(sockPath, frameLine(forB));
		await settle();
		late.hangUp();
		await settle();
		a.release();
		await settle();
		result({ b: promptsForB() });
	},

	async refusedHandedOver() {
		await twoSessions();
		const b = hold("ses_b");
		const late = dial(sockPath, frameLine(forB));
		await b.entered;
		late.hangUp();
		await emit("session.execution.succeeded", "ses_b"); // pending lists ID-B
		b.refuse();
		await settle();
		await emit("session.execution.started", "ses_b"); // the next event
		await settle();
		result({ b: promptsForB() });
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

	async sessionDirectory() {
		await emit("session.created", "ses_a", { location: { directory: process.env.SESSION_DIR } });
		result({});
	},

	async sessionDiscovered() {
		locations["ses_a"] = process.env.SESSION_DIR;
		await emit("session.execution.started", "ses_a");
		await settle();
		result({});
	},

	async sessionDirectoryUnknown() {
		await emit("session.execution.started", "ses_a");
		await settle();
		result({});
	},

	async sessionLookupHangs() {
		await emit("session.created", "ses_hang");
		await emit("session.created", "ses_fail");
		await emit("session.created", "ses_other", { location: { directory: process.env.SESSION_DIR } });
		result({});
	},

	async refusedKeepsHandedOver() {
		await twoSessions();
		const gate = hold("ses_a");
		const first = push({ agent: "ses_a", id: "ID-P", text: "pushed A" });
		await gate.entered;
		await emit("session.execution.succeeded", "ses_a");
		gate.refuse();
		const firstReply = await first;
		const second = await push({ agent: "ses_b", id: "ID-B", text: "for B" });
		await emit("session.execution.started", "ses_a");
		result({ first: firstReply, second, prompts });
	},

	async handedOverAfterDelete() {
		await twoSessions();
		const gate = hold("ses_a");
		await emit("session.execution.succeeded", "ses_a");
		await gate.entered;
		const errors = failures.length;
		gate.refuse();
		await waitFor(() => failures.length > errors);
		await emit("session.deleted", "ses_a");
		const b = await push({ agent: "ses_b", id: "ID-B", text: "for B" });
		await emit("session.created", "ses_a");
		result({ b, prompts });
	},

	async recreatedWhileInFlight() {
		await emit("session.created", "ses_a");
		const gate = hold("ses_a");
		await emit("session.execution.succeeded", "ses_a");
		await gate.entered;
		await emit("session.deleted", "ses_a");
		await emit("session.created", "ses_a");
		gate.refuse();
		await waitFor(() => prompts.some((p) => p.sessionID === "ses_a"));
		result({ attempts: attempts.filter((p) => p.sessionID === "ses_a").length, prompts: prompts.filter((p) => p.sessionID === "ses_a") });
	},

	async refusedAfterEventsDuringPrompt() {
		const gate = hold("ses_a");
		await emit("session.created", "ses_a");
		await gate.entered;
		refused.add("ses_a");
		await emit("session.execution.started", "ses_a");
		await emit("session.execution.started", "ses_a");
		gate.refuse();
		await waitFor(() => attempts.filter((p) => p.sessionID === "ses_a").length >= 3);
		await settle();
		result({ attempts: attempts.filter((p) => p.sessionID === "ses_a").length });
	},

	async deletedDuringRefusedPrompt() {
		await emit("session.created", "ses_a");
		const gate = hold("ses_a");
		await emit("session.execution.succeeded", "ses_a");
		await gate.entered;
		await emit("session.execution.started", "ses_a");
		await emit("session.deleted", "ses_a");
		refused.add("ses_a");
		gate.refuse();
		await new Promise((resolve) => setTimeout(resolve, 150));
		const afterDelete = attempts.length;
		await emit("session.created", "ses_a");
		await new Promise((resolve) => setTimeout(resolve, 150));
		result({ afterDelete, afterRecreate: attempts.length });
	},

	async turnEvents() {
		await emit("session.created", "ses_a");
		await emit("session.execution.started", "ses_a");
		await emit("session.execution.succeeded", "ses_a");
		result({});
	},
	async modelStart() {
		await emit("session.created", "ses_a", { model: { id: "model-a", providerID: "prov-a", variant: "high" } });
		result({});
	},
	async modelSwitch() {
		await emit("session.created", "ses_a", { model: { id: "model-a", providerID: "prov-a", variant: "high" } });
		await emit("session.model.selected", "ses_a", { model: { id: "model-b", providerID: "prov-b", variant: "low" }, previous: { id: "model-a" } });
		await emit("session.execution.started", "ses_a");
		await emit("session.execution.succeeded", "ses_a");
		result({});
	},
	async modelTwoSessions() {
		await emit("session.created", "ses_a", { model: { id: "model-a", providerID: "prov-a" } });
		await emit("session.created", "ses_b", { model: { id: "model-b", providerID: "prov-b" } });
		await emit("session.step.started", "ses_a", { model: { id: "model-a-step", providerID: "prov-a", variant: "high" } });
		await emit("session.execution.started", "ses_a");
		await emit("session.execution.started", "ses_b");
		await emit("session.execution.succeeded", "ses_a");
		await emit("session.execution.succeeded", "ses_b");
		result({});
	},
	async modelFallback() {
		sessionModels["ses_a"] = { id: "model-get", providerID: "prov-get", variant: "high" };
		await emit("session.created", "ses_a");
		result({});
	},
	async modelEventWins() {
		sessionModels["ses_a"] = { id: "model-get", providerID: "prov-get" };
		await emit("session.created", "ses_a", { model: { id: "model-event", providerID: "prov-event" } });
		result({});
	},
	async modelDeleted() {
		await emit("session.created", "ses_a", { model: { id: "model-a", providerID: "prov-a" } });
		await emit("session.deleted", "ses_a");
		await emit("session.created", "ses_a");
		result({});
	},
	async sessionMoved() {
		if (process.env.SESSION_MODEL) {
			await recadoAs("ses_a", "hook", "opencode", "session-start", "--model", process.env.SESSION_MODEL);
		}
		const first = process.env.SESSION_DIR;
		const second = process.env.SESSION_DIR2;
		await emit("session.created", "ses_a", { location: { directory: first } });
		await emit("session.execution.started", "ses_a");
		const gate = hold("ses_a");
		const queued = push({ agent: "ses_a", text: "across the move" });
		await gate.entered;
		await emit("session.moved", "ses_a", { location: { directory: second } });
		gate.release();
		await queued;
		result({ prompts });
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

	async promptState() {
		const stateOf = async (id) => {
			const list = JSON.parse(await recado("agents", "--json")).agents ?? [];
			return list.find((a) => a.id === id)?.state ?? "";
		};
		await emit("session.created", "ses_a");
		await emit("session.created", "ses_child", { parentID: "ses_a" });
		await emit("session.execution.started", "ses_a");
		await emit("session.execution.started", "ses_child");
		await emit("permission.asked", "ses_a");
		const aAsked = await stateOf("ses_a"), childBusy = await stateOf("ses_child");
		await emit("form.created", "ses_a");
		await emit("permission.replied", "ses_a");
		const aStillAsked = await stateOf("ses_a");
		await emit("form.replied", "ses_a");
		const aResumed = await stateOf("ses_a");
		await emit("permission.asked", "ses_child");
		const childAsked = await stateOf("ses_child"), aStillBusy = await stateOf("ses_a");
		await emit("form.cancelled", "ses_child");
		const childResumed = await stateOf("ses_child");
		await emit("permission.asked", "ses_a");
		await emit("permission.asked", "ses_a");
		await emit("permission.replied", "ses_a");
		const aStillCounted = await stateOf("ses_a");
		await emit("permission.replied", "ses_a");
		const aDone = await stateOf("ses_a");
		result({ aAsked, childBusy, aStillAsked, aResumed, childAsked, aStillBusy, childResumed, aStillCounted, aDone });
	},

	async promptIDs() {
		const stateOf = async (id) => {
			const list = JSON.parse(await recado("agents", "--json")).agents ?? [];
			return list.find((a) => a.id === id)?.state ?? "";
		};
		await emit("session.created", "ses_a");
		const states = {};
		for (const [name, end] of [
			["succeeded", "session.execution.succeeded"],
			["failed", "session.execution.failed"],
			["interrupted", "session.execution.interrupted"],
		]) {
			await emit("session.execution.started", "ses_a");
			await emitRaw("permission.asked", { id: "per_" + name, sessionID: "ses_a" });
			await emitRaw("form.created", { form: { id: "frm_" + name, sessionID: "ses_a" } });
			states[name + "Ask"] = await stateOf("ses_a");
			await emit(end, "ses_a");
			states[name + "End"] = await stateOf("ses_a");
		}
		await emit("session.execution.started", "ses_a");
		await emitRaw("form.created", { form: { id: "frm_only", sessionID: "ses_a" } });
		states.formAsk = await stateOf("ses_a");
		await emitRaw("form.replied", { id: "frm_only", sessionID: "ses_a", answer: {} });
		states.formEnd = await stateOf("ses_a");
		await emitRaw("permission.asked", { id: "per_live", sessionID: "ses_a" });
		states.liveAsk = await stateOf("ses_a");
		await emitRaw("form.replied", { id: "frm_succeeded", sessionID: "ses_a", answer: {} });
		states.afterOldForm = await stateOf("ses_a");
		await emitRaw("permission.replied", { sessionID: "ses_a", requestID: "per_succeeded", reply: "once" });
		states.afterOldPermission = await stateOf("ses_a");
		await emitRaw("permission.replied", { sessionID: "ses_a", requestID: "per_live", reply: "once" });
		states.liveEnd = await stateOf("ses_a");
		result(states);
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

func TestOpenCodePromptsSetAndClearAskingOnlyWhenAllClose(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	got := runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "promptState",
		"RECADO_STATE_DIR": filepath.Join(root, "state"),
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	want := map[string]string{
		"aAsked":        "asking",
		"childBusy":     "busy",
		"aStillAsked":   "asking",
		"aResumed":      "busy",
		"childAsked":    "asking",
		"aStillBusy":    "busy",
		"childResumed":  "busy",
		"aStillCounted": "asking",
		"aDone":         "busy",
	}
	for key, state := range want {
		if got[key] != state {
			t.Errorf("%s = %v, want %s (all: %v)", key, got[key], state, got)
		}
	}
}

func TestOpenCodePromptsTrackIDsAndForgetAtRunEnd(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	got := runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "promptIDs",
		"RECADO_STATE_DIR": filepath.Join(root, "state"),
		"PATH":             bin + ":/usr/bin:/bin",
	}, 20*time.Second)
	want := map[string]string{
		"succeededAsk":       "asking",
		"failedAsk":          "asking",
		"interruptedAsk":     "asking",
		"succeededEnd":       "idle",
		"failedEnd":          "idle",
		"interruptedEnd":     "idle",
		"formAsk":            "asking",
		"formEnd":            "busy",
		"liveAsk":            "asking",
		"afterOldForm":       "asking",
		"afterOldPermission": "asking",
		"liveEnd":            "busy",
	}
	for key, state := range want {
		if got[key] != state {
			t.Errorf("%s = %v, want %s (all: %v)", key, got[key], state, got)
		}
	}
}

func TestOpenCodeSessionUsesItsOwnDirectory(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	dir := t.TempDir()
	runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "sessionDirectory",
		"SESSION_DIR":      dir,
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	ag := lookupShimAgent(t, state, "ses_a")
	if ag.CWD != dir {
		t.Errorf("session cwd = %q, want its own directory %q", ag.CWD, dir)
	}
	if ag.Name != store.DeriveName(dir) {
		t.Errorf("session name = %q, want %q", ag.Name, store.DeriveName(dir))
	}
}

func TestOpenCodeSessionFoundByAnotherEventGetsItsDirectory(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	dir := t.TempDir()
	runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "sessionDiscovered",
		"SESSION_DIR":      dir,
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	ag := lookupShimAgent(t, state, "ses_a")
	if ag.CWD != dir {
		t.Errorf("session cwd = %q, want its own directory %q", ag.CWD, dir)
	}
}

func TestOpenCodeSessionMoveUpdatesDirectoryAndKeepsQueue(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	first, second := t.TempDir(), t.TempDir()
	got := runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "sessionMoved",
		"SESSION_DIR":      first,
		"SESSION_DIR2":     second,
		"SESSION_MODEL":    "model-x",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	ag := lookupShimAgent(t, state, "ses_a")
	if ag.CWD != second || ag.Name != store.DeriveName(second) {
		t.Errorf("moved session = cwd %q name %q, want %q / %q", ag.CWD, ag.Name, second, store.DeriveName(second))
	}
	if ag.State != store.AgentBusy {
		t.Errorf("state after move = %q, want busy kept", ag.State)
	}
	if ag.Model != "model-x" {
		t.Errorf("model after move = %q, want model-x kept", ag.Model)
	}
	prompts, _ := got["prompts"].([]any)
	if len(prompts) != 1 {
		t.Fatalf("the session received %d prompts, want the queued one once: %v", len(prompts), prompts)
	}
	if prompt, _ := prompts[0].(map[string]any); prompt["text"] != "across the move" {
		t.Errorf("prompt after move = %v, want the queued message", prompt)
	}
}

func TestOpenCodeModelFromSessionStart(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "modelStart",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	if ag := lookupShimAgent(t, state, "ses_a"); ag.Model != "model-a" {
		t.Errorf("model = %q, want the session's model id alone", ag.Model)
	}
}

func TestOpenCodeModelSwitchUpdatesAtNextHook(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "modelSwitch",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	if ag := lookupShimAgent(t, state, "ses_a"); ag.Model != "model-b" {
		t.Errorf("model after switch = %q, want the selected model", ag.Model)
	}
}

func TestOpenCodeTwoSessionsKeepTheirOwnModel(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "modelTwoSessions",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	a, b := lookupShimAgent(t, state, "ses_a"), lookupShimAgent(t, state, "ses_b")
	if a.Model != "model-a-step" {
		t.Errorf("session A model = %q, want its stepped model", a.Model)
	}
	if b.Model != "model-b" {
		t.Errorf("session B model = %q, want its own model", b.Model)
	}
}

func TestOpenCodeModelFallsBackToSessionGet(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "modelFallback",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	if ag := lookupShimAgent(t, state, "ses_a"); ag.Model != "model-get" {
		t.Errorf("model from session.get = %q, want the response's model id", ag.Model)
	}
}

func TestOpenCodeEventModelWinsOverSessionGet(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "modelEventWins",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	if ag := lookupShimAgent(t, state, "ses_a"); ag.Model != "model-event" {
		t.Errorf("model = %q, want the model the event reported, not session.get's", ag.Model)
	}
}

func TestOpenCodeForgetsDeletedSessionModel(t *testing.T) {
	requireNode(t)
	log := filepath.Join(t.TempDir(), "args.log")
	runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO": "modelDeleted",
		"ARGS_LOG": log,
	}, 15*time.Second)
	lines := loggedHookLines(t, log, "opencode", "session-start")
	if len(lines) != 2 {
		t.Fatalf("session-start called %d times, want 2: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "--model model-a") {
		t.Errorf("first start args = %q, want the session's model", lines[0])
	}
	if strings.Contains(lines[1], "--model") {
		t.Errorf("restarted session args = %q, want no model after the session was deleted", lines[1])
	}
}

func TestOpenCodeRefusalKeepsHandedOverMessagesInOrder(t *testing.T) {
	got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":      "refusedKeepsHandedOver",
		"FAKE_RECADO":   "pending",
		"PENDING_EVENT": "turn-end",
		"PENDING":       `{"pushed":[],"pending":[{"id":"ID-H1","text":"H one"},{"id":"ID-H2","text":"H two"}]}`,
	}, 30*time.Second)
	if reply, _ := got["first"].(string); !strings.Contains(reply, `"ok":false`) {
		t.Errorf("the refused push reply = %v, want a refusal", got["first"])
	}
	if got["second"] != `{"ok":true}` {
		t.Errorf("the other session's reply = %v, want an acceptance", got["second"])
	}
	prompts, _ := got["prompts"].([]any)
	var handedOver []string
	for _, p := range prompts {
		m, _ := p.(map[string]any)
		if m["sessionID"] == "ses_a" {
			handedOver = append(handedOver, m["text"].(string))
		}
	}
	if len(handedOver) != 2 || handedOver[0] != "H one" || handedOver[1] != "H two" {
		t.Errorf("the refused session received %q, want the handed-over messages in order", handedOver)
	}
}

func TestOpenCodeHandedOverMessageSurvivesDeletedSession(t *testing.T) {
	got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":      "handedOverAfterDelete",
		"FAKE_RECADO":   "pending",
		"PENDING_EVENT": "turn-end",
		"PENDING":       `{"pushed":[],"pending":[{"id":"ID-H","text":"after delete"}]}`,
	}, 30*time.Second)
	if got["b"] != `{"ok":true}` {
		t.Errorf("the other session's reply = %v, want an acceptance", got["b"])
	}
	prompts, _ := got["prompts"].([]any)
	aTexts := map[string][]string{}
	for _, p := range prompts {
		m, _ := p.(map[string]any)
		session, _ := m["sessionID"].(string)
		text, _ := m["text"].(string)
		aTexts[session] = append(aTexts[session], text)
	}
	if len(aTexts["ses_a"]) != 1 || aTexts["ses_a"][0] != "after delete" {
		t.Errorf("ses_a received %q, want the handed-over message after it registered again", aTexts["ses_a"])
	}
	if len(aTexts["ses_b"]) != 1 || aTexts["ses_b"][0] != "for B" {
		t.Errorf("ses_b received %q, want its message while ses_a was gone", aTexts["ses_b"])
	}
}

func TestOpenCodeRetriesHandedOverMessageAfterRecreationDuringPrompt(t *testing.T) {
	got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":      "recreatedWhileInFlight",
		"FAKE_RECADO":   "pending",
		"PENDING_EVENT": "turn-end",
		"PENDING":       `{"pushed":[],"pending":[{"id":"ID-H","text":"after delete"}]}`,
	}, 30*time.Second)
	if got["attempts"] != 2.0 {
		t.Errorf("prompt attempts = %v, want the refused one and one retry", got["attempts"])
	}
	prompts, _ := got["prompts"].([]any)
	if len(prompts) != 1 {
		t.Fatalf("the session received %d prompts, want the handed-over message once: %v", len(prompts), prompts)
	}
	if p, _ := prompts[0].(map[string]any); p["sessionID"] != "ses_a" || p["text"] != "after delete" {
		t.Errorf("the session was given %v, want its handed-over message", prompts[0])
	}
}

func TestOpenCodeRetriesARefusedHandedOverMessageOncePerEvent(t *testing.T) {
	got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":      "refusedAfterEventsDuringPrompt",
		"FAKE_RECADO":   "pending",
		"PENDING_EVENT": "session-start",
		"PENDING":       `{"pushed":[],"pending":[{"id":"ID-H","text":"always refused"}]}`,
	}, 30*time.Second)
	if got["attempts"] != 3.0 {
		t.Errorf("prompt attempts = %v, want the refused one and one retry per event", got["attempts"])
	}
}

func TestOpenCodeDeletesRetryCreditWithTheSession(t *testing.T) {
	got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":      "deletedDuringRefusedPrompt",
		"FAKE_RECADO":   "pending",
		"PENDING_EVENT": "turn-end",
		"PENDING":       `{"pushed":[],"pending":[{"id":"ID-H","text":"after delete"}]}`,
	}, 30*time.Second)
	if got["afterDelete"] != 1.0 {
		t.Errorf("attempts after delete = %v, want 1", got["afterDelete"])
	}
	if got["afterRecreate"] != 2.0 {
		t.Errorf("attempts after recreate = %v, want 2: one refused try and no credit from the deleted session", got["afterRecreate"])
	}
}

func TestOpenCodeSessionWithMissingDirectoryStillRegisters(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	missing := filepath.Join(root, "gone")
	runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "sessionDirectory",
		"SESSION_DIR":      missing,
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	if ag := lookupShimAgent(t, state, "ses_a"); ag.CWD == missing {
		t.Errorf("session cwd = %q, want the missing directory not recorded", ag.CWD)
	}
}

func TestOpenCodeSessionWithUnknownDirectoryStillRegisters(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":          "sessionDirectoryUnknown",
		"SESSION_GET_FAILS": "1",
		"RECADO_STATE_DIR":  state,
		"PATH":              bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	lookupShimAgent(t, state, "ses_a")
}

func TestOpenCodeSessionWhoseLookupHangsStillRegisters(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	dir := t.TempDir()
	runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "sessionLookupHangs",
		"SESSION_DIR":      dir,
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 30*time.Second)
	hang := lookupShimAgent(t, state, "ses_hang")
	failed := lookupShimAgent(t, state, "ses_fail")
	if hang.CWD != failed.CWD || hang.Name != failed.Name {
		t.Errorf("hung lookup registered as cwd %q name %q, want the failed lookup's %q / %q", hang.CWD, hang.Name, failed.CWD, failed.Name)
	}
	if ag := lookupShimAgent(t, state, "ses_other"); ag.CWD != dir {
		t.Errorf("session after the hung lookup has cwd %q, want %q", ag.CWD, dir)
	}
}

func lookupShimAgent(t *testing.T, state, id string) store.Agent {
	t.Helper()
	st, err := store.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	ag, err := st.Lookup(id)
	if err != nil {
		t.Fatalf("lookup %s: %v", id, err)
	}
	return ag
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

func TestOpenCodeLaunchedSessionRecordsCreator(t *testing.T) {
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	state := filepath.Join(root, "state")
	got := runShimIn(t, root, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":         "lifecycle",
		"RECADO_ADDR":      "recado://local/worker",
		"RECADO_MANAGER":   "recado://local/manager",
		"RECADO_STATE_DIR": state,
		"PATH":             bin + ":/usr/bin:/bin",
	}, 15*time.Second)
	if failures, _ := got["failures"].([]any); len(failures) != 0 {
		t.Errorf("the lifecycle logged failures: %v", failures)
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
	if launched.Model != "" {
		t.Errorf("model = %q, want none: OpenCode reports no model", launched.Model)
	}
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
