import {createReadStream} from "node:fs";
import {createServer} from "node:http";
import {Readable} from "node:stream";
import {createHash} from "node:crypto";
import {fileURLToPath} from "node:url";
import {dirname, join} from "node:path";
import {demoRoom, realRoom, longArgv, longCwd} from "./demo-room.mjs";
import {searchExcerpt} from "./mock-search.mjs";
import {browserRouteAllowed} from "./mock-allowlist.mjs";

const root = dirname(dirname(fileURLToPath(import.meta.url)));
const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4179);
const origin = `http://127.0.0.1:${port}`;
const prefix = "/test-launch";
const now = "2026-09-21T12:00:00Z";
const defaultAttachmentLimits = {max_message_bytes: 16384, max_attachment_bytes: 25 * 1024 * 1024, max_message_attachments: 10};
let attachmentLimits = {...defaultAttachmentLimits};
let attachmentFiles = new Map();
const members = [
  {id: "human_self", kind: "human", display_name: "Local Boss", membership:"active",presence:"online",runtime: null, activity:null,delivery_paused:false,last_online_at:now,control_mode:null,revision:1,created_at:now,updated_at:now},
  {id: "human_peer", kind: "human", display_name: "Remote Boss", membership:"active",presence:"offline",runtime: null, activity:null,delivery_paused:false,last_online_at:now,control_mode:null,revision:1,created_at:now,updated_at:now}
];
const live = {members: structuredClone(members), runtime: {state: "ready", idle_grace_active: false}};
for (const list of [members, live.members]) for (const member of list) member.human_status = {state: "available", automatic: false, updated_at: now};
const baselineSnapshot = {
  project: {project_id: "prj_browser_test"}, through_sequence: 0, members,
  channels: [{id: "chn_global", name: "global", description: "Room-wide coordination", global: true, status: "active", revision: 1, created_at: now, updated_at: now}],
  room_instructions: {room_id:"room_test",text:"Work together clearly.",revision:1,author_role:"operator",author_member_id:"human_self",updated_at:now},
  cohorts: [], instructions: [{channel_id: "chn_global", text: "Coordinate clearly.", revision: 1, author_role: "operator", author_member_id: "human_self", updated_at: now}],
  caller: {role: "operator", member_id: "human_self"}, live
};
let snapshot = structuredClone(baselineSnapshot);
let recovery = {quiet:false,duplicate:false,recording:false,events:[]};
// coreDown models the room having stopped behind the Web UI proxy (S1): every
// API request fails as the proxy reports it, and open streams end.
let coreDown = false;
function stopCore(runtimeState) {
  coreDown = true;
  for (const response of roomStreams) {
    if (runtimeState) response.end(`event: live.runtime\ndata: ${JSON.stringify({state: runtimeState, idle_grace_active: true})}\n\n`);
    else response.destroy();
  }
  roomStreams.clear();
}
let roomInstructionCalls = [];
let lastMessage;
let lastMemberMutation;
// The human's mailbox: channel history, the unread inbox page, and the
// acknowledgments and activity uses the browser sent.
let history = [];
let inbox = emptyInbox();
let mailboxCalls = [];
let searchCalls = [];
function emptyInbox() { return {messages: [], notices: [], has_more: false, next_after_sequence: 0, unread_total: 0, unread_priority: 0, unread_notices: 0}; }
let loseNextMessageResponse = false;
let holdNextMessageResponse = false; let heldMessageReleases = [];
let messageAdmissions = 0;
let messageAttempts = [];
let messagesByKey = new Map();
let reactionCalls = [];
let reactionOperations = new Map();
let reactionLose = {POST: 0, DELETE: 0};
let reactionSummaryConflict = false;
let reactionReactorConflict = false;
let heldReactionReads = [];
let lastChannelCreate;
let rejectNextChannelCreate = false;
let avatarChoices = {revision: 0, members: {}};
let sidebarOrder = {revision: 0, channels: [], members: []}; let sidebarOrderPuts = []; let sidebarOrderFailNext;
let projectName = {revision: 0, alias: null};
let formerMemberReads = 0, failFormerMemberReads = 0;
let failMentionPages = 0;
let agentsAfterRestart = {mode:"valid",value:"last_state",source:"default"};
let commandRequestCount=0;
const roomStreams = new Set();

const securityHeaders = {
  "Cache-Control": "no-store",
  "Content-Security-Policy": "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data: blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; object-src 'none'; worker-src 'none'",
  "Permissions-Policy": "camera=(), microphone=(), geolocation=(), payment=(), usb=()",
  "Referrer-Policy": "no-referrer",
  "X-Content-Type-Options": "nosniff",
  "X-Frame-Options": "DENY"
};

function json(response, value, status = 200, extraHeaders = {}) {
  response.writeHead(status, {...securityHeaders, "Content-Type": "application/json; charset=utf-8", ...extraHeaders});
  response.end(JSON.stringify(value));
}
async function body(request) {
  const chunks = [];
  for await (const chunk of request) chunks.push(chunk);
  return JSON.parse(Buffer.concat(chunks).toString("utf8") || "{}");
}
function asset(response, name, type) {
  response.writeHead(200, {...securityHeaders, "Content-Type": type});
  createReadStream(join(root, "assets", name)).pipe(response);
}
function events(request, response, event, value, quiet = false) {
  response.writeHead(200, {...securityHeaders, "Content-Type": "text/event-stream", "X-Accel-Buffering": "no"});
  response.flushHeaders();
  if (!quiet) response.write(`event: ${event}\ndata: ${JSON.stringify(value)}\n\n`);
  const heartbeat = setInterval(() => {
    if (!response.destroyed && !response.writableEnded) response.write(": heartbeat\n\n");
  }, 1000);
  const close = () => { clearInterval(heartbeat); roomStreams.delete(response); };
  request.on("close", close);
  response.on("close", close);
  response.on("error", close);
}
// Like the real core, a member whose live state changed is sent on the open
// streams as a live.member event, besides the durable invalidation.
function publishSnapshot(value) {
  const before = new Map((snapshot.live?.members ?? []).map((member) => [member.id, JSON.stringify(member)]));
  snapshot = value;
  const changed = (snapshot.live?.members ?? []).filter((member) => before.get(member.id) !== JSON.stringify(member));
  for (const response of roomStreams) {
    if (response.destroyed || response.writableEnded) { roomStreams.delete(response); continue; }
    for (const member of changed) response.write(`event: live.member\ndata: ${JSON.stringify(member)}\n\n`);
    response.write(`event: durable.event\ndata: ${JSON.stringify({sequence: snapshot.through_sequence})}\n\n`);
  }
}

