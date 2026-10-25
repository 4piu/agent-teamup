import { spawn, type ChildProcessWithoutNullStreams } from "node:child_process"
import { once } from "node:events"
import type { PluginAPI, PluginThread } from "@ampcode/plugin"

export const description = "Connects exact root Amp threads to the project-local Teamup room."

const teamupExecutable = "__TEAMUP_EXECUTABLE__"
const expectedTeamupRoomID = "__TEAMUP_ROOM_ID__"
const maximumInput = 1 << 20
const threadIDPattern = /^T-[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/

type Frame = {
	kind: string
	id?: number
	method?: string
	input?: unknown
	result?: unknown
	error?: string
	input_id?: string
	text?: string
	outcome?: "succeeded" | "failed" | "outcome_unknown"
	code?: string
	summary?: string
	member_id?: string
	native_subject?: string
	child_generation?: number
	pinned_member?: { member_id: string; authority_epoch: number }
	fresh_join?: boolean
}

type MembershipOwner = { generation: number; pin?: { member_id: string; authority_epoch: number } }

type Pending = { resolve: (value: unknown) => void; reject: (error: Error) => void }

class TeamupConnection {
	private readonly thread: PluginThread
	private readonly child: ChildProcessWithoutNullStreams
	private readonly pending = new Map<number, Pending>()
	private readonly inputs = new Map<string, { text: string; method: string; receipt: Promise<Frame> }>()
	private nextID = 0
	private buffer = Buffer.alloc(0)
	private stderr = ""
	private readySeen = false
	private readyResolve!: (frame: Frame) => void
	private readyReject!: (error: Error) => void
	private readonly ready: Promise<Frame>
	private closed = false
	private readonly generation: number
	private readonly membership: MembershipOwner

	constructor(thread: PluginThread, membership: MembershipOwner) {
		this.thread = thread
		this.membership = membership
		this.generation = ++membership.generation
		this.ready = new Promise<Frame>((resolve, reject) => {
			this.readyResolve = resolve
			this.readyReject = reject
		})
		this.child = spawn(teamupExecutable, ["connector", "amp", "hold", "--thread-id", thread.id, "--expected-room-id", expectedTeamupRoomID], {
			cwd: process.cwd(), env: process.env, stdio: ["pipe", "pipe", "pipe"], shell: false,
		})
		this.child.stdout.on("data", (chunk: Buffer) => this.consume(chunk))
		this.child.stderr.on("data", (chunk: Buffer) => { this.stderr = (this.stderr + chunk.toString("utf8")).replace(/[\u0000-\u001f\u007f]+/g, " ").trim().slice(0, 512) })
		this.child.once("error", (error) => this.fail(error))
		this.child.once("exit", (code, signal) => this.fail(new Error(this.stderr.includes("connector belongs to Teamup room") ? this.stderr : `Teamup connector stopped (${code ?? signal ?? "unknown"})`)))
		this.write({ kind: "hello", native_subject: thread.id, child_generation: this.generation, pinned_member: membership.pin })
	}

	get isClosed(): boolean { return this.closed }

	async start(): Promise<void> {
		const timer = setTimeout(() => this.readyReject(new Error("Teamup connector readiness timed out")), 10_000)
		try {
			const frame = await this.ready
			// Ready means the private stream works; a member exists only after join.
			if (frame.native_subject !== this.thread.id || (frame.member_id !== undefined && typeof frame.member_id !== "string")) {
				throw new Error("Teamup connector returned mismatched Amp identity evidence")
			}
			this.write({ kind: "delivery_enable" })
		} finally {
			clearTimeout(timer)
		}
	}

	async invoke(method: string, input: unknown): Promise<unknown> {
		if (this.closed) throw new Error("Teamup connector is not connected")
		const encoded = Buffer.from(JSON.stringify(input))
		if (encoded.length === 0 || encoded.length > maximumInput) throw new Error("Teamup tool input exceeds 1 MiB")
		const id = ++this.nextID
		const result = new Promise<unknown>((resolve, reject) => this.pending.set(id, { resolve, reject }))
		try {
			this.write({ kind: "tool_request", id, method, input })
			return await result
		} finally {
			this.pending.delete(id)
		}
	}

	async close(): Promise<void> {
		if (this.closed) return
		this.closed = true
		this.child.stdin.end()
		const timer = setTimeout(() => this.child.kill("SIGKILL"), 2_000)
		try {
			if (this.child.exitCode === null && this.child.signalCode === null) await once(this.child, "exit")
		} finally {
			clearTimeout(timer)
		}
	}

	private consume(chunk: Buffer): void {
		if (this.closed) return
		this.buffer = Buffer.concat([this.buffer, chunk])
		for (;;) {
			const newline = this.buffer.indexOf(0x0a)
			if (newline < 0) return
			const line = this.buffer.subarray(0, newline)
			this.buffer = this.buffer.subarray(newline + 1)
			if (line.length === 0) return this.fail(new Error("Teamup connector returned an empty frame"))
			let frame: Frame
			try { frame = JSON.parse(line.toString("utf8")) as Frame }
			catch { return this.fail(new Error("Teamup connector returned invalid JSON")) }
			this.handle(frame)
		}
	}

	private handle(frame: Frame): void {
		if (frame.kind === "membership") {
			if (this.membership.generation !== this.generation) return
			const pin = frame.pinned_member
			if (frame.child_generation !== this.generation || !pin || typeof pin.member_id !== "string" ||
				!/^mem_[0123456789abcdefghjkmnpqrstvwxyz]{25}[048cgmrw]$/.test(pin.member_id) ||
				!Number.isSafeInteger(pin.authority_epoch) || pin.authority_epoch < 1 ||
				(frame.fresh_join !== undefined && typeof frame.fresh_join !== "boolean")) return this.fail(new Error("Invalid Teamup membership evidence"))
			const old = this.membership.pin
			if (old && (old.member_id !== pin.member_id || old.authority_epoch !== pin.authority_epoch) && frame.fresh_join !== true) return this.fail(new Error("Teamup membership changed without a fresh explicit join"))
			this.membership.pin = { ...pin }
			return
		}
		if (frame.kind === "ready") {
			if (this.readySeen) return this.fail(new Error("Teamup connector returned duplicate readiness"))
			this.readySeen = true
			this.readyResolve(frame)
			return
		}
		if (frame.kind === "tool_response" && Number.isSafeInteger(frame.id) && (frame.id ?? 0) > 0) {
			const pending = this.pending.get(frame.id!)
			if (!pending) return this.fail(new Error("Teamup connector returned an unknown tool response"))
			const hasError = typeof frame.error === "string" && frame.error.length > 0
			const hasResult = Object.prototype.hasOwnProperty.call(frame, "result")
			if (hasError === hasResult) return this.fail(new Error("Teamup connector returned a malformed tool response"))
			if (hasError) pending.reject(new Error(frame.error))
			else pending.resolve(frame.result)
			return
		}
		if (frame.kind === "delivery_request") {
			void this.deliver(frame)
			return
		}
		this.fail(new Error("Teamup connector returned an unexpected frame"))
	}

	private async deliver(frame: Frame): Promise<void> {
		if (!Number.isSafeInteger(frame.id) || (frame.id ?? 0) <= 0 || typeof frame.input_id !== "string" || typeof frame.text !== "string" || frame.text.length === 0) {
			return this.fail(new Error("Teamup connector returned an invalid delivery request"))
		}
		const steer = frame.method === "amp/steer-queued" ? true : frame.method === "amp/append-message" ? false : undefined
		if (steer === undefined) return this.fail(new Error("Teamup connector selected an unsupported Amp delivery method"))
		let input = this.inputs.get(frame.input_id)
		if (input && (input.text !== frame.text || input.method !== frame.method)) {
			return this.fail(new Error("Teamup reused a native input with different content or route"))
		}
		if (!input) {
			const receipt = Promise.resolve().then(async (): Promise<Frame> => {
				try {
				await this.thread.appendUserMessage({ type: "user-message", content: frame.text! }, { steer });
					return { kind: "delivery_response", outcome: "succeeded", code: "native_message_queued" }
				} catch (error) {
					const summary = error instanceof Error && error.message ? error.message.slice(0, 512) : "Amp native message acceptance could not be confirmed."
					return { kind: "delivery_response", outcome: "outcome_unknown", code: "native_message_result_unknown", summary }
				}
			})
			input = { text: frame.text, method: frame.method!, receipt }
			this.inputs.set(frame.input_id, input)
		}
		const receipt = await input.receipt
		this.write({ ...receipt, id: frame.id, input_id: frame.input_id })
	}

	private write(frame: Frame): void {
		if (this.closed) throw new Error("Teamup connector is closed")
		this.child.stdin.write(`${JSON.stringify(frame)}\n`)
	}

	private fail(error: Error): void {
		if (this.closed) return
		this.closed = true
		this.readyReject(error)
		for (const pending of this.pending.values()) pending.reject(error)
		this.pending.clear()
		this.child.kill("SIGKILL")
	}
}

const integer = { type: "integer", minimum: 0 }
const page = { after_sequence: integer, at_or_before_sequence: integer, limit: { type: "integer", minimum: 1, maximum: 100 } }
const sendFields = {
	idempotency_key: { type: "string" }, channel_id: { type: "string" },
	recipient_member_ids: { type: "array", minItems: 1, items: { type: "string" } }, text: { type: "string" },
	format: { type: "string", enum: ["text/plain", "text/markdown"] }, priority: { type: "string" },
	reply_to_message_id: { type: "string" },
	reply_by: { type: ["string", "null"] }, reply_within_ms: { type: ["integer", "null"], minimum: 1 },
}

export default function teamup(amp: PluginAPI) {
	const connections = new Map<string, Promise<TeamupConnection>>()
	const memberships = new Map<string, MembershipOwner>()

	const ensure = async (thread: PluginThread): Promise<TeamupConnection> => {
		if (!threadIDPattern.test(thread.id) || await thread.parentThreadID() !== null) throw new Error("Teamup tools are available only to exact root Amp threads")
		let current = connections.get(thread.id)
		if (current && (await current).isClosed) {
			if (connections.get(thread.id) === current) connections.delete(thread.id)
			return ensure(thread)
		}
		if (!current) {
			let membership = memberships.get(thread.id)
			if (!membership) { membership = { generation: 0 }; memberships.set(thread.id, membership) }
			current = (async () => {
				const connection = new TeamupConnection(thread, membership!)
				try { await connection.start(); return connection }
				catch (error) { await connection.close(); throw error }
			})()
			connections.set(thread.id, current)
			void current.catch(() => connections.delete(thread.id))
		}
		return await current
	}

	const register = (name: string, description: string, properties: Record<string, object>, required: string[] = []) => {
		amp.registerTool({
			name: `teamup_${name}`, title: `Teamup ${name}`, description,
			inputSchema: { type: "object", properties, required, additionalProperties: false },
			async execute(input, ctx) {
				const connection = await ensure(ctx.thread)
				const result = await connection.invoke(name, input)
				// Rendered mailbox text arrives as a string and is shown verbatim.
				return typeof result === "string" ? result : JSON.stringify(result)
			},
		})
	}

	register("join", "Join this exact root Amp thread to the Teamup room deliberately, once. Use a new idempotency_key, and reuse it only to retry the same join. session_id is optional and must equal this thread's ID.", { idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" }, session_id: { type: ["string", "null"] } }, ["idempotency_key"])
	register("status", "Report this thread's Teamup identity and context. An unjoined thread is told to join.", {})
	register("read_instructions", "Read whole room instructions with room:true (exclusive with channel fields), or assigned channel instructions. Follow after_channel_id for channel pages. Instructions are never truncated.", { room: { type: "boolean" }, channel_id: { type: "string" }, revision: integer, after_channel_id: { type: "string" } })
	register("room_snapshot", "Read current Teamup members, channels, instructions, presence, and inbox cursor. A member's presence says whether it is connected; its activity is the last observed state, with observed_at when that was observed (not how long it has lasted) and historical marking an earlier session's observation; unknown without observed_at means nothing was reported yet. runtime summarizes an agent's model, context use, limit windows, branch, running subagents, compaction and title, each with its own observed_at and historical.", {})
	register("history", "Read bounded Teamup room history. Reading history never acknowledges an inbox entry.", { ...page, channel_id: { type: "string" }, sender_member_id: { type: "string" }, recipient_member_id: { type: "string" }, reply_to_message_id: { type: "string" } })
	register("inbox", "Read this member's unread messages and private notices, oldest first. Follow after_sequence for entries withheld by the result budget; optional channel_id excludes notices. Reading never acknowledges. An item with complete:true already contains its whole body: skip message for it and use message only for incomplete items. After replying or taking the action that handles one or more items, batch-acknowledge exactly those handled IDs in the same model response. Never acknowledge unhandled work.", { after_sequence: integer, channel_id: { type: "string" }, limit: { type: "integer", minimum: 1, maximum: 100 } })
	register("message", "Read one full message or this member's private notice by ID, with current read state. Whole content is returned even above a later-lowered result budget, marked oversized. Reading never acknowledges.", { id: { type: "string" } }, ["id"])
	register("send", "Send text to explicit Teamup recipients. Returns when the server durably admits it, not when recipients read or act. Offline and paused recipients keep unread entries. Priority defaults to normal; urgent requests a separate best-effort wake-up, while low waits for another wake/read or its due reminder. Reuse the exact idempotency_key and content after an uncertain response. Success is silent; only a definite closing produces a private notice.", sendFields, ["idempotency_key", "channel_id", "recipient_member_ids", "text"])
	register("acknowledge", "Batch-acknowledge message or private-notice IDs after handling them, in the same model response as the reply or action that handled them. Never acknowledge unhandled work, a page cursor, skipped entry or sequence range. Reading never acknowledges. Repeating IDs preserves the first acknowledgment; closed and not_found are explicit outcomes, not acknowledgments.", { ids: { type: "array", minItems: 1, maxItems: 100, items: { type: "string" } } }, ["ids"])
	register("leave", "Permanently leave Teamup as this membership. Lost responses are unconfirmed.", { idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" } }, ["idempotency_key"])

	// Starting the connector never fails the session; tools report problems.
	amp.on("session.start", async (_event, ctx) => { try { await ensure(ctx.thread) } catch {} })
	amp.onDispose(async () => { await Promise.allSettled([...connections.values()].map(async (value) => (await value).close())) })
}
