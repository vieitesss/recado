import { execFile } from "node:child_process"
import * as fs from "node:fs"
import * as net from "node:net"
import * as os from "node:os"
import * as path from "node:path"

const hookTimeout = 10_000
const sessionLookupTimeout = 1_000
const rememberedIDs = 1_000

function stateDir() {
	if (process.env.RECADO_STATE_DIR) return process.env.RECADO_STATE_DIR
	const base = process.env.XDG_STATE_HOME || path.join(os.homedir(), ".local", "state")
	return path.join(base, "recado")
}

// ownedDir creates a directory recado owns and keeps it at 0700: Node ignores
// the mode of a directory that already exists, so the mode is set again after
// the mkdir.
function ownedDir(dir) {
	fs.mkdirSync(dir, { recursive: true, mode: 0o700 })
	fs.chmodSync(dir, 0o700)
}

function deriveID(sessionID) {
	const id = sessionID.toLowerCase().replace(/[^a-z0-9._-]+/g, "-").replace(/^[^a-z0-9]+/, "")
	return id || `opencode-${process.pid}`
}

function modelID(model) {
	const id = typeof model === "string" ? model : model?.id
	return typeof id === "string" ? id.trim() : ""
}

// RECADO_ADDR alone is a launcher naming this process. Beside RECADO_HARNESS,
// even "opencode", it was exported by the parent session that spawned it.
function launcherID() {
	if (process.env.RECADO_HARNESS) return ""
	const raw = process.env.RECADO_ADDR
	if (!raw) return ""
	const id = raw.slice(raw.lastIndexOf("/") + 1)
	return /^[a-z0-9][a-z0-9._-]*$/.test(id) ? id : ""
}