// The fixture uses the same public/locator/pair/activation seam as the launcher.
// Test controls expose fixture state only under /test, never through public P.
const trimAuthName = value => typeof value === "string" ? value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "") : "";
const authNamespace = "n".repeat(43);
let authCounter = 0;
let authCalls = [];
let authProjects = new Map();
function authProject(publicPrefix = "/test-launch/") {
  if (!authProjects.has(publicPrefix)) authProjects.set(publicPrefix, {project_id: publicPrefix === "/test-launch/" ? "prj_browser_test" : "prj_" + Buffer.from(publicPrefix).toString("hex"), public_prefix: publicPrefix,
    path: `${publicPrefix}c/${authNamespace}/`, clients: [], revision: 1, default_expire_after_days: null, failures: 0, code: "ABCD1234", expires_at: new Date(Date.now() + 600000).toISOString()});
  return authProjects.get(publicPrefix);
}
function authExpiresAt(row) {return row.expire_after_days === null ? null : new Date(Date.parse(row.last_activated_at) + row.expire_after_days * 86400000).toISOString();}
function authView(project, id) {return {revision: project.revision, default_expire_after_days: project.default_expire_after_days, current_client_id: id, clients: project.clients.map(({credential, csrf, activated, streams, ...row}) => ({...row, state: "active", expires_at: authExpiresAt(row)}))};}
function authError(response, code, status = 401, extra = {}) {return json(response, {error: {code, message: code === "expired" ? "This browser was unused too long and must be paired again." : code === "activation_required" ? "Open the project page in this browser again." : "This browser is not trusted for this project.", ...extra}}, status);}
function authDrop(project, client, except) {project.clients = project.clients.filter(row => row !== client);project.revision++;for (const stream of client.streams) if (stream !== except) stream.end();}
createServer(async (request, response) => {
  const url = new URL(request.url ?? "/", origin);
  if (url.pathname === "/test/auth") {
    const project = authProject(url.searchParams.get("prefix") ?? undefined);
    if (request.method === "POST") {
      const change = await body(request);
      if (change.prefix) authProject(change.prefix);
      if (change.restart) for (const client of project.clients) {client.activated = false;for (const stream of client.streams) stream.end();}
      if (change.expire) {const client = project.clients.find(row => row.id === change.expire);if (client) {client.last_activated_at = "2000-01-01T00:00:00Z";client.expire_after_days = 1;}}
      if (change.code_remaining_ms !== undefined) project.expires_at = new Date(Date.now() + change.code_remaining_ms).toISOString();
    }
    return json(response, {project_id: project.project_id, public_prefix: project.public_prefix, path: project.path, code: project.code, calls: authCalls, view: authView(project, "")});
  }
  if (url.pathname === "/test/reset" && request.method === "POST") {for (const project of authProjects.values()) for (const client of project.clients) for (const stream of client.streams) stream.end();authProjects = new Map();authCalls = [];authCounter = 0;}
  let fixtureRoom = false;
  if (url.pathname.startsWith("/test/room/")) {fixtureRoom = true;url.pathname = "/test-launch/" + url.pathname.slice("/test/room/".length);}
  if (!url.pathname.startsWith("/test/") && url.pathname !== "/health" && !fixtureRoom) {
    const project = [...authProjects.values(), authProject()].sort((a,b) => b.public_prefix.length - a.public_prefix.length).find(item => url.pathname.startsWith(item.public_prefix));
    if (!project) {response.writeHead(404, securityHeaders);return response.end();}
    const publicRoute = url.pathname.slice(project.public_prefix.length);
    authCalls.push({method: request.method, path: url.pathname, time: new Date().toISOString()});
    if (request.method === "GET" && publicRoute === "entry") return json(response, {project_id: project.project_id, public_prefix: project.public_prefix});
    if (request.method === "GET" && ["", "app.js", "app.css"].includes(publicRoute)) return asset(response, publicRoute || "index.html", publicRoute === "app.js" ? "text/javascript; charset=utf-8" : publicRoute === "app.css" ? "text/css; charset=utf-8" : "text/html; charset=utf-8");
    if (request.method === "POST" && publicRoute === "pair") {
      if (request.headers.origin !== origin || !request.headers["content-type"]?.startsWith("application/json")) return authError(response, "forbidden", 403);
      const input = await body(request);
      if (!trimAuthName(input.name) || [...trimAuthName(input.name)].length > 128 || /\p{Cc}/u.test(input.name)) return json(response, {error:{code:"invalid_request",message:"Enter a browser name of 1–128 characters."}},400);
      if (project.failures >= 10) return authError(response,"pairing_locked",429,{reset_at:project.expires_at});
      if (String(input.code).replace(/[ -]/g, "").toUpperCase() !== project.code) {project.failures++;return json(response,{error:{code:"pairing_code_invalid",message:"That pairing code is not correct."}},403);}
      const n = ++authCounter, id = `wcl_${n.toString(16).padStart(32,"0")}`, credential = `fixture-credential-${n}`, stamp = new Date().toISOString();
      project.clients.push({id,name:trimAuthName(input.name),credential,csrf:`csrf-${n}`,activated:false,streams:new Set(),created_at:stamp,last_activated_at:stamp,last_used_at:stamp,expire_after_days:project.default_expire_after_days});project.revision++;
      project.code = String(n).padStart(8,"0");
      return json(response,{client_id:id,authenticated_path:project.path},200,{"Set-Cookie":`teamup_fixture=${id}.${credential}; Path=${project.path}; HttpOnly; SameSite=Strict; Max-Age=34560000`});
    }
    if (!url.pathname.startsWith(project.path)) {response.writeHead(404,securityHeaders);return response.end();}
    const local = url.pathname.slice(project.path.length);
    if (request.method === "GET" && ["", "app.js", "app.css"].includes(local)) return asset(response, local || "index.html", local === "app.js" ? "text/javascript; charset=utf-8" : local === "app.css" ? "text/css; charset=utf-8" : "text/html; charset=utf-8");
    if (local === "entry") {response.writeHead(404,securityHeaders);return response.end();}
    const cookie = (request.headers.cookie ?? "").split(/;\s*/).find(value => value.startsWith("teamup_fixture="))?.slice("teamup_fixture=".length);
    const client = project.clients.find(item => `${item.id}.${item.credential}` === cookie);
    if (!client) return authError(response,"unauthenticated");
    if (local === "browser-session" && request.method === "GET") return json(response,{project_id:project.project_id,client_id:client.id,activation_required:true});
    if (local === "browser-session:activate" && request.method === "POST") {
      if (request.headers.origin !== origin || !request.headers["content-type"]?.startsWith("application/json")) return authError(response,"forbidden",403);
      if (client.expire_after_days !== null && Date.now() - Date.parse(client.last_activated_at) >= client.expire_after_days * 86400000) {authDrop(project,client);return authError(response,"expired");}
      client.activated = true;client.last_activated_at = new Date().toISOString();client.last_used_at = client.last_activated_at;
      return json(response,{project_id:project.project_id,client_id:client.id,csrf_token:client.csrf});
    }
    if (!client.activated) return authError(response,"activation_required");
    if (!["GET","HEAD"].includes(request.method) && (request.headers.origin !== origin || request.headers["x-teamup-csrf"] !== client.csrf)) return authError(response,"forbidden",403);
    client.last_used_at = new Date().toISOString();
    if (local === "browser-session:alive" && request.method === "POST") {
      const input = await body(request);
      // Follow-up A31 Q3: the lease belongs to this tab and this page load.
      if (Object.keys(input).length !== 2 || !/^[0-9a-f]{32}$/.test(input.tab ?? "") || !/^[0-9a-f]{32}$/.test(input.load ?? "")) return json(response,{error:{code:"invalid_request"}},400);
      return json(response,{renew_after_ms:30000});
    }
    client.streams.add(response);request.on("close",()=>client.streams.delete(response));
    if (local === "pairing-code" && Date.now() >= Date.parse(project.expires_at)) {project.expires_at = new Date(Date.now() + 600000).toISOString();project.failures = 0;}
    if (local === "pairing-code") return json(response,{code:project.failures>=10?null:project.code.slice(0,4)+"-"+project.code.slice(4),expires_at:project.expires_at,reset_at:project.expires_at,window_ms:600000,remaining_ms:Math.max(0,Date.parse(project.expires_at)-Date.now()),failed_attempts:project.failures,attempts_remaining:10-project.failures,locked:project.failures>=10});
    if (local === "trusted-clients") return json(response,authView(project,client.id));
    if (local.startsWith("trusted-clients/")) {
      const input = await body(request);
      if (input.expected_revision !== project.revision) return json(response,{error:{code:"revision_conflict",message:"The trusted browsers changed elsewhere."},current:authView(project,client.id)},409);
      const target = local.slice("trusted-clients/".length);
      if (target === "policy") {project.default_expire_after_days = input.default_expire_after_days;project.revision++;return json(response,{revision:project.revision,default_expire_after_days:project.default_expire_after_days});}
      const revoked = target.endsWith(":revoke"), targetID = revoked ? target.slice(0,-7) : target;
      const row = project.clients.find(item=>item.id===targetID);if (!row) return json(response,{error:{code:"not_found",message:"That browser is not trusted."}},404);
      if (revoked) {authDrop(project,row,response);return json(response,{client_id:row.id,state:"revoked",revision:project.revision});}
      const hasName = "name" in input, hasExpiry = "expire_after_days" in input;
      if (!hasName && !hasExpiry) return json(response,{error:{code:"invalid_request",message:"Send a name, expire_after_days or both."}},400);
      if (hasName && (!trimAuthName(input.name) || [...trimAuthName(input.name)].length>128 || /\p{Cc}/u.test(input.name)))return json(response,{error:{code:"invalid_request",message:"Enter a browser name of 1–128 characters."}},400);
      if (hasExpiry && input.expire_after_days !== null && !(Number.isInteger(input.expire_after_days) && input.expire_after_days >= 1))return json(response,{error:{code:"invalid_request",message:"expire_after_days must be null or a positive whole number of days."}},400);
      if (hasName) row.name=trimAuthName(input.name);
      if (hasExpiry) row.expire_after_days=input.expire_after_days;
      project.revision++;return json(response,{client:authView(project,client.id).clients.find(item=>item.id===row.id),revision:project.revision});
    }
    url.pathname = "/test-launch/" + local;
  }
  if (url.pathname === "/test-launch/project" && request.method === "GET") return json(response, projectName);
  if (url.pathname === "/test-launch/project" && request.method === "PUT") {
    const invalid = () => json(response, {error: {code: "invalid_request", message: "The project name must contain 1–128 characters and no control characters, or null to clear it."}}, 400);
    let input;
    try { input = await body(request); } catch { return invalid(); }
    if (input === null || typeof input !== "object" || Array.isArray(input)) return invalid();
    const optional = (value) => value === null || typeof value === "string";
    // Unicode White_Space and Cc match Go's TrimSpace and IsControl.
    const alias = typeof input.alias === "string" ? input.alias.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "") : input.alias;
    if (!optional(input.expected_alias) || !optional(alias) || Object.keys(input).some((key) => !["expected_alias", "alias"].includes(key)) ||
      (alias !== null && (Array.from(alias).length < 1 || Array.from(alias).length > 128 || /\p{Cc}/u.test(alias)))) {
      return invalid();
    }
    if (projectName.alias !== input.expected_alias) return json(response, {error: {code: "revision_conflict",
      message: "The project name was changed elsewhere. Review it and save again."}, current: projectName}, 409);
    projectName = {revision: projectName.revision + 1, alias};
    return json(response, projectName);
  }
  if (url.pathname === "/test-launch/avatars" && request.method === "GET") return json(response, avatarChoices);
  if (url.pathname === "/test-launch/avatars" && request.method === "PUT") {
    const input = await body(request);
    if ((avatarChoices.members[input.member_id]?.seed ?? null) !== input.expected_seed) return json(response, {error: {code: "revision_conflict",
      message: "This picture was changed elsewhere. Review the current picture and choose again."}, current: avatarChoices}, 409);
    const members = {...avatarChoices.members};
    if (input.seed === null) delete members[input.member_id]; else members[input.member_id] = {seed: input.seed};
    avatarChoices = {revision: avatarChoices.revision + 1, members};
    return json(response, avatarChoices);
  }
  // The owner's order for the channel and member lists: one revisioned document, replaced whole.
  if (url.pathname === "/test-launch/sidebar-order" && request.method === "GET") return json(response, sidebarOrder);
  if (url.pathname === "/test-launch/sidebar-order" && request.method === "PUT") {
    const input = await body(request);
    sidebarOrderPuts.push(input);
    if (sidebarOrderFailNext) { const failure = sidebarOrderFailNext; sidebarOrderFailNext = undefined; return json(response, failure.body, failure.status); }
    if (input.expected_revision !== sidebarOrder.revision) return json(response, {error: {code: "revision_conflict",
      message: "The order was changed elsewhere. The current order is shown; repeat your move."}, current: sidebarOrder}, 409);
    sidebarOrder = {revision: sidebarOrder.revision + 1, channels: input.channels, members: input.members};
    return json(response, sidebarOrder);
  }
  if (url.pathname === "/test/sidebar-order" && request.method === "POST") { sidebarOrder = await body(request); return json(response, {ok: true}); }
  if (url.pathname === "/test/sidebar-order" && request.method === "GET") return json(response, {document: sidebarOrder, puts: sidebarOrderPuts});
  if (url.pathname === "/test/sidebar-order-fail-next" && request.method === "POST") { sidebarOrderFailNext = await body(request); return json(response, {ok: true}); }
  if (url.pathname === "/test/avatars" && request.method === "POST") { avatarChoices = await body(request); return json(response, {ok: true}); }
  if (url.pathname === "/health") return json(response, {ok: true});
  if (url.pathname === "/test/room-instruction-calls") return json(response, roomInstructionCalls);
  if (url.pathname === "/test/room-instructions" && request.method === "POST") {
    const input = await body(request);
    snapshot = {...snapshot, through_sequence:snapshot.through_sequence+1, room_instructions:{...snapshot.room_instructions,...input.value}};
    if (input.notify !== false) for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify({sequence:snapshot.through_sequence,event_type:"room.instructions.updated"})}\n\n`);
    return json(response,snapshot.room_instructions);
  }
  if (url.pathname === "/test/last-message") return json(response, lastMessage ?? null);
  if (url.pathname === "/test/former-member" && request.method === "POST") { const input=await body(request);failFormerMemberReads=Number(input.fail_reads??0);formerMemberReads=0;return json(response,{ok:true}); }
  if (url.pathname === "/test/former-member" && request.method === "GET") return json(response,{reads:formerMemberReads,remaining_failures:failFormerMemberReads});
  if (url.pathname === "/test/mention-pages" && request.method === "POST") { failMentionPages=Number((await body(request)).fail_reads??0);return json(response,{ok:true}); }
  if (url.pathname === "/test/last-member-mutation") return json(response, lastMemberMutation ?? null);
  if (url.pathname === "/test/message-attempts") return json(response, {admissions: messageAdmissions, attempts: messageAttempts});
  if (url.pathname === "/test/reaction-calls") return json(response, {calls: reactionCalls, messageAdmissions, mailboxCalls});
  if (url.pathname === "/test/reactions-seed" && request.method === "POST") {
    const input = await body(request);
    history = input.history;
    reactionLose = input.lose ?? {POST: 0, DELETE: 0};
    reactionSummaryConflict = Boolean(input.summary_conflict);
    reactionReactorConflict = Boolean(input.reactor_conflict);
    reactionCalls = []; reactionOperations = new Map(); heldReactionReads = [];
    return json(response, {ok: true});
  }
  if (url.pathname === "/test/reactions-hold-next-message" && request.method === "POST") { heldReactionReads.push([]); return json(response, {ok: true}); }
  if (url.pathname === "/test/reactions-release-message" && request.method === "POST") { for (const release of heldReactionReads.shift() ?? []) release(); return json(response, {ok: true}); }
  if (url.pathname === "/test/reactions-event" && request.method === "POST") {
    const {message_id, reactions} = await body(request);
    const message = history.find((item) => item.id === message_id);
    if (!message) return json(response, {error: "unknown message"}, 404);
    message.reactions = reactions;
    snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
    const event = {sequence: snapshot.through_sequence, event_type: "message.reactions.updated", resource_type: "message", resource_id: message_id};
    for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);
    return json(response, {ok: true});
  }
  if (url.pathname === "/test/hold-next-message-response" && request.method === "POST") { holdNextMessageResponse = true; return json(response, {ok: true}); }
  if (url.pathname === "/test/release-message-response" && request.method === "POST") { for (const release of heldMessageReleases.splice(0)) release(); return json(response, {ok: true}); }
  if (url.pathname === "/test/lose-next-message-response" && request.method === "POST") { loseNextMessageResponse = true; return json(response, {ok: true}); }
  if (url.pathname === "/test/last-channel-create") return json(response, lastChannelCreate ?? null);
  if (url.pathname === "/test/recovery" && request.method === "POST") {
    const input=await body(request);recovery={...recovery,...input};
    if(input.drop){recovery.recording=true;for(const stream of roomStreams)stream.end();}
    return json(response,{ok:true});
  }
  if (url.pathname === "/test/snapshot" && request.method === "GET") return json(response, snapshot);
  if (url.pathname === "/test/mailbox" && request.method === "POST") { ({history, inbox} = await body(request)); return json(response, {ok: true}); }
  if (url.pathname === "/test/mailbox-calls") return json(response, mailboxCalls);
  if (url.pathname === "/test/search-calls") return json(response, searchCalls);
  if (url.pathname === "/test/snapshot" && request.method === "POST") { publishSnapshot(await body(request)); return json(response, {ok: true}); }
  if (url.pathname === "/test/reset" && request.method === "POST") {
    roomInstructionCalls = [];recovery={quiet:false,duplicate:false,recording:false,events:[]};
    attachmentFiles = new Map(); attachmentLimits = {...defaultAttachmentLimits};
    projectName = {revision: 0, alias: null};
    formerMemberReads=0;failFormerMemberReads=0;failMentionPages=0;
    avatarChoices = {revision: 0, members: {}};
    sidebarOrder = {revision: 0, channels: [], members: []}; sidebarOrderPuts = []; sidebarOrderFailNext = undefined;
    publishSnapshot(structuredClone(baselineSnapshot)); lastMessage = undefined; lastMemberMutation = undefined; history = []; inbox = emptyInbox(); mailboxCalls = []; lastChannelCreate = undefined; rejectNextChannelCreate = false;
    for (const release of heldMessageReleases.splice(0)) release(); holdNextMessageResponse = false; loseNextMessageResponse = false; messageAdmissions = 0; messageAttempts = []; messagesByKey = new Map(); coreDown = false; paginate = false; services = null; queueNextList = false; candidatePages = undefined;
    reactionCalls = []; reactionOperations = new Map(); reactionLose = {POST: 0, DELETE: 0}; reactionSummaryConflict = false; reactionReactorConflict = false;
    for (const group of heldReactionReads.splice(0)) for (const release of group) release();
    searchCalls = [];
    resetConversation(); processGeneration = 1; processPageMode = "normal"; agentsAfterRestart={mode:"valid",value:"last_state",source:"default"};
    commandRequestCount=0;
    return json(response, {ok: true});
  }
  if (url.pathname === "/test/seed-demo" && request.method === "POST") { seedDemo(); return json(response, {ok: true}); }
  if (url.pathname === "/test/seed-command-budget" && request.method === "POST") { seedDemo(); const agents=snapshot.members.filter(member=>member.kind==="agent"); while(agents.length<6){const clone={...agents[0],id:`mem_budget_${agents.length}`,display_name:`Budget worker ${agents.length+1}`};agents.push(clone);snapshot.members.push(clone);snapshot.live.members.push(structuredClone(clone));} const bindingBase=services.bindings[0];services.bindings=agents.slice(0,6).map((member,index)=>({...bindingBase,binding_id:`bnd_budget_${index}`,member_id:member.id,revision:index+1})); const base={service_id:"svc_manager",operation_id:"worker.inspect",operation_version:1,destructive:false,arguments:{binding_id:"bnd_worker"},requester_role:"operator",state:"succeeded",revision:2,created_at:now,updated_at:now,result:{}}; services.commands=Array.from({length:20000},(_,index)=>({...base,creation_sequence:index+1,command_id:`cmd_budget_${String(index+1).padStart(18,"0")}`,...(index%1000===0?{state:"dispatched",revision:2,result:undefined}:{})}));commandRequestCount=0;return json(response,{ok:true}); }
  // Service-command events as the room stream carries them: accepted, dispatched and succeeded for each of `count` commands.
  if (url.pathname === "/test/command-events" && request.method === "POST") {
    const {count = 1} = await body(request);
    for (let index = 0; index < count; index++) for (const state of ["accepted", "dispatched", "succeeded"]) {
      snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
      const event = {sequence: snapshot.through_sequence, event_type: `service.command.${state}`, resource_type: "service_command", resource_id: `cmd_events_${index}`, resource_revision: 1};
      for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);
    }
    return json(response, {ok: true});
  }
  if (url.pathname === "/test/command-request-count" && request.method === "GET") return json(response,{count:commandRequestCount});
  if (url.pathname === "/test/budget-event" && request.method === "POST") { snapshot={...snapshot,through_sequence:snapshot.through_sequence+1};const event={sequence:snapshot.through_sequence,event_type:"room.settings.updated",resource_type:"room",resource_id:"prj_browser_test"};for(const stream of roomStreams)stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);return json(response,{ok:true}); }
  if (url.pathname === "/test/invalid-durable-event" && request.method === "POST") { for(const stream of roomStreams)stream.write('event: durable.event\ndata: {"sequence":"fixture_secret"}\n\n');return json(response,{ok:true}); }
  if (url.pathname === "/test/seed-real" && request.method === "POST") { seedReal(); return json(response, {ok: true}); }
  if (url.pathname === "/test/at12" && request.method === "POST") {
    const input=await body(request);if(input.setting)agentsAfterRestart={...agentsAfterRestart,...input.setting};
    if(input.plugin&&services){services.plugins=services.plugins.map(plugin=>plugin.plugin_id==="teamup.session-manager"?{...plugin,...input.plugin}:plugin);}
    if(input.impact){const value=structuredClone(snapshot),live=value.live.members;const worker=live.find(member=>member.id==="mem_worker2");Object.assign(worker,{presence:"online",activity:{status:"busy",reason:null,observed_at:now,historical:true}});const base=structuredClone(live.find(member=>member.id==="mem_worker1"));Object.assign(base,{id:"mem_idle",display_name:"Idle managed",activity:{status:"idle",reason:null,observed_at:now,historical:false}});live.push(base);value.members=value.members.filter(member=>member.id!=="mem_worker2").concat(structuredClone(worker),structuredClone(base));publishSnapshot(value);}
    return json(response,{ok:true});
  }
  if (url.pathname === "/test/attachments" && request.method === "POST") {
    const input = await body(request);
    if (input.limits) attachmentLimits = input.limits;
    if (input.entries) attachmentFiles = new Map(input.entries.map(({base64, ...entry}) => [entry.id, {...entry, bytes: Buffer.from(base64 ?? "", "base64")}])) ;
    return json(response, {ok: true});
  }
  // A recipient's read state changes (seen, then acknowledged), announced as
  // the core does: an envelope-only read-state event naming the message.
  if (url.pathname === "/test/update-read-state" && request.method === "POST") {
    const {id, read_state} = await body(request);
    history = history.map((message) => message.id === id ? {...message, read_state} : message);
    snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
    const event = {sequence: snapshot.through_sequence, event_type: "message.read_state.updated", resource_type: "message", resource_id: id};
    for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);
    return json(response, {ok: true});
  }
  if (url.pathname === "/test/queue-next-list" && request.method === "POST") { queueNextList = true; return json(response, {ok: true}); }
  if (url.pathname === "/test/candidate-pages" && request.method === "POST") { candidatePages = await body(request); return json(response, {ok: true}); }
  // A managed worker's binding changed from outside (a pause or resume in progress): the next worker list shows it.
  if (url.pathname === "/test/binding" && request.method === "POST") {
    const {member_id, ...patch} = await body(request);
    services.bindings = services.bindings.map((binding) => binding.member_id === member_id ? {...binding, ...patch, revision: binding.revision + 1} : binding);
    return json(response, {ok: true});
  }
  if (url.pathname === "/test/spawn-options" && request.method === "POST") { services.spawnOptions = await body(request); return json(response, {ok: true}); }
  if (url.pathname === "/test/append-message" && request.method === "POST") {
    const message = await body(request);
    history.push(message);
    snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
    const event = {sequence: snapshot.through_sequence, event_type: "message.accepted", resource_type: "message", resource_id: message.id};
    if(recovery.recording)recovery.events.push(event);
    for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);
    return json(response, {ok: true});
  }
  // Scripted session-manager outcomes (dialog results): each step answers
  // the next command for its operation once. Setting a script releases any
  // held admissions. Finish moves a dispatched command to a terminal state.
  if (url.pathname === "/test/manager-script" && request.method === "POST") { for (const release of heldCommands.splice(0)) release(); managerScript = await body(request); managerPosts = []; return json(response, {ok: true}); }
  if (url.pathname === "/test/process-scan" && request.method === "POST") { processGeneration = Number((await body(request)).generation) || 1; return json(response, {ok:true}); }
  if (url.pathname === "/test/process-page" && request.method === "POST") { processPageMode = String((await body(request)).mode ?? "normal"); return json(response, {ok:true}); }
  if (url.pathname === "/test/manager-posts") return json(response, {posts: managerPosts});
  if (url.pathname === "/test/managed-conversation" && request.method === "POST") {
    const input = await body(request);
    if (input.action === "submit") {
      const turn = conversationEntries.flatMap((entry) => entry.turns).find((value) => value.turn_id === input.turn_id);
      if (turn) Object.assign(turn, {state:"submitted", delivery:"admitted", submitted_at:conversationTime(3)});
    } else if (input.action === "advance") {
      const turn = logTurn("trn_demo_live", {created_at:conversationTime(4),submitted_at:conversationTime(4),started_at:conversationTime(5),ended_at:conversationTime(6)});
      conversationEntries.unshift({source:"joined",trigger:"wake",turns:[turn],native:{...nativeTurn("native_live",[]),started_at:conversationTime(5),ended_at:conversationTime(6)},disposition:"completed",notes:[],at:conversationTime(6)});
      const value=structuredClone(snapshot);value.through_sequence++;
      for(const list of [value.members,value.live.members]){const member=list.find((item)=>item.id==="mem_worker1");if(member){member.activity={...member.activity,status:"idle",observed_at:conversationTime(6)};member.revision++;}}
      publishSnapshot(value);
    } else if (input.action === "reset") resetConversation();
    else if (input.action === "long") { longConversation = true; longCount = Math.max(1, Number(input.count) || 40); longShaped = Boolean(input.shaped); }
    else if (input.action === "steer-mode") steerMode = String(input.mode);
    else if (input.action === "running") addRunningEntry(); else if (input.action === "running-long") addRunningEntry(true); else if (input.action === "room-actions-fail") roomActionsFail = true; else if (input.action === "room-actions-ok") roomActionsFail = false;
    return json(response, {ok:true});
  }
  if (url.pathname === "/test/release-held-command" && request.method === "POST") { const release = heldCommands.shift(); release?.(); return json(response, {released: Boolean(release)}); }
  if (url.pathname === "/test/held-commands") return json(response, {held: heldCommands.length});
  if (url.pathname === "/test/finish-command" && request.method === "POST") {
    const {command_id, ...terminal} = await body(request);
    const command = services?.commands.find((item) => item.command_id === command_id);
    if (!command) return json(response, {error: "unknown command"}, 404);
    Object.assign(command, {revision: command.revision + 1, terminal_at: now, updated_at: now}, terminal);
    // A command that ends outside the browser's own request is announced on the room stream, as the room does.
    announceCommand(command);
    return json(response, {command});
  }
  if (url.pathname === "/test/qa-seed" && request.method === "POST") {
    for (const message of await body(request)) {
      snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
      const sequence = snapshot.through_sequence;
      // An open batch's state sequence is its message's acceptance sequence.
      history.push({attachments: [], read_state: [], reply_to_message_id: null, priority: "normal", created_at: now, ...message, accepted_sequence: message.accepted_sequence ?? sequence,
        question_batch: message.question_batch ? {sequence, ...message.question_batch} : null});
      const event = {sequence: snapshot.through_sequence, event_type: "message.accepted", resource_type: "message", resource_id: message.id};
      for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);
    }
    return json(response, {ok: true});
  }
  if (url.pathname === "/test/qa-script" && request.method === "POST") { for (const release of qaHeld.splice(0)) release(); qaScript = await body(request); qaLedger = []; qaOperations = new Map(); return json(response, {ok: true}); }
  if (url.pathname === "/test/qa-release" && request.method === "POST") { const release = qaHeld.shift(); release?.(); return json(response, {released: Boolean(release)}); }
  if (url.pathname === "/test/qa-held") return json(response, {held: qaHeld.length});
  if (url.pathname === "/test/qa-ledger") return json(response, {ledger: qaLedger, replies: history.filter((item) => item.reply_to_message_id && item.id.startsWith("msg_qa_reply_")).length});
  if (url.pathname === "/test/qa-event" && request.method === "POST") {
    // An outside change to a batch (another device or the asker): update the stored copy and announce it.
    const {message_id, patch} = await body(request);
    const message = history.find((item) => item.id === message_id);
    if (!message?.question_batch) return json(response, {error: "unknown message"}, 404);
    snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
    message.question_batch = {...message.question_batch, ...patch, sequence: snapshot.through_sequence};
    for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify({sequence: snapshot.through_sequence, event_type: "message.question_batch.updated", resource_type: "message", resource_id: message_id})}\n\n`);
    return json(response, {ok: true, sequence: snapshot.through_sequence});
  }
  if (url.pathname === "/test/reject-next-channel-create" && request.method === "POST") { rejectNextChannelCreate = true; return json(response, {ok: true}); }
  if (url.pathname === "/test/core-down" && request.method === "POST") { stopCore(); return json(response, {ok: true}); }
  if (url.pathname === "/test/core-stopping" && request.method === "POST") { stopCore("stopping"); return json(response, {ok: true}); }
  if (url.pathname === "/test/core-up" && request.method === "POST") { coreDown = false; return json(response, {ok: true}); }
  if (!url.pathname.startsWith(`${prefix}/`)) { response.writeHead(404, securityHeaders); return response.end(); }
  const path = `/${url.pathname.slice(prefix.length + 1)}`;
  // Like the real proxy: a route the browser may not reach is refused before anything answers it.
  if (path.startsWith("/api/") && !browserRouteAllowed(request.method, path.slice("/api".length))) { response.writeHead(404, {...securityHeaders, "content-type": "text/plain; charset=utf-8"}); return response.end("route is not available to the browser\n"); }
  if (request.method === "GET" && path === "/") return asset(response, "index.html", "text/html; charset=utf-8");
  if (request.method === "GET" && path === "/app.js") return asset(response, "app.js", "text/javascript; charset=utf-8");
  if (request.method === "GET" && path === "/app.css") return asset(response, "app.css", "text/css; charset=utf-8");
  if (request.method === "GET" && path === "/browser-presence") return events(request, response, "browser.presence", {});
  if (request.method === "POST" && path === "/browser-session:alive") return json(response, {renew_after_ms:30000});
  if (coreDown && path.startsWith("/api/")) {
    return json(response, {error: {code: "upstream_unavailable", message: "The project room did not return a response."}}, 502, {"X-Teamup-Proxy-Admission": "not-sent"});
  }
  if (path === "/api/v1/room/instructions") {
    roomInstructionCalls.push({method:request.method});
    if (request.method === "GET") return json(response, snapshot.room_instructions);
    if (request.method === "PUT") {
      if (snapshot.caller.role !== "operator") return authError(response,"forbidden",403);
      const input = await body(request);
      roomInstructionCalls.at(-1).body = input;
      if (input.expected_revision !== snapshot.room_instructions.revision) return json(response,{error:{code:"revision_conflict",message:"Room instructions changed elsewhere."}},409);
      if (typeof input.text !== "string" || Buffer.byteLength(input.text,"utf8") > 65536 || (input.text && /^\p{White_Space}+$/u.test(input.text))) return authError(response,"invalid_argument",400);
      snapshot = {...snapshot, through_sequence:snapshot.through_sequence+1, room_instructions:{...snapshot.room_instructions,text:input.text,revision:input.expected_revision+1,author_role:"operator",author_member_id:"human_self",updated_at:now}};
      for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify({sequence:snapshot.through_sequence,event_type:"room.instructions.updated"})}\n\n`);
      return json(response,snapshot.room_instructions);
    }
  }
  if (request.method === "GET" && path === "/api/v1/snapshot") return json(response, snapshot);
  if (request.method === "GET" && path === "/api/v1/project") return json(response, snapshot.project);
  if (request.method === "GET" && path === "/api/v1/config") {
    if (agentsAfterRestart.mode === "500") return json(response, {error:{code:"internal",message:"fixture config read failure"}}, 500);
    if (agentsAfterRestart.mode === "unavailable") return json(response, {error:{code:"config_unavailable"}}, 503, {"X-Teamup-Proxy-Admission":"not-sent"});
    if (agentsAfterRestart.mode === "404") return json(response, {error:{code:"not_found"}}, 404);
    const plugins = {};
    if (agentsAfterRestart.mode !== "absent") {
      const value = agentsAfterRestart.mode === "invalid" ? agentsAfterRestart.stored
        : agentsAfterRestart.mode === "changed" ? agentsAfterRestart.current.value : agentsAfterRestart.value;
      plugins["teamup.session-manager"] = {restart_policy:{default:value}};
    }
    return json(response, {
      revision:"fixture-config-1",
      entries:Object.entries(attachmentLimits).map(([key,value]) => ({key,saved:value,running:value,default:value,start_only:false,applies_at_next_start:false,meaning:"Fixture attachment limit"})),
      templates:{}, plugins
    });
  }
  if (request.method === "GET" && path === "/api/v1/attachments") {
    const order = url.searchParams.get("order"), channel = url.searchParams.get("channel_id") ?? "";
    const limit = Number(url.searchParams.get("limit") ?? 50);
    if (!["size", "newest"].includes(order) || limit < 1 || limit > 100) return json(response, {error: {code: "invalid_request"}}, 400);
    const rows = [...attachmentFiles.values()].filter((item) => !item.removed && (!channel || item.channel_id === channel));
    const key = (item) => order === "size" ? item.size_bytes : item.accepted_sequence;
    rows.sort((a, b) => key(b) - key(a) || b.id.localeCompare(a.id));
    let cursor;
    try { if (url.searchParams.has("cursor")) cursor = JSON.parse(Buffer.from(url.searchParams.get("cursor"), "base64url")); }
    catch { return json(response, {error: {code: "invalid_request"}}, 400); }
    if (cursor && (cursor.order !== order || cursor.channel !== channel)) return json(response, {error: {code: "invalid_request"}}, 400);
    const eligible = cursor ? rows.filter((item) => key(item) < cursor.key || key(item) === cursor.key && item.id < cursor.id) : rows;
    const picked = eligible.slice(0, limit), last = picked.at(-1);
    return json(response, {attachments: picked.map(({bytes, ...entry}) => entry), total_bytes: rows.reduce((total, item) => total + BigInt(item.size_bytes), 0n).toString(),
      total_count: rows.length, next_cursor: eligible.length > picked.length ? Buffer.from(JSON.stringify({order, channel, key: key(last), id: last.id})).toString("base64url") : null});
  }
  if (path.startsWith("/api/v1/attachments/")) {
    const item = attachmentFiles.get(decodeURIComponent(path.split("/").at(-1)));
    if (!item) return json(response, {error: {code: "not_found"}}, 404);
    if (request.method === "DELETE") {
      item.removed = true; item.bytes = undefined;
      history = history.map((message) => ({...message, attachments: message.attachments?.map((file) => file.id === item.id ? {...file, removed: true} : file)}));
      snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
      for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify({sequence: snapshot.through_sequence, event_type: "message.attachment_removed", resource_type: "message", resource_id: item.message_id})}\n\n`);
      const {bytes, ...entry} = item;
      return json(response, {attachment: entry});
    }
    if (item.removed) return json(response, {error: {code: "attachment_removed"}}, 410);
    if (!item.bytes) return json(response, {error: {code: "attachment_file_missing"}}, 404);
    const image = ["image/png", "image/jpeg", "image/gif", "image/webp"].includes(item.media_type);
    const text = item.media_type === "text/plain" || /\.(txt|log)$/i.test(item.file_name);
    response.writeHead(200, {...securityHeaders, "Content-Type": text ? "text/plain; charset=utf-8" : item.media_type,
      "Content-Length": item.bytes.length, "Content-Disposition": `${image || text ? "inline" : "attachment"}; filename*=UTF-8''${encodeURIComponent(item.file_name)}`});
    return response.end(item.bytes);
  }
  if (request.method === "GET" && path === "/api/v1/messages") {
    if (url.searchParams.has("mentions_member_id")) {
      if(failMentionPages>0){failMentionPages--;return json(response,{error:{code:"unavailable",message:"mentions unavailable"}},503);}
      const member = url.searchParams.get("mentions_member_id"), before = Number(url.searchParams.get("at_or_before_sequence") ?? Infinity), limit = Number(url.searchParams.get("limit") ?? 20);
      const eligible = history.filter(message => message.accepted_sequence <= before && (message.mentions ?? []).some(mention => mention.kind === "member" && mention.id === member)).sort((a,b)=>a.accepted_sequence-b.accepted_sequence);
      const messages=eligible.slice(-limit),hasMore=eligible.length>messages.length;
      return json(response,{messages,has_more:hasMore,next_at_or_before_sequence:hasMore?messages[0].accepted_sequence-1:null});
    }
    if (url.searchParams.has("involving_member_id")) {
      const member = url.searchParams.get("involving_member_id");
      const originals = new Map(history.map((message) => [message.id, message]));
      const before = Number(url.searchParams.get("at_or_before_sequence") ?? Infinity);
      const limit = Number(url.searchParams.get("limit") ?? 20);
      const eligible = history.filter((message) => message.accepted_sequence <= before &&
        (message.sender_member_id === member || message.recipient_member_ids.includes(member) ||
          originals.get(message.reply_to_message_id)?.sender_member_id === member))
        .sort((a, b) => a.accepted_sequence - b.accepted_sequence);
      const messages = eligible.slice(-limit), hasMore = eligible.length > messages.length;
      return json(response, {messages, has_more: hasMore, next_at_or_before_sequence: hasMore ? messages[0].accepted_sequence - 1 : null});
    }
    if (url.searchParams.has("q")) {
      const q = url.searchParams.get("q"), channel = url.searchParams.get("channel_id");
      const before = Number(url.searchParams.get("at_or_before_sequence") ?? Infinity), limit = Number(url.searchParams.get("limit") ?? 20);
      searchCalls.push({q, channel, before, limit});
      const eligible = [];
      try {
        for (const message of history) {
          if ((channel && message.channel_id !== channel) || message.accepted_sequence > before) continue;
          const excerpt = searchExcerpt(message.content.text, q);
          if (excerpt) eligible.push({...message, search_excerpt: excerpt});
        }
      } catch (error) { return json(response, {error: {code: "invalid_request", message: error.message}}, 400); }
      eligible.sort((a, b) => a.accepted_sequence - b.accepted_sequence);
      const messages = eligible.slice(-limit), hasMore = eligible.length > messages.length;
      return json(response, {messages, has_more: hasMore, next_at_or_before_sequence: hasMore ? messages[0].accepted_sequence - 1 : null});
    }
    const inChannel = history.filter((message) => message.channel_id === url.searchParams.get("channel_id"));
    // Only the demo room pages its history; the hand-built fixtures keep their
    // historical whole-channel answer.
    const limit = paginate ? Number(url.searchParams.get("limit") ?? 0) : 0;
    const atOrBefore = Number(url.searchParams.get("at_or_before_sequence") ?? Infinity);
    if (!limit) return json(response, {messages: inChannel, has_more: false});
    const eligible = inChannel.filter((message) => message.accepted_sequence <= atOrBefore);
    const page = eligible.slice(-limit);
    const hasMore = eligible.length > page.length;
    return json(response, {messages: page, has_more: hasMore, next_at_or_before_sequence: hasMore ? page[0].accepted_sequence - 1 : null});
  }
  const reactionRoute = /^\/api\/v1\/messages\/([^/]+)\/reactions$/.exec(path);
  if (reactionRoute && request.method === "GET") {
    const message = history.find((item) => item.id === decodeURIComponent(reactionRoute[1]));
    if (!message) return json(response, {error: {code: "not_found"}}, 404);
    const emoji = url.searchParams.get("emoji"), cursor = url.searchParams.get("cursor");
    reactionCalls.push({method: "GET", message_id: message.id, emoji, cursor});
    if (cursor && !emoji && reactionSummaryConflict) { reactionSummaryConflict = false; return json(response, {error: {code: "reactions_changed", message: "reactions changed"}}, 409); }
    if (cursor && emoji && reactionReactorConflict) { reactionReactorConflict = false; return json(response, {error: {code: "reactions_changed", message: "reactions changed"}}, 409); }
    if (emoji) {
      const all = message.reactor_pages?.[emoji] ?? [];
      const index = cursor ? Number(cursor.replace("reactors-", "")) : 0;
      const items = all.slice(index, index + 2), next = index + items.length < all.length ? `reactors-${index + items.length}` : null;
      return json(response, {sequence: message.reactions.sequence, items, next_cursor: next});
    }
    const all = message.all_reactions ?? message.reactions.items;
    const index = cursor ? Number(cursor.replace("emoji-", "")) : 0;
    const items = all.slice(index, index + 2), next = index + items.length < all.length ? `emoji-${index + items.length}` : null;
    return json(response, {sequence: message.reactions.sequence, items, next_cursor: next});
  }
  if (reactionRoute && ["POST", "DELETE"].includes(request.method)) {
    const message = history.find((item) => item.id === decodeURIComponent(reactionRoute[1]));
    if (!message) return json(response, {error: {code: "not_found"}}, 404);
    const input = await body(request), key = request.headers["idempotency-key"] ?? "";
    reactionCalls.push({method: request.method, message_id: message.id, emoji: input.emoji, key});
    const operationKey = `${request.method}:${key}`, prior = reactionOperations.get(operationKey);
    let receipt = prior;
    if (!receipt) {
      const item = message.reactions.items.find((entry) => entry.emoji === input.emoji);
      const add = request.method === "POST";
      const changed = add ? !item?.reacted_by_caller : Boolean(item?.reacted_by_caller);
      if (item && changed) { item.reacted_by_caller = add; item.count += add ? 1 : -1; }
      message.reactions.sequence++;
      receipt = {message_id: message.id, emoji: input.emoji, changed, reactions_sequence: message.reactions.sequence};
      reactionOperations.set(operationKey, receipt);
    }
    if (reactionLose[request.method] > 0) { reactionLose[request.method]--; response.writeHead(200, {...securityHeaders, "Content-Type": "application/json"}); response.write('{"message_id":', () => response.destroy()); return; }
    return json(response, receipt);
  }
  if (request.method === "GET" && path.startsWith("/api/v1/messages/")) {
    const message = history.find((item) => item.id === path.slice("/api/v1/messages/".length));
    if (!message) return json(response, {error: {code: "not_found"}}, 404);
    const copy = structuredClone(message), held = heldReactionReads.at(-1);
    reactionCalls.push({method: "GET_MESSAGE", message_id: message.id, sequence: copy.reactions?.sequence ?? 0});
    if (held?.length === 0) await new Promise((resolve) => held.push(resolve));
    const {all_reactions, reactor_pages, ...wire} = copy;
    return json(response, wire);
  }
  if (request.method === "GET" && /^\/api\/v1\/members\/[^/]+$/.test(path)) {
    const id=decodeURIComponent(path.slice("/api/v1/members/".length));
    const member=members.find(item=>item.id===id);
    if(member)return json(response,member);
    if(id==="human_former"){formerMemberReads++;if(failFormerMemberReads>0){failFormerMemberReads--;return json(response,{error:{code:"unavailable"}},503);}return json(response,{...members[0],id,display_name:"Former Teammate",membership:"dismissed",presence:"offline",last_online_at:now,dismissed_at:now});}
    return json(response,{error:{code:"not_found"}},404);
  }
  // Q&A batches (AT-25): the answerer's queue, submit and withdraw with
  // idempotent replay by key, and scripted outcomes. The mock keeps no rules
  // beyond what a test needs to observe.
  if (request.method === "GET" && path === "/api/v1/members/human_self/question-batches") {
    const state = url.searchParams.get("state") ?? "open";
    const after = Number(url.searchParams.get("after_sequence") ?? 0);
    const limit = Math.min(Number(url.searchParams.get("limit") ?? 50), 100);
    const all = history.filter((message) => message.question_batch?.answerer_member_id === "human_self" && message.question_batch.state === state)
      .sort((left, right) => left.accepted_sequence - right.accepted_sequence);
    const items = all.filter((message) => message.accepted_sequence > after);
    const page = items.slice(0, limit);
    qaLedger.push({operation: "queue", state, after, returned: page.length});
    return json(response, {items: page, next_after_sequence: page.at(-1)?.accepted_sequence ?? after, has_more: items.length > page.length, total: all.length});
  }
  const qaAction = /^\/api\/v1\/messages\/([^/]+)\/question-batch:(submit|withdraw)$/.exec(path);
  if (request.method === "POST" && qaAction) {
    const [, messageID, operation] = [null, decodeURIComponent(qaAction[1]), qaAction[2]];
    const key = request.headers["idempotency-key"] ?? null;
    const text = await new Promise((resolve) => { const chunks = []; request.on("data", (chunk) => chunks.push(chunk)); request.on("end", () => resolve(Buffer.concat(chunks).toString())); });
    const entry = {operation, message_id: messageID, key, body: text, outcome: null, reply_created: false};
    qaLedger.push(entry);
    const fail = (status, code, details = {}) => { entry.outcome = code; return json(response, {error: {code, message: code, details}}, status); };
    const message = history.find((item) => item.id === messageID);
    if (!message?.question_batch) { entry.outcome = "not_found"; return json(response, {error: {code: "not_found", message: "message not found", details: {}}}, 404); }
    const known = key ? qaOperations.get(key) : undefined;
    if (known) { if (known.digest !== text) return fail(409, "idempotency_conflict"); entry.outcome = "replayed"; return json(response, known.result); }
    const stepIndex = qaScript.findIndex((step) => step.operation === operation && (!step.message_id || step.message_id === messageID));
    const step = stepIndex >= 0 ? qaScript.splice(stepIndex, 1)[0] : undefined;
    if (step?.outcome === "hold") await new Promise((resolve) => qaHeld.push(resolve));
    // A reply lost before anything committed: the request arrived, nothing changed, the answer never completes.
    if (step?.outcome === "drop") { entry.outcome = "dropped"; response.writeHead(200, {...securityHeaders, "Content-Type": "application/json"}); response.write('{"message_id":', () => response.destroy()); return; }
    const bump = (event) => { snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1}; const value = {sequence: snapshot.through_sequence, event_type: event, resource_type: "message", resource_id: messageID};
      for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify(value)}\n\n`); return snapshot.through_sequence; };
    const close = (state, patch = {}) => { const sequence = bump("message.question_batch.updated");
      message.question_batch = {...message.question_batch, state, sequence, closed_by_member_id: "human_self", closed_at: now, ...patch}; return sequence; };
    if (step?.outcome === "closed") { const sequence = close(step.state ?? "withdrawn", {closed_by_member_id: message.sender_member_id}); return fail(409, "question_batch_closed", {state: step.state ?? "withdrawn", sequence}); }
    if (step?.outcome === "archived") return fail(409, "channel_archived");
    if (step?.outcome === "invalid") return fail(400, "invalid_request");
    if (step?.outcome === "gone") { history = history.filter((item) => item.id !== messageID); return fail(404, "not_found"); }
    if (message.question_batch.state !== "open") return fail(409, "question_batch_closed", {state: message.question_batch.state, sequence: message.question_batch.sequence});
    let result;
    if (operation === "withdraw") {
      const sequence = close("withdrawn");
      result = {message_id: messageID, state: "withdrawn", sequence};
    } else {
      const sent = JSON.parse(text);
      const answers = message.question_batch.questions.map((question) => { const given = sent.answers.find((item) => item.question_id === question.id);
        return {question_id: question.id, choice_ids: question.choices.filter((choice) => given.choice_ids.includes(choice.id)).map((choice) => choice.id), text: given.text.trim() ? given.text : ""}; });
      const asker = snapshot.members.find((member) => member.id === message.sender_member_id);
      const unavailable = asker?.membership === "dismissed";
      let replyID = null;
      if (!unavailable) {
        replyID = `msg_qa_reply_${history.length + 1}`;
        snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
        const lines = message.question_batch.questions.map((question, index) => { const answer = answers[index];
          const labels = question.choices.filter((choice) => answer.choice_ids.includes(choice.id)).map((choice) => choice.label).join(", ");
          return `${index + 1}. ${question.prompt}\n${labels ? `   Choice: ${labels}\n` : ""}${answer.text ? `   Answer:\n${answer.text}\n` : ""}`; });
        history.push({id: replyID, accepted_sequence: snapshot.through_sequence, sender_member_id: "human_self", channel_id: message.channel_id, recipient_member_ids: [message.sender_member_id],
          content: {format: "text/markdown", text: `Answers to your questions:\n\n${lines.join("\n")}`}, priority: "normal", reply_to_message_id: messageID, created_at: now,
          read_state: [{member_id: message.sender_member_id, state: "unread"}], attachments: [], question_batch: null});
        for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify({sequence: snapshot.through_sequence, event_type: "message.accepted", resource_type: "message", resource_id: replyID})}\n\n`);
        entry.reply_created = true;
      }
      const sequence = close("answered", {answers, reply_status: unavailable ? "asker_unavailable" : "sent", reply_message_id: replyID});
      result = {message_id: messageID, state: "answered", sequence, reply_status: unavailable ? "asker_unavailable" : "sent", reply_message_id: replyID};
    }
    if (key) qaOperations.set(key, {digest: text, result});
    entry.outcome = "committed";
    // A lost reply: the operation committed, but the answer never completes.
    if (step?.outcome === "lose") { response.writeHead(200, {...securityHeaders, "Content-Type": "application/json"}); response.write('{"message_id":', () => response.destroy()); return; }
    return json(response, result);
  }
  if (request.method === "GET" && path === "/api/v1/members/human_self/inbox") return json(response, inbox);
  if (request.method === "POST" && path === "/api/v1/members/human_self/inbox:acknowledge") {
    const {ids} = await body(request);
    mailboxCalls.push({path, ids});
    inbox = {...inbox, notices: inbox.notices.filter((notice) => !ids.includes(notice.id)), messages: inbox.messages.filter((message) => !ids.includes(message.id))};
    return json(response, {items: ids.map((id) => ({id, state: "acknowledged", acknowledged_at: now}))});
  }
  if (request.method === "POST" && path === "/api/v1/session:use") {
    mailboxCalls.push({path});
    response.writeHead(204, securityHeaders); return response.end();
  }
  if (request.method === "PUT" && path === "/api/v1/session/human-status") {
    const choice = await body(request); mailboxCalls.push({path, ...choice});
    const current = snapshot.members.find((member) => member.id === snapshot.caller.member_id).human_status;
    let next = current;
    if (!choice.automatic || (choice.state === "away" && current.state === "available") ||
      (choice.state === "available" && current.state === "away" && current.automatic)) {
      next = {state: choice.state, automatic: choice.state === "away" && choice.automatic, updated_at: new Date().toISOString()};
    }
    const value = structuredClone(snapshot); value.through_sequence++;
    for (const list of [value.members, value.live.members]) for (const member of list) if (member.id === value.caller.member_id) member.human_status = next;
    publishSnapshot(value); return json(response, {human_status: next});
  }
  if (request.method === "GET" && path === "/api/v1/events") {
    events(request, response, "live.snapshot", snapshot.live, recovery.quiet);
    for(const event of recovery.events.filter(e=>e.sequence>Number(url.searchParams.get("after_sequence")??0))){
      const wire=`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`;response.write(wire);if(recovery.duplicate)response.write(wire);
    }
    roomStreams.add(response);
    return;
  }
  if (request.method === "GET" && path === "/api/v1/plugins") return json(response, {plugins: services?.plugins ?? []});
  if (request.method === "GET" && path === "/api/v1/services") return json(response, {services: services?.services ?? []});
  const roomActionsPath = path.match(/^\/api\/v1\/members\/([^/]+)\/room-actions$/);
  if (request.method === "GET" && roomActionsPath) {
    if (roomActionsFail) return json(response,{error:{code:"internal"}},500);
    const cursor = url.searchParams.get("cursor");
    if (!cursor) return json(response, {sent:[{message_id:"msg_070",channel_id:"chn_global",accepted_sequence:71,created_at:conversationTime(1),session_id:null}],
      acknowledged:[{message_id:"msg_069",acknowledged_at:conversationTime(1),session_id:null}],has_more:true,next_cursor:"room-page-2"});
    if (cursor === "room-page-2") return json(response, {sent:[{message_id:"msg_071",channel_id:"chn_global",accepted_sequence:72,created_at:conversationTime(2),session_id:null}],
      acknowledged:[],has_more:false,next_cursor:null});
    return json(response,{error:{code:"invalid_request"}},400);
  }
  if (request.method === "GET" && path === "/api/v1/service-commands") {
    commandRequestCount++;
    const all=services?.commands??[],limit=Number(url.searchParams.get("limit")??100),desc=url.searchParams.get("order")==="desc";
    if(desc){const before=Number(url.searchParams.get("before_creation_sequence")??Infinity),eligible=all.filter(command=>command.creation_sequence<before).sort((a,b)=>b.creation_sequence-a.creation_sequence),commands=eligible.slice(0,limit),has_more=eligible.length>commands.length;return json(response,{commands,through_creation_sequence:all.at(-1)?.creation_sequence??0,has_more,next_before_creation_sequence:has_more?commands.at(-1).creation_sequence:null});}
    const after = Number(url.searchParams.get("after_creation_sequence") ?? 0),eligible=all.filter(command=>command.creation_sequence>after).sort((a,b)=>a.creation_sequence-b.creation_sequence),commands=eligible.slice(0,limit);
    return json(response, {commands, through_creation_sequence: commands.at(-1)?.creation_sequence??after, has_more: eligible.length>commands.length,next_before_creation_sequence:null});
  }
  if (request.method === "GET" && path.startsWith("/api/v1/service-commands/")) {
    commandRequestCount++;
    const command = services?.commands.find((item) => item.command_id === decodeURIComponent(path.split("/").pop()));
    return command ? json(response, {command}) : json(response, {error: {code: "not_found"}}, 404);
  }
  // An ingress ledger: each manager command POST with its idempotency key,
  // the command it created and how its reply ended, so a browser's own
  // resend is told apart from an application retry. Unscripted POSTs answer
  // as before.
  if (request.method === "POST" && path === "/api/v1/services/svc_manager/commands" && services) {
    commandRequestCount++;
    const input = await body(request);
    const entry = {operation_id: input.operation_id, arguments: input.arguments, idempotency_key: request.headers["idempotency-key"] ?? null, command_id: null, reply: null};
    managerPosts.push(entry);
    const index = managerScript.findIndex((step) => step.operation_id === input.operation_id);
    if (index < 0) {
      const command = serviceCommand(input), stored = services.commands.at(-1);
      entry.command_id = command.command_id; entry.reply = "complete";
      if (fixtureRoom || command.state !== stored.state) announceCommand(stored);
      return json(response, {command}, 201);
    }
    const [step] = managerScript.splice(index, 1);
    if (step.hold) await new Promise((resolve) => heldCommands.push(resolve));
    const command = serviceCommand(input);
    entry.command_id = command.command_id;
    if (step.state && step.state !== "succeeded") {
      const terminal = step.state !== "dispatched";
      Object.assign(command, {state: step.state, result: undefined, terminal_at: terminal ? now : undefined, revision: terminal ? 2 : 1,
        terminal_code: step.terminal_code, terminal_summary: step.terminal_summary});
    }
    // A lost response: the command exists, and its reply starts but never
    // completes. Closing only after part of the reply was handed off is
    // meant to stop a browser resend of a request whose connection closed
    // before any reply byte; the test checks what actually arrived.
    if (step.lose) {
      response.writeHead(201, {...securityHeaders, "Content-Type": "application/json"});
      response.write('{"command":', () => { entry.reply = "truncated"; response.destroy(); });
      return;
    }
    entry.reply = "complete";
    if (fixtureRoom) announceCommand(services.commands.at(-1));
    return json(response, {command}, 201);
  }
  if (request.method === "POST" && path === "/api/v1/messages") {
    let input, files = [];
    if (request.headers["content-type"]?.startsWith("multipart/form-data")) {
      const form = await new Request("http://local/messages", {method: "POST", headers: request.headers, body: Readable.toWeb(request), duplex: "half"}).formData();
      input = JSON.parse(await form.get("message").text());
      files = await Promise.all(form.getAll("file").map(async (file) => {
        const bytes = Buffer.from(await file.arrayBuffer());
        return {file_name: file.name, media_type: file.type || "application/octet-stream", size_bytes: bytes.length, sha256: createHash("sha256").update(bytes).digest("hex"), bytes};
      }));
    } else input = await body(request);
    const key = request.headers["idempotency-key"] ?? "";
    const declarations = files.map(({bytes, ...file}) => file);
    messageAttempts.push({key, body: input, ...(files.length ? {files: declarations} : {})});
    const previous = messagesByKey.get(key);
    if (previous && (JSON.stringify(previous.input) !== JSON.stringify(input) || JSON.stringify(previous.files) !== JSON.stringify(declarations))) return json(response, {error: {code: "idempotency_conflict"}}, 409);
    if (!previous) {
      if (files.length > attachmentLimits.max_message_attachments) return json(response, {error: {code: "invalid_request", message: `max_message_attachments is ${attachmentLimits.max_message_attachments}`}}, 400);
      if (files.some((file) => file.size_bytes > attachmentLimits.max_attachment_bytes)) return json(response, {error: {code: "invalid_request", message: `max_attachment_bytes is ${attachmentLimits.max_attachment_bytes}`}}, 400);
      messageAdmissions++; lastMessage = input;
      const messageID = files.length ? `msg_upload_${messageAdmissions}` : "msg_browser";
      const attachments = files.map((file, index) => {
        const id = `att_browser_${messageAdmissions}_${index}`;
        attachmentFiles.set(id, {...file, id, removed: false, message_id: messageID, channel_id: input.channel_id,
          sender_member_id: "human_self", created_at: now, accepted_sequence: snapshot.through_sequence + 1});
        const {bytes, ...metadata} = file; return {...metadata, id, removed: false};
      });
      const message = {id: messageID, accepted_sequence: snapshot.through_sequence + 1, sender_member_id: "human_self", ...input, created_at: now, attachments,
        read_state: input.recipient_member_ids.map((member_id) => ({member_id, state: "unread"}))};
      messagesByKey.set(key, {input, files: declarations, message});
      if (files.length) {
        history.push(message); snapshot = {...snapshot, through_sequence: message.accepted_sequence};
        for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify({sequence: snapshot.through_sequence, event_type: "message.accepted", resource_type: "message", resource_id: message.id})}\n\n`);
      }
    }
    if (holdNextMessageResponse) { holdNextMessageResponse = false; await new Promise((resolve) => heldMessageReleases.push(resolve)); }
    if (loseNextMessageResponse) {
      loseNextMessageResponse = false;
      return json(response, {error: {code: "upstream_unavailable"}}, 502, {"X-Teamup-Proxy-Admission": "unknown"});
    }
    return json(response, {message: messagesByKey.get(key).message, idempotency_replayed: Boolean(previous)}, previous ? 200 : 201);
  }
  if (request.method === "POST" && path === "/api/v1/channels") {
    const input = await body(request);
    lastChannelCreate = {body: input, idempotency_key: request.headers["idempotency-key"] ?? null};
    if (rejectNextChannelCreate) { rejectNextChannelCreate = false; return json(response, {error: {code: "invalid_request", message: "test rejection"}}, 400); }
    publishSnapshot({...snapshot, through_sequence: snapshot.through_sequence + 1,
      channels: [...snapshot.channels, {id: `chn_created_${snapshot.through_sequence + 1}`, name: input.name, description: input.description,
        global: false, status: "active", revision: 1, created_at: now, updated_at: now}]});
    return json(response, snapshot.channels.at(-1), 201);
  }
  // Member administration from the person menu: details, profile, removal.
  const memberPath = path.match(/^\/api\/v1\/members\/([^/:]+)(:dismiss|\/profile|\/dismissal)?$/);
  if (memberPath && !(memberPath[2] === undefined && request.method === "GET")) {
    const [, id, suffix] = memberPath;
    const member = snapshot.members.find((item) => item.id === id);
    if (!member) return json(response, {error: {code: "not_found"}}, 404);
    if (suffix === "/dismissal") return json(response, {dismissal_id: "dsm_demo", member_id: id, kind: "dismiss", created_at: now, options: null, cleanup: {state: "none"}});
    const input = await body(request);
    lastMemberMutation = {path, method: request.method, body: input};
    const changed = suffix === ":dismiss" ? {...member, membership: "dismissed", dismissed_at: now, presence: "offline", revision: member.revision + 1}
      : suffix === "/profile" ? {...member, profile: input.profile, revision: member.revision + 1}
      : {...member, display_name: input.display_name, description: input.description, revision: member.revision + 1};
    const replace = (members) => members.map((item) => item.id === id ? changed : item);
    publishSnapshot({...snapshot, through_sequence: snapshot.through_sequence + 1, members: replace(snapshot.members), live: {...snapshot.live, members: replace(snapshot.live.members)}});
    return json(response, suffix === ":dismiss" ? {dismissal: {dismissal_id: "dsm_demo"}, member: changed} : changed);
  }
  // Channel administration: metadata, cohort and archiving bump the channel
  // revision; instructions have their own revision.
  const channelPath = path.match(/^\/api\/v1\/channels\/([^/:]+)(:archive|\/instructions|\/cohort)?$/);
  if (channelPath && (request.method === "PATCH" || request.method === "PUT" || request.method === "POST")) {
    const [, id, suffix] = channelPath;
    const input = await body(request);
    const channel = snapshot.channels.find((item) => item.id === id);
    if (!channel) return json(response, {error: {code: "not_found"}}, 404);
    const through_sequence = snapshot.through_sequence + 1;
    if (suffix === "/cohort") {
      if (input.expected_revision !== channel.revision) return json(response, {error: {code: "stale_revision"}}, 409);
      const changed = {...channel, revision: channel.revision + 1, updated_at: now};
      const cohort = {channel_id: id, member_ids: input.member_ids};
      publishSnapshot({...snapshot, through_sequence,
        channels: snapshot.channels.map((item) => item.id === id ? changed : item),
        cohorts: [...snapshot.cohorts.filter((item) => item.channel_id !== id), cohort]});
      return json(response, {channel: changed, member_ids: cohort.member_ids});
    }
    if (suffix === "/instructions") {
      const instruction = {channel_id: id, text: input.text, revision: input.expected_revision + 1, author_role: "operator", author_member_id: "human_self", updated_at: now};
      publishSnapshot({...snapshot, through_sequence, instructions: [...snapshot.instructions.filter((item) => item.channel_id !== id), instruction]});
      return json(response, {instruction});
    }
    const changed = suffix === ":archive" ? {...channel, status: "archived", archived_at: now, revision: channel.revision + 1}
      : {...channel, name: input.name, description: input.description, revision: channel.revision + 1};
    publishSnapshot({...snapshot, through_sequence, channels: snapshot.channels.map((item) => item.id === id ? changed : item)});
    return json(response, {channel: changed});
  }
  response.writeHead(404, securityHeaders); response.end();
}).listen(port, "127.0.0.1");

// The demo session manager (null outside the demo room): its plugins,
// service, worker bindings and the commands the browser submitted. Every
// command succeeds at once and applies its effect to the bindings.
let services = null;
// The real core announces each command's state on the durable stream as `service.command.<state>`, and the Web UI follows that
// stream instead of polling the commands page while it is connected. The fixture does the same for the commands the browser did
// not wait on itself: one a test submitted straight to the room (an external CLI write), and a worker list that was answered as
// still queued and is terminal by now.
function announceCommand(stored) {
  setTimeout(() => {
    snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
    const event = {sequence: snapshot.through_sequence, event_type: `service.command.${stored.state}`, resource_type: "service_command", resource_id: stored.command_id, resource_revision: stored.revision};
    for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);
  }, 0);
}
function serviceCommand(input) {
  const args = input.arguments ?? {};
  const index = services.bindings.findIndex((item) => item.binding_id === args.binding_id);
  const current = services.bindings[index];
  const change = (extra) => { services.bindings[index] = {...current, ...extra, revision: current.revision + 1}; return services.bindings[index]; };
  let result;
  let failure;
  switch (input.operation_id) {
    case "worker.list": result = {bindings: services.bindings, next_cursor: null}; break;
    case "worker.spawn-options": result = services.spawnOptions; break;
    case "worker.enroll-candidates": {
      // Pages keyed by app, then by cursor ("" for the first page).
      const pages = (candidatePages ?? defaultCandidatePages)[args.harness_id];
      const page = pages?.[args.cursor ?? ""];
      if (!page) failure = {terminal_code: "unsupported_operation", terminal_summary: "listing existing conversations is not supported for this app yet"};
      else if (page.fail) failure = {terminal_code: "provider_unavailable", terminal_summary: page.fail};
      else result = {harness_id: args.harness_id, observed_at: now, ...page};
      break;
    }
    case "worker.inspect": result = {...current, adapter_id: services.adapters[current.member_id], native_conversation_id: `native-${current.member_id}`,
      availability: {code: current.availability_code, observed_at: current.availability_observed_at, summary: "ready"},
      requested_settings: {model: null, reasoning_effort: null}, effective_settings: {model: "unknown", reasoning_effort: "unknown"},
      timestamps: {created_at: current.created_at, last_online_at: current.updated_at}}; break;
    case "worker.configure-options": result = {requested: null, effective: null, models: [{model: "opencode/big-pickle", display_name: "Big Pickle", reasoning_efforts: ["low", "high"]}]}; break;
    case "worker.configure": {
      const model = args.model === "opencode/alias" ? "opencode/canonical" : args.model;
      const effective_settings = {model, reasoning_effort: args.reasoning_effort || null, observed_at: "2026-10-12T12:01:00Z"};
      result = {binding_id: current.binding_id, revision: current.revision + 1, effective_settings};
      change({effective_settings});
      break;
    }
    case "worker.turns": result = {binding_id: args.binding_id, turns: conversationEntries.flatMap((entry) => entry.turns).slice(0, args.limit ?? 20), next_cursor: null}; break;
    case "worker.conversation": {
      const older = args.cursor === "older";
      if (longConversation && args.binding_id === "bnd_01JWORKER1OPENCODE000000000") {
        const offset = Number(String(args.cursor ?? "long:0").split(":")[1] ?? 0), page = longEntries().slice(offset, offset + 20);
        result = {binding_id: args.binding_id, entries: page, history: {available: true}, next_cursor: offset + 20 < longEntries().length ? `long:${offset + 20}` : null};
        break;
      }
      result = {binding_id: args.binding_id, entries: older ? [{source:"native_only",trigger:"self",turns:[],native:nativeTurn("native_old",[
        {id:"old_reply",kind:"assistant",text:{text:"An older native reply",truncated:false,bytes:21}}
      ]),disposition:"completed",notes:[],at:conversationTime(-20)}] : conversationEntries,
        history:{available: args.binding_id !== "bnd_01JWORKER2CLAUDE00000000000", ...(args.binding_id === "bnd_01JWORKER2CLAUDE00000000000" ? {unavailable:{code:"worker_not_running",summary:"native history available while the worker is running"}} : {})},
        next_cursor: older ? null : "older"};
      break;
    }
    case "worker.conversation-item": result = {binding_id: args.binding_id, turn_key: args.turn_key,
      item:{id:args.item_id,kind:"assistant",text:{text:"The checklist is complete and every required gate passed.",truncated:false,bytes:58}},too_large:null,unavailable:null}; break;
    case "worker.processes": {
      const row=(pid,argv,relation="descendant",klass="process")=>({pid,start_time:"2026-10-12T11:50:00Z",elapsed_seconds:600,argv:{text:argv,truncated:false,full_bytes:argv.length},cwd:{text:"/work/agent-teamup",truncated:false,full_bytes:18},relation,class:klass});
      if(processPageMode==="real"){
        const real=(pid,argv,relation="descendant",klass="process",elapsed=5400)=>({pid,start_time:"2026-10-12T10:30:00Z",elapsed_seconds:elapsed,argv:{text:argv,truncated:argv.length>200,full_bytes:argv.length},cwd:{text:longCwd,truncated:false,full_bytes:longCwd.length},relation,class:klass});
        result={scan_id:"scan-real",scanned_at:"2026-10-12T11:59:40Z",os:"linux",baseline_version:"opencode-1",rows:[real(401,longArgv),real(402,"node /home/hooman/Documents/Project/agent-teamup/plugins/webui/node_modules/vitest/vitest.mjs run --reporter=verbose","descendant","process",900),real(403,"go test -count=1 -run TestEverythingInTheWorld ./internal/connectors/...","descendant","process",300),
          real(404,"python3 -m http.server 8000 --directory /tmp/very-long-directory-name-for-a-scratch-server","escaped","process",86400),real(405,"/usr/bin/tail -f /var/log/some/long/path/to/a/logfile-with-a-long-name-0123456789.log","descendant","unclassified",7200),real(406,"sleep 3600","descendant","process",60),
          real(407,"opencode helper --stdio","descendant","helper",5400)],unreadable:0,totals:{processes:5,unclassified:1,helpers:1},next_cursor:null,has_more:false,classification_summary:"1 process escaped its worker and is still running"};break;
      }
      if(processPageMode==="many"){
        // Ten non-helper processes with long command lines: the expanded list alone is taller than a phone screen.
        const long=(index)=>`node /home/hooman/Documents/Project/agent-teamup/plugins/webui/node_modules/vitest/vitest.mjs run --reporter=verbose --testNamePattern=case-${index} ${"--flag-with-a-long-name ".repeat(8)}`;
        result={scan_id:"scan-many",scanned_at:"2026-10-12T11:59:40Z",os:"linux",baseline_version:"opencode-1",rows:Array.from({length:10},(_,index)=>row(500+index,long(index))),unreadable:0,
          totals:{processes:10,unclassified:0,helpers:0},next_cursor:null,has_more:false};break;
      }
      const second=args.cursor==="process-page-2";
      const oversized=processPageMode==="oversized"&&!second;
      result={scan_id:`scan-demo-${processGeneration}`,scanned_at:new Date().toISOString(),os:"linux",baseline_version:"opencode-1",rows:oversized?[]:second?[row(303,"vite --host")]:[row(301,processGeneration===1?"go test ./...":"python latest.py"),row(302,"opencode helper","descendant","helper")],unreadable:2,
        totals:{processes:2,unclassified:0,helpers:1},next_cursor:second?null:"process-page-2",has_more:!second,...(oversized?{too_large:{bytes:262144,budget:196608}}:{})};break;
    }
    case "worker.message": {
      const id = `trn_direct_${++directCounter}`;
      const turn = logTurn(id,{state:"pending",disposition:"",ended_at:undefined,started_at:undefined,submitted_at:undefined,text_bytes:Buffer.byteLength(args.text ?? ""),display_text:{text:args.text ?? "",truncated:false,bytes:Buffer.byteLength(args.text ?? "")}});
      conversationEntries.unshift({source:"log_only",trigger:"direct",turns:[turn],native:null,notes:[],at:turn.created_at});
      result={binding_id:args.binding_id,turn,replayed:false}; break;
    }
    case "worker.message-cancel": {
      const entry=conversationEntries.find((value)=>value.turns.some((turn)=>turn.turn_id===args.turn_id));const turn=entry?.turns.find((value)=>value.turn_id===args.turn_id);
      if(turn)Object.assign(turn,{state:"cancelled_before_submit",disposition:"cancelled",reject_reason:"cancelled_by_author",ended_at:conversationTime(3)});
      result={turn}; break;
    }
    case "worker.message-steer": {
      // The frozen shape (AT-71 §5.3): {turn_id, idempotency_key}; only the FIFO head waiting row is steerable.
      const waiting = conversationEntries.filter((value) => value.native === null && value.turns.some((turn) => turn.state === "pending"));
      const head = waiting.at(-1);
      const entry = conversationEntries.find((value) => value.turns.some((turn) => turn.turn_id === args.turn_id));
      const turn = entry?.turns.find((value) => value.turn_id === args.turn_id);
      if (steerMode === "stale") {
        const stale = services.bindings.findIndex((item) => item.member_id === "mem_worker1");
        services.bindings[stale] = {...services.bindings[stale], conversation_capabilities: {steer: false}, revision: services.bindings[stale].revision + 1};
        failure = {terminal_code: "steer_not_offered", terminal_summary: "this worker does not offer steer"};
      } else if (!turn || turn.state !== "pending" || head !== entry) failure = {terminal_code: "not_steerable", terminal_summary: "only the first waiting message can be steered"};
      else if (steerMode === "missed") failure = {terminal_code: "steer_missed", terminal_summary: "the turn ended first"};
      else {
        const running = conversationEntries.find((value) => value.native?.running);
        Object.assign(turn, {state: "submitted", delivery: "admitted", submitted_at: conversationTime(9), ...(running ? {steered_into: running.native.key} : {})});
        if (running) {
          running.native.items.push({id: `steer_${turn.turn_id}`, kind: "prompt", text: {text: "[Teamup direct message chat_steer from Hooman]\n" + turn.display_text.text, truncated: false, bytes: 80}, display_text: turn.display_text});
          running.turns.push(turn);
          conversationEntries.splice(conversationEntries.indexOf(entry), 1);
        }
        result = {turn, steered_into: running?.native.key ?? null};
      }
      break;
    }
    case "worker.message-resend": {
      const old=conversationEntries.find((value)=>value.turns.some((turn)=>turn.turn_id===args.turn_id));if(old)old.turns[0].delivery="";
      const turn=logTurn(`trn_resent_${++directCounter}`,{state:"pending",disposition:"",ended_at:undefined,started_at:undefined,submitted_at:undefined,display_text:old?.turns[0].display_text});
      conversationEntries.unshift({source:"log_only",trigger:"direct",turns:[turn],native:null,notes:[],at:turn.created_at});result={turn};break;
    }
    case "worker.message-discard": {const entry=conversationEntries.find((value)=>value.turns.some((turn)=>turn.turn_id===args.turn_id));if(entry)entry.turns[0].delivery="";result={turn:entry?.turns[0]};break;}
    case "controller.pause": result = change({pause_state: "paused", controller_state: "none", turn_state: "idle", attachment_state: "offline"}); break;
    case "controller.acquire": result = change({pause_state: "none", controller_state: "ready", turn_state: "idle", attachment_state: "online"}); break;
    default: result = current ? change({}) : {};
  }
  const sequence = services.commands.length + 1;
  const command = {creation_sequence: sequence, command_id: `cmd_demo_${sequence}`, service_id: "svc_manager", operation_id: input.operation_id,
    operation_version: services.services[0].operations.find((item) => item.id === input.operation_id)?.version ?? 1,
    destructive: services.services[0].operations.find((item) => item.id === input.operation_id)?.destructive ?? false,
    arguments: args, requester_role: "operator", state: failure ? "failed" : "succeeded", revision: 2, created_at: now, updated_at: now, terminal_at: now,
    ...(failure ?? {result})};
  services.commands.push(command);
  // A real service may answer a worker list as still queued; the browser
  // then observes the command until it is terminal.
  if (queueNextList && input.operation_id === "worker.list") {
    queueNextList = false;
    return {...command, state: "dispatched", revision: 1, terminal_at: undefined, result: undefined};
  }
  return command;
}
let managerScript = [];
let processGeneration = 1;
let processPageMode = "normal";
let qaScript = [];
let qaLedger = [];
let qaOperations = new Map();
const qaHeld = [];
let managerPosts = [];
const heldCommands = [];
let queueNextList = false;
let candidatePages;
let directCounter = 0;
const conversationTime = (minute) => new Date(Date.UTC(2026, 9, 12, 11, minute)).toISOString().replace(".000", "");
const logTurn = (id, extra = {}) => ({turn_id:id,trigger:"direct",author_member_id:"human_self",state:"ended",disposition:"completed",control_events:[],text_bytes:18,
  created_at:conversationTime(0),submitted_at:conversationTime(0),started_at:conversationTime(1),ended_at:conversationTime(2),...extra});
const nativeTurn = (key, items) => ({key,native_turn_id:key,inputs:[],items,started_at:conversationTime(1),ended_at:conversationTime(2),running:false});
let conversationEntries = [];
function addRunningEntry(long = false) {
  const turn = logTurn("trn_demo_running", {state:"submitted",disposition:"",ended_at:undefined,created_at:conversationTime(7),submitted_at:conversationTime(7),started_at:conversationTime(8)});
  conversationEntries.unshift({source:"joined",trigger:"direct",turns:[turn],native:{...nativeTurn("native_running",[
    {id:"run_prompt",kind:"prompt",text:{text:"raw",truncated:false,bytes:3},display_text:{text:"Run the long migration",truncated:false,bytes:22}},
    {id:"run_reply",kind:"assistant",text:{text:"Starting the **migration** now.\n\n<b>not bold</b>",truncated:false,bytes:50}},
    {id:"run_tool",kind:"tool",live:true,tool:{name:"bash",status:"running",arguments:{text:long?`./migrate --all ${"--with-a-very-long-option-name ".repeat(20)}`:"./migrate --all",truncated:false,bytes:15}}}]),running:true,started_at:conversationTime(8),ended_at:undefined},notes:[],at:conversationTime(8)});
}
let longConversation = false;
let longCount = 40;
// With shaped, every turn is a question and an answer, so every turn carries two hidden speaker labels.
let longShaped = false;
let steerMode = "accept";
let roomActionsFail = false;
// A long history for the paging checks: forty small turns, newest first, each with a reply long enough to scroll.
const longEntries = () => Array.from({length: longCount}, (_, index) => {
  const number = longCount - index;
  const prompt = longShaped ? [{id:`long_prompt_${number}`,kind:"prompt",text:{text:`raw prompt ${number}`,truncated:false,bytes:12},display_text:{text:`Question ${number}: what is the state of item ${number}?`,truncated:false,bytes:48}}] : [];
  return {source:"native_only",trigger:longShaped?"direct":"self",turns:[],native:nativeTurn(`native_long_${number}`,[...prompt,{id:`long_reply_${number}`,kind:"assistant",text:{text:`Long history reply ${number}\n\nA second paragraph so the row has some height.`,truncated:false,bytes:70}}]),
    disposition:"completed",notes:[],at:conversationTime(-100 + number)};
});
function resetConversation() {
  directCounter = 0;
  longConversation = false;
  longCount = 40;
  longShaped = false;
  steerMode = "accept";
  roomActionsFail = false;
  conversationEntries = [
    {source:"joined",trigger:"direct",turns:[logTurn("trn_demo_done")],native:nativeTurn("native_demo",[
      {id:"prompt_demo",kind:"prompt",text:{text:"[Teamup direct message chat_demo from Hooman]\nReview the release checklist",truncated:false,bytes:72},display_text:{text:"Review the release checklist",truncated:false,bytes:28}},
      {id:"tool_demo_1",kind:"tool",tool:{name:"bash",status:"completed",exit_code:0,arguments:{text:"go test ./...",truncated:false,bytes:13},result:{text:"ok  \tteamup\t0.4s",truncated:false,bytes:18}}},
      {id:"tool_demo_2",kind:"tool",tool:{name:"read_file",status:"completed",arguments:{text:"CHECKLIST.md",truncated:false,bytes:12},result:{text:"all items checked",truncated:false,bytes:17}}},
      {id:"reply_demo",kind:"assistant",text:{text:"The checklist is complete…",truncated:true,bytes:64}}
    ]),disposition:"completed",notes:[],at:conversationTime(2)},
    {source:"log_only",trigger:"direct",turns:[logTurn("trn_demo_uncertain",{state:"submitted",disposition:"",delivery:"uncertain",ended_at:undefined,display_text:{text:"Please double check the rollout",truncated:false,bytes:31}})],native:null,notes:[],at:conversationTime(0)}
  ];
}
resetConversation();
const defaultCandidatePages = {
  codex: {"": {conversations: [
    {native_conversation_id: "019a3f12-0000-7000-8000-000000000001", title: "Fix the flaky attachment test", updated_at: now, state: "adoptable", member_id: null},
    {native_conversation_id: "019a3f12-0000-7000-8000-000000000002", title: "", updated_at: now, state: "adoptable", member_id: null},
    {native_conversation_id: "019a3f12-0000-7000-8000-000000000003", title: "Owner notes round four", updated_at: now, state: "in_room", member_id: "mem_codex"},
    {native_conversation_id: "019a3f12-0000-7000-8000-000000000004", title: "Old migration spike", updated_at: now, state: "removed", member_id: null}],
    next_cursor: null}},
  copilot: {"": {conversations: [
    {native_conversation_id: "1ab90560-6fa2-4d64-a7d8-ef307056ad7a", title: "Call the status tool from the teamup MCP", updated_at: now, state: "adoptable", member_id: null}],
    next_cursor: null}},
  opencode: {"": {conversations: [], next_cursor: null}}
};

let paginate = false;
/** The `real` seed (UI-7): the demo room made awkward, with a running conversation and one queued message. */
function seedReal() {
  seedDemo();
  const room = realRoom();
  services = {...room.runtime, commands: []};
  publishSnapshot(room.snapshot);
  history = room.history;
  inbox = room.inbox;
  attachmentFiles = new Map(room.attachments.map(({base64, ...entry}) => [entry.id, {...entry, bytes: Buffer.from(base64, "base64")}]));
  processPageMode = "real";
  addRunningEntry();
  const queued = logTurn("trn_real_queued", {state:"pending",disposition:"",ended_at:undefined,started_at:undefined,submitted_at:undefined,created_at:conversationTime(9),text_bytes:46,
    display_text:{text:"After that, please run the full gate once more.",truncated:false,bytes:46}});
  conversationEntries.unshift({source:"log_only",trigger:"direct",turns:[queued],native:null,notes:[],at:conversationTime(9)});
}
function seedDemo() {
  paginate = true;
  const room = demoRoom();
  services = {...room.runtime, commands: []};
  publishSnapshot(room.snapshot);
  history = room.history;
  inbox = room.inbox;
}
if (process.argv.includes("--seed") && process.argv[process.argv.indexOf("--seed") + 1] === "demo") seedDemo();
if (process.argv.includes("--seed") && process.argv[process.argv.indexOf("--seed") + 1] === "real") seedReal();
