package harness

import (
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
