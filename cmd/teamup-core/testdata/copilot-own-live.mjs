import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { randomUUID } from "node:crypto";
import { pathToFileURL } from "node:url";

const [binary, sdkPath, core, scratch] = process.argv.slice(2);
const { CopilotClient, RuntimeConnection } = await import(pathToFileURL(sdkPath).href);
const project = process.cwd();
const report = (step, data) => console.log(JSON.stringify({ step, ...data }));

const client = new CopilotClient({
  connection: RuntimeConnection.forStdio({
    path: binary,
    args: ["--no-auto-update", "--disable-builtin-mcps", "--no-custom-instructions", "--sync-session=off", "--log-dir", scratch],
    env: process.env,
  }),
  workingDirectory: project,
});

const room = (...args) => JSON.parse(execFileSync(core, [...args, "--json"], {
  encoding: "utf8",
  timeout: 10_000,
  env: {
    ...process.env,
    HOME: scratch + "/home",
    XDG_CONFIG_HOME: scratch + "/config",
    XDG_DATA_HOME: scratch + "/data",
    XDG_STATE_HOME: scratch + "/state",
    XDG_RUNTIME_DIR: scratch + "/run",
  },
}));

function roster(wantAgent) {
  const { members } = room("members");
  const { channels } = room("channels");
  const humans = members.filter(member => member.kind === "human");
  const agents = members.filter(member => member.kind === "agent");
  const globals = channels.filter(channel => channel.global);
  assert.equal(humans.length, 1);
  assert.equal(globals.length, 1);
  assert.equal(agents.length, Number(wantAgent));
  if (wantAgent) assert.equal(agents[0].control_mode, "byoc");
  return { human: humans[0].id, agent: agents[0]?.id, global: globals[0].id };
}

function freeNamedModel(models, tokenBasedBilling) {
  report("listed models", { models: models.map(({ id, billing, policy }) =>
    ({ id, billing, policy: policy?.state })) });
  const free = models.find(({ id, billing, policy }) => {
    if (id === "auto" || !id || policy && policy.state !== "enabled") return false;
    if (!tokenBasedBilling) return billing?.multiplier === 0;
    const prices = billing?.tokenPrices;
    if (prices?.inputPrice !== 0 || prices.outputPrice !== 0) return false;
    const priceFields = Object.entries(prices).filter(([key]) => /Price/.test(key));
    return priceFields.every(([, value]) => value === 0) && !prices.longContext;
  });
  assert(free, "no model without premium-request cost is offered");
  return free.id;
}

async function quota() {
  const { quotaSnapshots } = await client.rpc.account.getQuota({});
  return Object.fromEntries(Object.entries(quotaSnapshots).map(([name, value]) => [name, {
    used: value.usedRequests,
    overage: value.overage,
    left: value.remainingPercentage,
    reset: value.resetDate,
    tokenBasedBilling: value.tokenBasedBilling,
  }]));
}

const events = [];
const usageIDs = new Set();
let usageCount = 0;
function observe(event) {
  events.push(event);
  if (event.type === "assistant.usage") {
    usageIDs.add(event.data.apiCallId ?? event.id);
    usageCount++;
    report("native inference", {
      model: event.data.model, inputTokens: event.data.inputTokens, outputTokens: event.data.outputTokens,
      cost: event.data.cost, interactionType: event.data.interactionType,
    });
  }
}

function expectTools(from, expected) {
  const phase = events.slice(from);
  const starts = phase.filter(event => event.type === "tool.execution_start");
  const completes = phase.filter(event => event.type === "tool.execution_complete");
  assert.deepEqual(starts.map(event => event.data.toolName), expected);
  for (const event of starts) {
    const result = completes.find(result => result.data.toolCallId === event.data.toolCallId);
    assert.equal(result?.data.success, true, `${event.data.toolName} failed: ${JSON.stringify(result?.data.error)}`);
  }
}

function checkSend(marker, member, replyTo = null) {
  const { messages } = room("history", "--limit", "20");
  const matches = messages.filter(message => message.content.text === marker);
  assert.equal(matches.length, 1, `expected one admitted ${marker}`);
  const [message] = matches;
  assert.equal(message.sender_member_id, member.agent);
  assert.equal(message.channel_id, member.global);
  assert.deepEqual(message.recipient_member_ids, [member.human]);
  assert.equal(message.reply_to_message_id ?? null, replyTo);
  report("tool send admitted", { id: message.id, sender: member.agent, replyTo });
}

function waitForMail(session, marker) {
  return new Promise((resolve, reject) => {
    let delivered;
    let read;
    const timer = setTimeout(() => finish(new Error("room mail did not complete in native session")), 35_000);
    const unsubscribe = session.on(event => {
      if (event.type === "user.message" && event.data.source === "agent-teamup" &&
          event.data.content.includes(marker)) {
        delivered = event.id;
      }
      if (delivered && event.type === "assistant.message" &&
          event.data.content?.includes(marker)) {
        read = event.id;
      }
      if (delivered && read && event.type === "session.idle") finish();
      if (event.type === "session.error") finish(new Error(event.data.message));
    });
    function finish(error) {
      clearTimeout(timer);
      unsubscribe();
      if (error) reject(error);
      else resolve({ delivered, read });
    }
  });
}

