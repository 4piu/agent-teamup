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

async function quota() {
  const { quotaSnapshots } = await client.rpc.account.getQuota({});
  return Object.fromEntries(Object.entries(quotaSnapshots ?? {}).filter(([, value]) => value).map(([name, value]) => [name, {
    included: value.entitlementRequests,
    used: value.usedRequests,
    overage: value.overage,
    leftPercent: value.remainingPercentage,
    reset: value.resetDate,
  }]));
}

let remainingPrompts = 3;
function assertNoOverageIncrease(snapshot) {
  const before = beforeQuota.premium_interactions?.overage;
  const after = snapshot.premium_interactions?.overage;
  if (Number.isFinite(before) && Number.isFinite(after) && after > before) {
    throw new Error(`Copilot premium overage increased from ${before} to ${after}`);
  }
}

function requireIncludedRequests(snapshot) {
  assertNoOverageIncrease(snapshot);
  const premium = snapshot.premium_interactions;
  const { included, used } = premium ?? {};
  const remaining = Number.isFinite(included) && included >= 0 &&
    Number.isFinite(used) && used >= 0 ? Math.max(0, included - used) : null;
  const required = 2 * remainingPrompts;
  report("included request check", { remaining, required, remainingPrompts });
  if (remaining === null || remaining < required) {
    throw new Error("waiting for included requests");
  }
}

async function sendWithIncludedRequests(send) {
  requireIncludedRequests(await quota());
  remainingPrompts--;
  return send();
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
let journeyError;
try {
  await client.start();
  assert((await client.getAuthStatus()).isAuthenticated, "installed Copilot sign-in unavailable");
  beforeQuota = await quota();
  report("quota before", beforeQuota);
  const [model] = await client.listModels();
  assert(model?.id, "Copilot did not list a model");
  report("first listed model", { model: model.id });
  requireIncludedRequests(beforeQuota);
  if (core) await exerciseConnector(model.id);
} catch (error) {
  journeyError = error;
  throw error;
} finally {
  try {
    if (attempted) await cleanUpSession();
  } finally {
    try {
      if (beforeQuota) await reportQuotaDelta(journeyError);
    } finally {
      await stopRuntime();
    }
  }
}

async function exerciseConnector(model) {
  report("declared native turns", { turns: remainingPrompts });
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
  await sendWithIncludedRequests(() => session.sendAndWait(
    'Call teamup_join exactly once with {"idempotency_key":"copilot-smoke-join"}. ' +
    sendPrompt(initial, firstMarker), 35_000));
  expectTools(0, ["teamup_join", "teamup_send"]);
  const joined = roster(true);
  assert.deepEqual({ ...joined, agent: undefined }, initial);
  checkSend(firstMarker, joined);

  const mailMarker = `copilot-mail-${randomUUID()}`;
  const { message } = await sendWithIncludedRequests(() => room("send", "--channel", joined.global, "--to", joined.agent,
    "--text", `In Copilot's visible native reply, repeat just this marker: ${mailMarker}`,
    "--priority", "normal", "--idempotency-key", mailMarker));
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
  await sendWithIncludedRequests(() => session.sendAndWait(sendPrompt(joined, resumedMarker, message.id), 35_000));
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
}

async function reportQuotaDelta(priorError) {
  let after;
  try {
    after = await quota();
  } catch (error) {
    report("final quota read failed", { error: String(error) });
    if (!priorError) throw error;
    return;
  }
  report("quota after", after);
  const delta = Object.fromEntries(Object.keys(after).filter(name => beforeQuota[name]).map(name => [name, {
    used: after[name].used - beforeQuota[name].used,
    overage: after[name].overage - beforeQuota[name].overage,
  }]));
  report("quota delta", { delta, nativeUsageEvents: usageCount, distinctCalls: usageIDs.size });
  assertNoOverageIncrease(after);
}

async function stopRuntime() {
  const childList = readFileSync(`/proc/self/task/${process.pid}/children`, "utf8").trim();
  await client.stop();
  report("native runtime stopped", { pids: childList ? childList.split(/\s+/).map(Number) : [] });
}
