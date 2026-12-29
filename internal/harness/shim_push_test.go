package harness

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// dialJS is what both shim runners use to speak to a shim's socket.
const dialJS = `
const settle = () => new Promise((resolve) => setTimeout(resolve, 100));
const frameLine = (frame) => JSON.stringify(frame) + "\n";

// dial writes each part to the shim's socket on its own, so the shim reads
// them as separate chunks. reply resolves with what the shim answered.
function dial(sockPath, ...parts) {
	let sock;
	const reply = new Promise((resolve) => {
		sock = net.createConnection(sockPath, async () => {
			for (let i = 0; i < parts.length; i++) {
				if (i > 0) await settle();
				sock.write(parts[i]);
			}
		});
		let buf = "";
		sock.setTimeout(4000, () => sock.destroy());
		sock.on("data", (chunk) => { buf += chunk; });
		sock.on("close", () => resolve(buf.trim()));
	});
	return { reply, hangUp: () => sock.destroy() };
}

// Characters of 1, 2, 3 and 4 bytes, ten bytes together: a read size that is a
// power of two cannot keep landing between characters.
const longText = "aé€𝄞".repeat(16000);

// splitInsideEuro cuts a frame between the bytes of its "€".
function splitInsideEuro(frame) {
	const bytes = Buffer.from(frameLine(frame));
	const cut = bytes.indexOf("€") + 1;
	return [bytes.subarray(0, cut), bytes.subarray(cut)];
}
`

// shimUnderTest is one shim with the runner that stands in for its harness.
type shimUnderTest struct {
	name, file, runner string
	body               []byte
}

func shimsUnderTest() []shimUnderTest {
	return []shimUnderTest{
		{name: "pi", file: "recado.ts", runner: piRunner, body: Extension()},
		{name: "opencode", file: "recado-plugin.js", runner: openCodeRunner, body: Plugin()},
	}
}

func TestShimsKeepTextSplitAcrossSocketReadsIntact(t *testing.T) {
	for _, shim := range shimsUnderTest() {
		t.Run(shim.name, func(t *testing.T) {
			got := runShim(t, shim.file, shim.body, shim.runner, map[string]string{"SCENARIO": "unicode"}, 30*time.Second)
			if got["split"] != "split € here" {
				t.Errorf("a character split between two writes arrived as %q", got["split"])
			}
			if got["long"] != true {
				t.Error("a long non-ASCII message did not arrive identical")
			}
		})
	}
}

// runShimWithRecado runs a scenario against the real recado binary, on state of
// its own.
func runShimWithRecado(t *testing.T, shim shimUnderTest, scenario string, extraEnv ...string) map[string]any {
	t.Helper()
	requireNode(t)
	root := shimRoot(t)
	bin, _ := realRecado(t, root)
	env := map[string]string{
		"SCENARIO":        scenario,
		"XDG_CONFIG_HOME": filepath.Join(root, "config"),
		"PATH":            bin + ":/usr/bin:/bin",
	}
	for _, pair := range extraEnv {
		name, value, _ := strings.Cut(pair, "=")
		env[name] = value
	}
	return runShimIn(t, root, shim.file, shim.body, shim.runner, env, 30*time.Second)
}

// assertDeliveredOnce wants a push recado gave up on to reach the session once,
// and recado to end with the message handed over.
func assertDeliveredOnce(t *testing.T, got map[string]any, turns int) {
	t.Helper()
	if got["pushed"] != false {
		t.Fatalf("the first push = %v, want recado to have stopped waiting for it", got["pushed"])
	}
	if turns != 1 {
		t.Errorf("the session received %d turns, want the message once", turns)
	}
	if status, _ := got["status"].(string); !strings.HasSuffix(status, " queued") {
		t.Errorf("recado status = %q, want the message handed over", status)
	}
}

func TestOpenCodeDeliversOnceAPushThatTimedOut(t *testing.T) {
	for name, scenario := range map[string]string{
		"waiting in the queue":      "lateQueued",
		"with its prompt under way": "lateSubmitting",
	} {
		t.Run(name, func(t *testing.T) {
			got := runShimWithRecado(t, shimsUnderTest()[1], scenario)
			turns, _ := got["b"].(float64)
			assertDeliveredOnce(t, got, int(turns))
		})
	}
}

// Pi submits a push as it reads it, so a push can only time out before the
// shim has read the frame.
func TestPiDeliversOnceAPushThatTimedOut(t *testing.T) {
	got := runShimWithRecado(t, shimsUnderTest()[0], "lateStalled")
	sends, _ := got["sends"].([]any)
	assertDeliveredOnce(t, got, len(sends))
}

func TestShimsDeliverOnceARepeatFromThePendingList(t *testing.T) {
	env := func(scenario, id, hold string) map[string]string {
		return map[string]string{
			"SCENARIO":      scenario,
			"HOLD":          hold,
			"FAKE_RECADO":   "pending",
			"PENDING_EVENT": "turn-end",
			"PENDING":       `{"pushed":[],"pending":[{"id":"` + id + `","text":"the same message"}]}`,
		}
	}
	for _, hold := range []string{"waiting", "submitting"} {
		t.Run("opencode "+hold, func(t *testing.T) {
			got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, env("latePending", "ID-B", hold), 30*time.Second)
			if got["b"] != 1.0 {
				t.Errorf("the session received %v turns, want the message once", got["b"])
			}
		})
	}
	t.Run("pi", func(t *testing.T) {
		got := runShim(t, "recado.ts", Extension(), piRunner, env("latePending", "ID-1", ""), 30*time.Second)
		if sends, _ := got["sends"].([]any); len(sends) != 1 {
			t.Errorf("the session received %v, want the message once", sends)
		}
	})
}