export default {
	id: "recado",
	async setup(ctx) {
		const sessions = new Map()
		const owners = new Map()
		const registered = new Set()
		const directories = new Map()
		const models = new Map()
		const queued = []
		const blocked = new Set()
		const retryCredits = new Map()
		const submitted = new Map()
		const openPrompts = new Map()
		const shellCalls = []
		let flushing = false
		let prompting = ""
		let sock = ""
		let server
		let stopped = false

		function agentFor(sessionID) {
			const known = owners.get(sessionID)
			if (known) return known
			const id = launcherID()
			const agent = id && !sessions.has(id) ? id : deriveID(sessionID)
			owners.set(sessionID, agent)
			sessions.set(agent, sessionID)
			return agent
		}

		function rememberModel(sessionID, model) {
			const id = modelID(model)
			if (sessionID && id) models.set(sessionID, id)
		}

		function hook(event, sessionID, endpoint, cwd, moved) {
			const args = ["hook", "opencode", event, "--json"]
			if (endpoint) args.push("--endpoint", endpoint)
			if (event === "session-start" && cwd) args.push("--cwd", cwd)
			if (event === "session-start" && moved) args.push("--moved")
			const model = models.get(sessionID)
			if (model) args.push("--model", model)
			const agent = agentFor(sessionID)
			if (agent === launcherID()) args.push("--launched")
			const env = { ...process.env, RECADO_HARNESS: "opencode", RECADO_ADDR: agent }
			// A drain can push to this plugin's own socket. The event loop must
			// remain free to acknowledge that push before the hook can exit.
			return new Promise((resolve) => {
				execFile("recado", args, { encoding: "utf8", env, timeout: hookTimeout }, (err, stdout) => {
					if (err || !stdout) return resolve(undefined)
					try {
						resolve((JSON.parse(stdout).pending ?? []).map((msg) => ({ agent, id: msg.id, text: msg.text })))
					} catch {
						resolve(undefined)
					}
				})
			})
		}

		function directoryIn(data) {
			const directory = data?.location?.directory ?? data?.session?.location?.directory ?? data?.directory
			return typeof directory === "string" ? directory : ""
		}

		async function locate(sessionID, data, refresh = false) {
			let directory = directoryIn(data) || (refresh ? "" : directories.get(sessionID)) || ""
			if (!directory) {
				let timer
				try {
					const session = await Promise.race([
						Promise.resolve().then(() => ctx.session?.get?.({ sessionID })),
						new Promise((resolve) => {
							timer = setTimeout(() => resolve(undefined), sessionLookupTimeout)
							timer.unref?.()
						}),
					])
					directory = session?.location?.directory ?? session?.data?.location?.directory ?? ""
					if (!models.has(sessionID)) rememberModel(sessionID, session?.model ?? session?.data?.model)
				} catch {
					directory = ""
				} finally {
					clearTimeout(timer)
				}
			}
			if (typeof directory === "string" && directory) directories.set(sessionID, directory)
			return typeof directory === "string" ? directory : ""
		}

		function dropShellCalls(sessionID) {
			for (let i = shellCalls.length - 1; i >= 0; i--) {
				if (shellCalls[i].sessionID === sessionID) shellCalls.splice(i, 1)
			}
		}

		// recado sends a message again when it gives up on the acknowledgement, in
		// another push or in a hook's pending list. A repeat joins the copy still
		// waiting and shares its outcome; one the session already took is only
		// acknowledged.
		function enqueue({ agent, id, text }, reply) {
			if (id && submitted.get(agent)?.has(id)) return reply?.(true)
			let msg = id ? queued.find((msg) => msg.agent === agent && msg.id === id) : undefined
			if (!msg) queued.push((msg = { agent, id, text, handedOver: false, replies: [] }))
			if (reply) msg.replies.push(reply)
			else msg.handedOver = true
		}

		function remember({ agent, id }) {
			if (!id) return
			if (!submitted.has(agent)) submitted.set(agent, new Set())
			const ids = submitted.get(agent)
			ids.add(id)
			if (ids.size > rememberedIDs) ids.delete(ids.values().next().value)
		}

		function answer(msg, ok, err) {
			for (const reply of msg.replies.splice(0)) reply(ok, err)
		}

		function unblock(sessionID) {
			blocked.delete(sessionID)
			const agent = owners.get(sessionID)
			if (agent) blocked.delete(agent)
		}

		async function flush() {
			if (flushing) return
			flushing = true
			try {
				for (;;) {
					for (let i = queued.length - 1; i >= 0; i--) {
						const msg = queued[i]
						if (msg.handedOver) continue
						const hasSession = sessions.has(msg.agent)
						if (hasSession && !blocked.has(msg.agent)) continue
						queued.splice(i, 1)
						answer(msg, false, hasSession ? "waiting behind a refused prompt" : `no OpenCode session for agent ${msg.agent}`)
						if (!hasSession) console.error(`recado: no OpenCode session for agent ${msg.agent}; returning its message`)
					}
					const index = queued.findIndex((msg) => sessions.has(msg.agent) && !blocked.has(msg.agent))
					if (index < 0) break
					const msg = queued[index]
					const sessionID = sessions.get(msg.agent)
					prompting = sessionID
					try {
						await ctx.session.prompt({ sessionID, text: msg.text, delivery: "queue" })
					} catch (err) {
						prompting = ""
						console.error(`recado: cannot prompt session ${sessionID}: ${err}`)
						blocked.add(msg.agent)
						answer(msg, false, String(err))
						let handedOver = false
						for (let i = queued.length - 1; i >= 0; i--) {
							const waiting = queued[i]
							if (waiting.agent !== msg.agent) continue
							if (waiting.handedOver) {
								handedOver = true
								continue
							}
							queued.splice(i, 1)
							if (waiting !== msg) answer(waiting, false, `waiting behind a refused prompt: ${err}`)
						}
						if (!handedOver) {
							retryCredits.delete(sessionID)
							blocked.delete(msg.agent)
						} else if ((retryCredits.get(sessionID) ?? 0) > 0) {
							const left = retryCredits.get(sessionID) - 1
							if (left > 0) retryCredits.set(sessionID, left)
							else retryCredits.delete(sessionID)
							blocked.delete(msg.agent)
						}
						continue
					}
					prompting = ""
					retryCredits.delete(sessionID)
					queued.splice(index, 1)
					remember(msg)
					answer(msg, true)
				}
			} finally {
				flushing = false
			}
		}

		async function ensure(sessionID, data) {
			if (!sessionID) return
			if (registered.has(sessionID)) {
				unblock(sessionID)
				return
			}
			const directory = await locate(sessionID, data)
			const pending = await hook("session-start", sessionID, sock, directory)
			if (pending === undefined) {
				console.error(`recado: session-start failed for ${sessionID}; is recado on PATH?`)
				return
			}
			registered.add(sessionID)
			unblock(sessionID)
			for (const msg of pending) enqueue(msg)
			void flush()
		}

		async function report(sessionID, event, data) {
			await ensure(sessionID, data)
			const pending = await hook(event, sessionID, sock)
			if (pending === undefined) {
				console.error(`recado: hook ${event} failed for ${sessionID}`)
				return
			}
			for (const msg of pending) enqueue(msg)
			unblock(sessionID)
			void flush()
		}

		async function openPrompt(sessionID, promptID, data) {
			let state = openPrompts.get(sessionID)
			if (!state) openPrompts.set(sessionID, (state = { ids: new Set(), anonymous: 0 }))
			const wasEmpty = state.ids.size + state.anonymous === 0
			if (promptID) state.ids.add(promptID)
			else state.anonymous++
			if (wasEmpty) await report(sessionID, "asking", data)
		}

		async function closePrompt(sessionID, promptID, data) {
			const state = openPrompts.get(sessionID)
			if (!state) return
			if (promptID) {
				if (!state.ids.delete(promptID)) {
					if (state.anonymous > 0) state.anonymous--
					else return
				}
			} else if (state.anonymous > 0) {
				state.anonymous--
			} else if (state.ids.size > 0) {
				state.ids.delete(state.ids.values().next().value)
			} else {
				return
			}
			if (state.ids.size + state.anonymous > 0) return
			openPrompts.delete(sessionID)
			await report(sessionID, "resumed", data)
		}

		async function move(sessionID, data) {
			const directory = await locate(sessionID, data, true)
			if (!registered.has(sessionID)) {
				await ensure(sessionID, { location: { directory } })
				return
			}
			if (!directory) return
			const pending = await hook("session-start", sessionID, sock, directory, true)
			if (pending === undefined) {
				console.error(`recado: session move failed for ${sessionID}`)
				return
			}
			for (const msg of pending) enqueue(msg)
			unblock(sessionID)
			void flush()
		}

		// The shell tool's environment carries the address the agent sends from.
		// OpenCode 2.0.1's shell create event carries neither a session id nor a
		// call id, so a shell belongs to a session only while exactly one shell
		// tool call is waiting for one. Two sessions interleaved would otherwise
		// be handed each other's address, so an ambiguous shell gets none and
		// recado reports that it cannot tell who is sending.
		try {
			await ctx.tool.hook("execute.before", (event) => {
				if (event.tool !== "bash" && event.tool !== "shell") return
				shellCalls.push({ sessionID: event.sessionID, callID: event.callID ?? event.id })
			})
			await ctx.tool.hook("execute.after", (event) => {
				const callID = event.callID ?? event.id
				const i = shellCalls.findIndex((call) => call.callID === callID)
				if (i >= 0) shellCalls.splice(i, 1)
			})
			await ctx.shell.hook("create.before", (event) => {
				let owner = ""
				if (shellCalls.length === 1) owner = shellCalls.shift().sessionID
				else if (shellCalls.length === 0 && sessions.size === 1) owner = sessions.values().next().value
				event.env.RECADO_HARNESS = "opencode"
				if (!owner) {
					delete event.env.RECADO_ADDR
					return
				}
				event.env.RECADO_ADDR = agentFor(owner)
			})
		} catch (err) {
			console.error(`recado: cannot install shell env hooks: ${err}`)
		}

		const dir = path.join(stateDir(), "run")
		try {
			ownedDir(dir)
		} catch (err) {
			console.error(`recado: cannot keep ${dir} at 0700: ${err}`)
		}
		const serial = (globalThis.__recadoOpenCodeSockets = (globalThis.__recadoOpenCodeSockets ?? 0) + 1)
		sock = path.join(dir, `opencode-${process.pid}-${serial}.sock`)
		try {
			fs.unlinkSync(sock)
		} catch {}
		server = net.createServer((conn) => {
			conn.on("error", () => {})
			conn.setEncoding("utf8")
			let buf = ""
			conn.on("data", (chunk) => {
				buf += chunk
				let nl
				while ((nl = buf.indexOf("\n")) >= 0) {
					const line = buf.slice(0, nl)
					buf = buf.slice(nl + 1)
					if (!line.trim()) continue
					let frame
					try {
						frame = JSON.parse(line)
					} catch {
						frame = undefined
					}
					if (typeof frame?.agent !== "string" || typeof frame.text !== "string") {
						conn.end(JSON.stringify({ ok: false, error: "not a recado frame" }) + "\n")
						continue
					}
					const id = typeof frame.id === "string" ? frame.id : undefined
					enqueue({ agent: frame.agent, id, text: frame.text }, (ok, err) =>
						conn.end(JSON.stringify(ok ? { ok: true } : { ok: false, error: err ?? "refused" }) + "\n"),
					)
				}
				void flush()
			})
		})
		try {
			await new Promise((resolve, reject) => {
				server.once("error", reject)
				server.listen(sock, resolve)
			})
			fs.chmodSync(sock, 0o600)
		} catch (err) {
			console.error(`recado: cannot listen on ${sock}: ${err}`)
			server = undefined
			return
		}

		const controller = new AbortController()
		void (async () => {
			try {
				for await (const event of ctx.event.subscribe({ signal: controller.signal })) {
					const data = event?.data
					const sessionID = event?.type === "form.created"
						? data?.form?.sessionID ?? data?.sessionID
						: data?.sessionID
					if (!sessionID) continue
					if (event.type === "session.created" || event.type === "session.model.selected" || event.type === "session.step.started") {
						rememberModel(sessionID, data?.model)
					}
					if (event.type !== "session.deleted" && prompting === sessionID) retryCredits.set(sessionID, (retryCredits.get(sessionID) ?? 0) + 1)
					switch (event.type) {
						case "session.created":
						case "session.inbox.enqueued":
							await ensure(sessionID, data)
							void flush()
							break
						case "session.moved":
							await move(sessionID, data)
							break
						case "session.execution.started":
							await report(sessionID, "turn-start", data)
							break
						case "permission.asked":
							await openPrompt(sessionID, data?.id, data)
							break
						case "form.created":
							await openPrompt(sessionID, data?.form?.id, data)
							break
						case "permission.replied":
							await closePrompt(sessionID, data?.requestID, data)
							break
						case "form.replied":
						case "form.cancelled":
							await closePrompt(sessionID, data?.id, data)
							break
						case "session.execution.succeeded":
						case "session.execution.failed":
						case "session.execution.interrupted":
							openPrompts.delete(sessionID)
							dropShellCalls(sessionID)
							await report(sessionID, "turn-end", data)
							break
						case "session.deleted": {
							const agent = owners.get(sessionID)
							owners.delete(sessionID)
							directories.delete(sessionID)
							models.delete(sessionID)
							if (agent) {
								sessions.delete(agent)
								submitted.delete(agent)
								blocked.delete(agent)
							}
							blocked.delete(sessionID)
							registered.delete(sessionID)
							retryCredits.delete(sessionID)
							openPrompts.delete(sessionID)
							dropShellCalls(sessionID)
							void flush()
							break
						}
					}
				}
			} catch (err) {
				if (!stopped) console.error(`recado: event stream failed: ${err}`)
			}
		})()

		return () => {
			stopped = true
			controller.abort()
			server?.close()
			server = undefined
			try {
				fs.unlinkSync(sock)
			} catch {}
		}
	},
}
