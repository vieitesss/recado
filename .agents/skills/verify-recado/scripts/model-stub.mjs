// A local OpenAI-compatible model for the real Pi, so turns cost nothing.
//   user message "run: CMD"  -> one bash tool call running CMD, then a closing text
//   anything else            -> the text "stub-saw: <first line>"
// Every request's last message is appended to the log given as argv[3].
import http from "node:http";
import fs from "node:fs";

const [, , portFile, logFile] = process.argv;
const textOf = (c) => (typeof c === "string" ? c : (c ?? []).map((p) => p.text ?? "").join(""));

http.createServer((req, res) => {
	let body = "";
	req.on("data", (d) => (body += d));
	req.on("end", () => {
		let messages, model;
		try {
			({ messages, model } = JSON.parse(body));
		} catch {}
		if (!Array.isArray(messages)) return res.writeHead(404).end();
		if (model !== "stub") {
			fs.appendFileSync(logFile, JSON.stringify({ refused: model }) + "\n");
			return res.writeHead(400).end(`verify: only the model stub exists, not ${model}`);
		}
		const last = messages.at(-1);
		const text = textOf(last.content);
		fs.appendFileSync(logFile, JSON.stringify({ role: last.role, text }) + "\n");
		const run = last.role === "user" && text.match(/^run: ([\s\S]+)$/);
		const delta = run
			? { role: "assistant", tool_calls: [{ index: 0, id: `call_${Date.now()}`, type: "function",
				function: { name: "bash", arguments: JSON.stringify({ command: run[1] }) } }] }
			: { role: "assistant", content: `stub-saw: ${text.split("\n")[0]}` };
		const chunk = (d, finish) => "data: " + JSON.stringify({ id: "stub", object: "chat.completion.chunk",
			created: 0, model: "stub", choices: [{ index: 0, delta: d, finish_reason: finish }] }) + "\n\n";
		res.writeHead(200, { "content-type": "text/event-stream" });
		res.end(chunk(delta, null) + chunk({}, run ? "tool_calls" : "stop") + "data: [DONE]\n\n");
	});
}).listen(0, "127.0.0.1", function () {
	fs.writeFileSync(portFile, String(this.address().port));
});