function sendPrompt(roomMember, marker, replyTo) {
  const parameters = {
    channel_id: roomMember.global,
    recipient_member_ids: [roomMember.human],
    text: marker,
    idempotency_key: marker,
    ...(replyTo ? { reply_to_message_id: replyTo } : {}),
  };
  return `Call teamup_send exactly once with these arguments: ${JSON.stringify(parameters)}. Then stop.`;
}

const id = randomUUID();
let attempted = false;
let created = false;
let beforeQuota;
try {
  await client.start();
  assert((await client.getAuthStatus()).isAuthenticated, "installed Copilot sign-in unavailable");
  beforeQuota = await quota();
  report("quota before", beforeQuota);
  const model = freeNamedModel(await client.listModels(), beforeQuota.premium_interactions?.tokenBasedBilling);
  report("pinned model", { model });
  if (core) await exerciseConnector(model);
} finally {
  try {
    if (attempted) await cleanUpSession();
  } finally {
    await stopRuntime();
  }
}

async function exerciseConnector(model) {
  report("declared native turns", { turns: 3 });
  const initial = roster(false);
  const config = {
    model,
    workingDirectory: project,
    trustWorkingDirectory: "session",
    enableConfigDiscovery: true,
    enableExperimentalMode: true,
    requestExtensions: true,
    mcpServers: {},
    availableTools: ["teamup_join", "teamup_send"],
    onPermissionRequest: request => ({
      kind: request.kind === "custom-tool" && ["teamup_join", "teamup_send"].includes(request.toolName)
        ? "approve-once" : "denied-interactively-by-user",
    }),
  };
  assert(!(await client.listSessions()).some(session => session.sessionId === id));
  attempted = true;
  report("owning native session", { id, driverPID: process.pid });
  let session = await client.createSession({ ...config, sessionId: id, name: "Teamup connector smoke" });
  created = true;
  assert.equal(session.sessionId, id);
  session.on(observe);

  const firstMarker = "copilot-smoke-first";
  await session.sendAndWait(
    'Call teamup_join exactly once with {"idempotency_key":"copilot-smoke-join"}. ' +
    sendPrompt(initial, firstMarker), 35_000);
  expectTools(0, ["teamup_join", "teamup_send"]);
  const joined = roster(true);
  assert.deepEqual({ ...joined, agent: undefined }, initial);
  checkSend(firstMarker, joined);

  const mailMarker = `copilot-mail-${randomUUID()}`;
  const { message } = room("send", "--channel", joined.global, "--to", joined.agent,
    "--text", `In Copilot's visible native reply, repeat just this marker: ${mailMarker}`,
    "--priority", "normal", "--idempotency-key", mailMarker);
  assert(message.id);
  assert.equal(message.channel_id, joined.global);
  assert.equal(message.sender_member_id, joined.human);
  assert.deepEqual(message.recipient_member_ids, [joined.agent]);
  const nativeMail = await waitForMail(session, mailMarker);
  report("native mail read", { message: message.id, ...nativeMail });

  await session.disconnect();
  session = await client.resumeSession(id, { ...config, availableTools: ["teamup_send"] });
  assert.equal(session.sessionId, id);
  session.on(observe);
  const resumedFrom = events.length;
  const resumedMarker = "copilot-smoke-resumed";
  await session.sendAndWait(sendPrompt(joined, resumedMarker, message.id), 35_000);
  expectTools(resumedFrom, ["teamup_send"]);
  assert.deepEqual(roster(true), joined);
  checkSend(resumedMarker, joined, message.id);
  report("same member after native resume", { session: id, member: joined.agent });
}

async function cleanUpSession() {
  if (created || (await client.listSessions()).some(session => session.sessionId === id)) {
    await client.deleteSession(id);
  }
  assert(!(await client.listSessions()).some(session => session.sessionId === id),
    `owned Copilot session ${id} is still listed`);
  report("owned native session absent after cleanup", { id, created });
  const after = await quota();
  report("quota after", after);
  const delta = Object.fromEntries(Object.keys(after).filter(name => beforeQuota[name]).map(name => [name, {
    used: after[name].used - beforeQuota[name].used,
    overage: after[name].overage - beforeQuota[name].overage,
  }]));
  report("quota delta", { delta, nativeUsageEvents: usageCount, distinctCalls: usageIDs.size });
}

async function stopRuntime() {
  const childList = readFileSync(`/proc/self/task/${process.pid}/children`, "utf8").trim();
  await client.stop();
  report("native runtime stopped", { pids: childList ? childList.split(/\s+/).map(Number) : [] });
}