// A recado older than the shim lists messages without an id, so nothing says
// two of them are the same one.
func TestShimsNeverMergeMessagesWithoutAnID(t *testing.T) {
	// Each runner's scenario that only starts a session, and where it reports
	// the turns.
	scenarios := map[string]struct{ name, turns string }{
		"pi":       {name: "stored", turns: "sends"},
		"opencode": {name: "backlog", turns: "prompts"},
	}
	for _, shim := range shimsUnderTest() {
		t.Run(shim.name, func(t *testing.T) {
			c := scenarios[shim.name]
			got := runShim(t, shim.file, shim.body, shim.runner, map[string]string{
				"SCENARIO":      c.name,
				"FAKE_RECADO":   "pending",
				"PENDING_EVENT": "session-start",
				"PENDING":       `{"pushed":[],"pending":[{"text":"first"},{"text":"second"}]}`,
			}, 30*time.Second)
			var texts []string
			turns, _ := got[c.turns].([]any)
			for _, turn := range turns {
				fields, _ := turn.(map[string]any)
				text, _ := fields["text"].(string)
				texts = append(texts, text)
			}
			if want := []string{"first", "second"}; !slices.Equal(texts, want) {
				t.Errorf("the session received %q, want %q", texts, want)
			}
		})
	}
}

func TestShimsDeliverARefusedMessageOnALaterAttempt(t *testing.T) {
	for _, hold := range []string{"waiting", "submitting"} {
		t.Run("opencode "+hold, func(t *testing.T) {
			got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner,
				map[string]string{"SCENARIO": "refusedRepeat", "HOLD": hold}, 30*time.Second)
			replies, _ := got["replies"].([]any)
			for _, reply := range replies {
				if text, _ := reply.(string); !strings.Contains(text, `"ok":false`) {
					t.Errorf("the answers to a refused message and its repeat = %v, want two refusals", replies)
				}
			}
			if got["later"] != `{"ok":true}` || got["b"] != 1.0 {
				t.Errorf("the later attempt = %v after %v turns, want it delivered once", got["later"], got["b"])
			}
		})
	}
	t.Run("pi", func(t *testing.T) {
		got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{"SCENARIO": "refusedRetry"}, 30*time.Second)
		if refused, _ := got["refused"].(string); !strings.Contains(refused, `"ok":false`) {
			t.Errorf("the answer during compaction = %v, want a refusal", got["refused"])
		}
		if sends, _ := got["sends"].([]any); got["later"] != `{"ok":true}` || len(sends) != 1 {
			t.Errorf("the later attempt = %v with %v, want it delivered once", got["later"], sends)
		}
	})
}

func TestShimsGiveARepeatTheFirstCopysOutcome(t *testing.T) {
	for _, hold := range []string{"waiting", "submitting"} {
		t.Run("opencode "+hold, func(t *testing.T) {
			got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner,
				map[string]string{"SCENARIO": "repeat", "HOLD": hold}, 30*time.Second)
			if got["first"] != `{"ok":true}` || got["second"] != `{"ok":true}` || got["b"] != 1.0 {
				t.Errorf("answers = %v and %v with %v turns, want both accepted and one turn", got["first"], got["second"], got["b"])
			}
		})
	}
	// What waits in Pi is a message the hook handed over while Pi could not
	// take it.
	t.Run("pi waiting", func(t *testing.T) {
		got := runShim(t, "recado.ts", Extension(), piRunner, map[string]string{
			"SCENARIO":      "repeatWaiting",
			"FAKE_RECADO":   "pending",
			"PENDING_EVENT": "session-start",
			"PENDING":       `{"pushed":[],"pending":[{"id":"ID-1","text":"for Pi"}]}`,
		}, 30*time.Second)
		if refused, _ := got["refused"].(string); !strings.Contains(refused, `"ok":false`) {
			t.Errorf("the answer while Pi could not take it = %v, want a refusal", got["refused"])
		}
		if sends, _ := got["sends"].([]any); got["later"] != `{"ok":true}` || len(sends) != 1 {
			t.Errorf("the later attempt = %v with %v, want the message once", got["later"], sends)
		}
	})
}

func TestOpenCodeDeliversAQueuedMessageWhoseSenderIsGone(t *testing.T) {
	got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{"SCENARIO": "senderGone"}, 30*time.Second)
	if got["b"] != 1.0 {
		t.Errorf("the session received %v turns, want the message once", got["b"])
	}
}

// recado counts a message in a pending list as handed over and will not push it
// again, so a refusal must not drop the queued copy.
func TestOpenCodeKeepsARefusedMessageThePendingListTookOver(t *testing.T) {
	got := runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO":      "refusedHandedOver",
		"FAKE_RECADO":   "pending",
		"PENDING_EVENT": "turn-end",
		"PENDING":       `{"pushed":[],"pending":[{"id":"ID-B","text":"for B"}]}`,
	}, 30*time.Second)
	if got["b"] != 1.0 {
		t.Errorf("the session received %v turns, want the message once", got["b"])
	}
}
