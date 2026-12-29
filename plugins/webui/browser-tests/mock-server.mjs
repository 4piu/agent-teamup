import {appendFileSync, createReadStream} from "node:fs";
import {createServer} from "node:http";
import {Readable} from "node:stream";
import {createHash} from "node:crypto";
import {fileURLToPath} from "node:url";
import {dirname, join} from "node:path";
import {demoRoom, realRoom} from "./demo-room.mjs";
import {readmeNow, readmeRoom} from "./readme-room.mjs";
import {searchMessage} from "./mock-search.mjs";
import {pagepathsRoom, unreadSummary} from "./pagepaths-fixture.mjs";
import {browserCatalogAllowed, browserRouteAllowed} from "./mock-allowlist.mjs";
import {memberHoverFixture} from "./member-hover-fixture.mjs";

const root = dirname(dirname(fileURLToPath(import.meta.url)));
const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4179);
const origin = `http://${process.env.TEAMUP_MOCK_HOST ?? "127.0.0.1"}:${port}`;
const acceptedOrigins = new Set([origin, `http://insecure-http.test:${port}`, `http://phone-layout.test:${port}`]);
const originAllowed = request => acceptedOrigins.has(request.headers.origin);
const prefix = "/test-launch";
const now = "2026-09-21T12:00:00Z";
// catalog's server timestamps and pairing issue/expiry share its page clock.
let fixtureClock;
const clockNow = () => fixtureClock ?? Date.now();
const clockStamp = () => new Date(clockNow()).toISOString();
const defaultAttachmentLimits = {max_message_bytes: 16384, max_attachment_bytes: 25 * 1024 * 1024, max_message_attachments: 10};
let attachmentLimits = {...defaultAttachmentLimits};
let attachmentFiles = new Map();
const members = [
  {id: "human_self", kind: "human", display_name: "Local Boss", membership:"active",presence:"online",runtime: null, activity:null,worker:null,last_online_at:now,control_mode:null,avatar_seed:null,revision:1,created_at:now,updated_at:now},
  {id: "human_peer", kind: "human", display_name: "Remote Boss", membership:"active",presence:"offline",runtime: null, activity:null,worker:null,last_online_at:now,control_mode:null,avatar_seed:null,revision:1,created_at:now,updated_at:now}
];
const live = {members: structuredClone(members), runtime: {state: "ready"}};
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
// coreDown models the room having stopped behind the Web UI proxy: every
// API request fails as the proxy reports it, and open streams end.
let coreDown = false;
function stopCore(runtimeState) {
  coreDown = true;
  recovery.recording = true;
  for (const response of roomStreams) {
    if (runtimeState) response.end(`event: live.runtime\ndata: ${JSON.stringify({state: runtimeState})}\n\n`);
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
// PAGESCALE fixture: every read the page makes of messages and the inbox, and an
// inbox derived from the messages' read state (paged by after_sequence).
let readLog = [];
// PAGESCALE: every read of messages, the inbox and every event stream open, with the answer's message IDs, status and
// start / completion times, kept in memory (/test/read-trace) and appended to PAGESCALE_READS_FILE as it happens.
const readsFile = process.env.PAGESCALE_READS_FILE ?? "";
let readTrace = [], traceSeq = 0;
const keep = line => { if (readsFile) appendFileSync(readsFile, JSON.stringify(line) + "\n"); };
function traceRead(request, response, url, path) {
  const entry = {id: ++traceSeq, method: request.method, path, query: url.search, cookie: createHash("sha1").update(request.headers.cookie ?? "").digest("hex").slice(0, 8), start: Date.now()};
  readTrace.push(entry); keep({phase: "start", ...entry});
  if (path === "/api/v1/events") { response.on("close", () => keep({phase: "close", id: entry.id, at: Date.now()})); return; }
  const chunks = [], write = response.write.bind(response), end = response.end.bind(response);
  response.write = (chunk, ...rest) => { if (chunk && typeof chunk !== "function") chunks.push(Buffer.from(chunk)); return write(chunk, ...rest); };
  response.end = (chunk, ...rest) => { if (chunk && typeof chunk !== "function") chunks.push(Buffer.from(chunk)); return end(chunk, ...rest); };
  response.on("finish", () => {
    entry.end = Date.now(); entry.status = response.statusCode;
    try {
      const body = JSON.parse(Buffer.concat(chunks).toString("utf8"));
      entry.ids = (body.messages ?? body.items ?? body.attachments ?? (body.id ? [body] : [])).map(m => m.id); entry.hasMore = Boolean(body.has_more);
    } catch { entry.ids = []; }
    keep({phase: "done", ...entry});
  });
}
let pagepaths = false;
let pagepathsHold = false;
let derivedInbox = false;
// When on, a plain send is kept in the room like one with files (other suites keep the old behaviour).
let persistSends = false;
function derivedInboxPage(url) {
  const after = Number(url.searchParams.get("after_sequence") ?? 0), limit = Math.min(Number(url.searchParams.get("limit") ?? 100), 100);
  const unseen = history.filter(m => (m.read_state ?? []).some(r => r.member_id === "human_self" && r.seen_at === null)).sort((x, y) => x.accepted_sequence - y.accepted_sequence);
  const rest = unseen.filter(m => m.accepted_sequence > after), page = rest.slice(0, limit);
  return {messages: page, has_more: rest.length > page.length, next_after_sequence: page.at(-1)?.accepted_sequence ?? after,
    unseen_total: unseen.length, unseen_urgent: unseen.filter(m => m.priority === "urgent").length};
}
let mailboxCalls = [];
let searchCalls = [];
function emptyInbox() { return {messages: [], has_more: false, next_after_sequence: 0, unseen_total: 0, unseen_urgent: 0}; }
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

let sidebarOrder = {revision: 0, channels: [], members: []}; let sidebarOrderPuts = []; let sidebarOrderFailNext;
let projectDisplayName = null;
let formerMemberReads = 0, failFormerMemberReads = 0;
let failMentionPages = 0;
let agentsAfterRestart = {mode:"valid",value:"last_state",source:"default"};
let agentsRestartPuts = [], agentsConfigRevision = 1;
let commandRequestCount=0;
const roomStreams = new Set();

const securityHeaders = {
  "Cache-Control": "no-store",
  "Content-Security-Policy": "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; object-src 'none'; worker-src 'none'",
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
function localeAsset(response, route) {
  const match = /^\/?locales\/([^/]+)$/.exec(route);
  if (!match || !browserCatalogAllowed(`/locales/${match[1]}`)) return false;
  response.writeHead(200, {...securityHeaders, "Content-Type": "application/json"});
  createReadStream(join(root, "frontend", "src", "locales", match[1])).pipe(response);
  return true;
}
function events(request, response, event, value, quiet = false) {
  response.writeHead(200, {...securityHeaders, "Content-Type": "text/event-stream", "X-Accel-Buffering": "no"});
  response.flushHeaders();
  if (!quiet) response.write(`event: ${event}\ndata: ${JSON.stringify(value)}\n\n`);
  response.cookieHeader = request.headers.cookie ?? "";
  response.eventURL = request.url;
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
const memberHover = memberHoverFixture(() => snapshot, value => publishSnapshot(value));
function publishSnapshot(value, notify = true) {
  for(const list of [value.members,value.live?.members])for(const member of list??[]) {
    if(member.avatar_seed===undefined)member.avatar_seed=null;
    if(member.avatar_family===undefined)member.avatar_family=null;
    // WORKERVIEW's live worker document requires an explicit null when idle.
    // Older test controls construct reports without this new projection field.
    if(member.worker&&typeof member.worker==="object"&&member.worker.activity===undefined)member.worker.activity=null;
  }
  const before = new Map((snapshot.live?.members ?? []).map((member) => [member.id, JSON.stringify(member)]));
  snapshot = value;
  if (!notify) return;
  const changed = (snapshot.live?.members ?? []).filter((member) => before.get(member.id) !== JSON.stringify(member));
  for (const response of roomStreams) {
    if (response.destroyed || response.writableEnded) { roomStreams.delete(response); continue; }
    for (const member of changed) response.write(`event: live.member\ndata: ${JSON.stringify(member)}\n\n`);
    response.write(`event: durable.event\ndata: ${JSON.stringify({sequence: snapshot.through_sequence, event_type: "channel.updated"})}\n\n`);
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
    path: `${publicPrefix}c/${authNamespace}/`, clients: [], revision: 1, default_expire_after_days: null, failures: 0, code: "ABCD1234", expires_at: new Date(clockNow() + 600000).toISOString()});
  return authProjects.get(publicPrefix);
}
function authExpiresAt(row) {return row.expire_after_days === null ? null : new Date(Date.parse(row.last_activated_at) + row.expire_after_days * 86400000).toISOString();}
function authView(project, id) {return {revision: project.revision, default_expire_after_days: project.default_expire_after_days, current_client_id: id, clients: project.clients.map(({credential, csrf, activated, streams, ...row}) => ({...row, state: "active", expires_at: authExpiresAt(row)}))};}
function authError(response, code, status = 401, extra = {}) {return json(response, {error: {code, message: code === "expired" ? "This browser was unused too long and must be paired again." : code === "activation_required" ? "Open the project page in this browser again." : "This browser is not trusted for this project.", ...extra}}, status);}
function authDrop(project, client, except) {project.clients = project.clients.filter(row => row !== client);project.revision++;for (const stream of client.streams) if (stream !== except) stream.end();}
// Test clients close their connections at teardown. Avoid an idle socket close
// racing a control probe after a long keyboard-only walk.
createServer({keepAliveTimeout: 0}, async (request, response) => {
  const url = new URL(request.url ?? "/", origin);
  if (url.pathname === "/test/clock" && request.method === "POST") {
    const input = await body(request);
    const time = Date.parse(input.time);
    if (!Number.isFinite(time)) return json(response, {error:"invalid fixture clock"}, 400);
    fixtureClock = time; return json(response, {time:clockStamp()});
  }
  if (url.pathname === "/test/auth") {
    const project = authProject(url.searchParams.get("prefix") ?? undefined);
    if (request.method === "POST") {
      const change = await body(request);
      if (change.prefix) authProject(change.prefix);
      if (change.restart) for (const client of project.clients) {client.activated = false;for (const stream of client.streams) stream.end();}
      if (change.expire) {const client = project.clients.find(row => row.id === change.expire);if (client) {client.last_activated_at = "2000-01-01T00:00:00Z";client.expire_after_days = 1;}}
      if (change.code_remaining_ms !== undefined) project.expires_at = new Date(clockNow() + change.code_remaining_ms).toISOString();
    }
    return json(response, {project_id: project.project_id, public_prefix: project.public_prefix, path: project.path, code: project.code, calls: authCalls, view: authView(project, "")});
  }
  // Read-only browser-test observation: actual open responses, including reload teardown.
  if (url.pathname === "/test/event-streams" && request.method === "GET") return json(response, {urls:[...roomStreams].filter(stream=>!stream.destroyed&&!stream.writableEnded).map(stream=>stream.eventURL)});
  if (url.pathname === "/test/reset" && request.method === "POST") {fixtureClock = undefined;for (const project of authProjects.values()) for (const client of project.clients) for (const stream of client.streams) stream.end();authProjects = new Map();authCalls = [];authCounter = 0;}
  let fixtureRoom = false;
  if (url.pathname.startsWith("/test/room/")) {fixtureRoom = true;url.pathname = "/test-launch/" + url.pathname.slice("/test/room/".length);}
  if (!url.pathname.startsWith("/test/") && url.pathname !== "/health" && !fixtureRoom) {
    const project = [...authProjects.values(), authProject()].sort((a,b) => b.public_prefix.length - a.public_prefix.length).find(item => url.pathname.startsWith(item.public_prefix));
    if (!project) {response.writeHead(404, securityHeaders);return response.end();}
    const publicRoute = url.pathname.slice(project.public_prefix.length);
    authCalls.push({method: request.method, path: url.pathname, time: clockStamp()});
    if (request.method === "GET" && publicRoute === "entry") return json(response, {project_id: project.project_id, public_prefix: project.public_prefix});
    if (request.method === "GET" && ["", "app.js", "app.css"].includes(publicRoute)) return asset(response, publicRoute || "index.html", publicRoute === "app.js" ? "text/javascript; charset=utf-8" : publicRoute === "app.css" ? "text/css; charset=utf-8" : "text/html; charset=utf-8");
    if (request.method === "GET" && localeAsset(response, publicRoute)) return;
    if (request.method === "POST" && publicRoute === "pair") {
      if (!originAllowed(request) || !request.headers["content-type"]?.startsWith("application/json")) return authError(response, "forbidden", 403);
      const input = await body(request);
      if (!trimAuthName(input.name) || [...trimAuthName(input.name)].length > 128 || /\p{Cc}/u.test(input.name)) return json(response, {error:{code:"invalid_request",message:"Enter a browser name of 1–128 characters."}},400);
      if (project.failures >= 10) return authError(response,"pairing_locked",429,{reset_at:project.expires_at});
      if (String(input.code).replace(/[ -]/g, "").toUpperCase() !== project.code) {project.failures++;return json(response,{error:{code:"pairing_code_invalid",message:"That pairing code is not correct."}},403);}
      const n = ++authCounter, id = `wcl_${n.toString(16).padStart(32,"0")}`, credential = `fixture-credential-${n}`, stamp = clockStamp();
      project.clients.push({id,name:trimAuthName(input.name),credential,csrf:`csrf-${n}`,activated:false,streams:new Set(),created_at:stamp,last_activated_at:stamp,last_used_at:stamp,expire_after_days:project.default_expire_after_days});project.revision++;
      project.code = String(n).padStart(8,"0");
      return json(response,{client_id:id,authenticated_path:project.path},200,{"Set-Cookie":`teamup_fixture=${id}.${credential}; Path=${project.path}; HttpOnly; SameSite=Strict; Max-Age=34560000`});
    }
    if (!url.pathname.startsWith(project.path)) {response.writeHead(404,securityHeaders);return response.end();}
    const local = url.pathname.slice(project.path.length);
    if (request.method === "GET" && ["", "app.js", "app.css"].includes(local)) return asset(response, local || "index.html", local === "app.js" ? "text/javascript; charset=utf-8" : local === "app.css" ? "text/css; charset=utf-8" : "text/html; charset=utf-8");
    if (request.method === "GET" && localeAsset(response, local)) return;
    if (local === "entry") {response.writeHead(404,securityHeaders);return response.end();}
    const cookie = (request.headers.cookie ?? "").split(/;\s*/).find(value => value.startsWith("teamup_fixture="))?.slice("teamup_fixture=".length);
    const client = project.clients.find(item => `${item.id}.${item.credential}` === cookie);
    if (!client) return authError(response,"unauthenticated");
    if (local === "browser-session" && request.method === "GET") return json(response,{project_id:project.project_id,client_id:client.id,activation_required:true});
    if (local === "browser-session:activate" && request.method === "POST") {
      if (!originAllowed(request) || !request.headers["content-type"]?.startsWith("application/json")) return authError(response,"forbidden",403);
      if (client.expire_after_days !== null && clockNow() - Date.parse(client.last_activated_at) >= client.expire_after_days * 86400000) {authDrop(project,client);return authError(response,"expired");}
      client.activated = true;client.last_activated_at = clockStamp();client.last_used_at = client.last_activated_at;
      return json(response,{project_id:project.project_id,client_id:client.id,csrf_token:client.csrf});
    }
    if (!client.activated) return authError(response,"activation_required");
    if (!["GET","HEAD"].includes(request.method) && (!originAllowed(request) || request.headers["x-teamup-csrf"] !== client.csrf)) return authError(response,"forbidden",403);
    client.last_used_at = clockStamp();
    if (local === "browser-session:alive" && request.method === "POST") {
      const input = await body(request);
      // The lease belongs to this tab and this page load.
      if (Object.keys(input).length !== 2 || !/^[0-9a-f]{32}$/.test(input.tab ?? "") || !/^[0-9a-f]{32}$/.test(input.load ?? "")) return json(response,{error:{code:"invalid_request"}},400);
      return json(response,{renew_after_ms:30000});
    }
    client.streams.add(response);request.on("close",()=>client.streams.delete(response));
    if (local === "pairing-code" && clockNow() >= Date.parse(project.expires_at)) {project.expires_at = new Date(clockNow() + 600000).toISOString();project.failures = 0;}
    if (local === "pairing-code") return json(response,{code:project.failures>=10?null:project.code.slice(0,4)+"-"+project.code.slice(4),expires_at:project.expires_at,reset_at:project.expires_at,window_ms:600000,remaining_ms:Math.max(0,Date.parse(project.expires_at)-clockNow()),failed_attempts:project.failures,attempts_remaining:10-project.failures,locked:project.failures>=10});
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
  if (url.pathname === "/test/project-config" && request.method === "POST") { const input = await body(request); projectDisplayName = input.display_name; return json(response, {ok:true}); }
  // Canonical member fixtures use the same revision and seed ownership as the room.
  if (url.pathname === "/test/member" && request.method === "POST") {
    const {member_id,...fields} = await body(request);
    const current = snapshot.members.find(member=>member.id===member_id);
    if (!current) return json(response,{error:{code:"not_found"}},404);
    const changed = {...current,...fields,revision:current.revision+1};
    const replace = members=>members.map(member=>member.id===member_id?changed:member);
    publishSnapshot({...snapshot,through_sequence:snapshot.through_sequence+1,members:replace(snapshot.members),live:{...snapshot.live,members:replace(snapshot.live.members)}});
    for(const stream of roomStreams)stream.write(`event: live.member\ndata: ${JSON.stringify(changed)}\n\n`);
    return json(response,changed);
  }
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
    // A full row (no "+N more") is the whole list, so a later full read of the summaries agrees with the event.
    if (!reactions.more_emoji && !reactions.next_cursor) message.all_reactions = structuredClone(reactions.items);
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
    // PAGESCALE: cut only the streams of the browsers holding one of these cookie values (a reconnect of those pages, not of the others).
    let cut=0;
    if(Array.isArray(input.drop_cookies)){recovery.recording=true;for(const stream of roomStreams)if(input.drop_cookies.some(value=>value&&stream.cookieHeader.includes(value))){stream.end();cut++;}}
    return json(response,{ok:true,cut});
  }
  if (url.pathname === "/test/pagepaths/seed" && request.method === "POST") {
    const input = await body(request), room = pagepathsRoom(demoRoom(), input.jump_only === true);
    pagepaths = true; pagepathsHold = false; paginate = true; derivedInbox = true;
    snapshot = room.snapshot; history = room.history;
    attachmentFiles = new Map(room.attachments.map(({base64,...a}) => [a.id,{...a,bytes:Buffer.from(base64,'base64')}]));
    return json(response,{agents:room.agents,through_sequence:snapshot.through_sequence,messages:history.length,attachments:attachmentFiles.size});
  }
  if (url.pathname === "/test/pagepaths/unread") return json(response, unreadSummary(history,snapshot.through_sequence));
  if (url.pathname === "/test/pagepaths/action" && request.method === "POST") {
    const input=await body(request);
    if (input.hold !== undefined) {pagepathsHold=input.hold;if(input.hold)for(const stream of roomStreams)stream.end();}
    const publish=(type,id,resource_type='message')=>{
      const event={sequence:++snapshot.through_sequence,event_type:type,resource_type,resource_id:id};
      if(!pagepathsHold)for(const stream of roomStreams)stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);
    };
    if(input.cursor_reset)for(const stream of roomStreams)stream.write(`event: live.snapshot\ndata: ${JSON.stringify({...snapshot.live,cursor_reset:true,cursor:snapshot.through_sequence})}\n\n`);
    for(const [i,id] of (input.ids??[]).entries()) {
      if(input.seen){const m=history.find(m=>m.id===id);if(m){const actor=input.agent_seen?`mem_path_${((input.seen_start??0)+i)%20}`:'human_self';m.read_state=[...(m.read_state??[]).filter(r=>r.member_id!==actor),{member_id:actor,seen_at:clockStamp(),reply_state:null,replied_at:null}];}}
      publish(input.event_type??'message.read_state.updated',id);
    }
    for(let i=0;i<(input.member_events??0);i++){
      const id=`mem_path_${(input.member_start??i)%30}`,m=snapshot.members.find(m=>m.id===id);
      const phase=(i+(input.member_phase??0))%3;
      if(phase===0)m.presence=m.presence==='online'?'offline':'online';
      if(phase===1)m.activity={status:m.activity?.status==='busy'?'idle':'busy',reason:null,observed_at:clockStamp(),historical:false};
      if(phase===2&&m.worker)m.worker={...m.worker,state:m.worker.state==='running'?'stopped':'running'};
      m.revision++;snapshot.live.members=snapshot.live.members.map(x=>x.id===id?structuredClone(m):x);
      publish(['member.presence.updated','member.status.updated','member.worker.updated'][phase],id,'member');
    }
    if(input.human_away){const m=snapshot.members.find(m=>m.id==='human_self');m.human_status={state:'away',automatic:true,updated_at:clockStamp()};m.revision++;snapshot.live.members=snapshot.live.members.map(x=>x.id===m.id?structuredClone(m):x);publish('member.status.updated',m.id,'member');}
    const appended=[], emissionStart=performance.now();
    for(let i=0;i<(input.arrivals??0);i++){
      const n=snapshot.through_sequence+1,id=`msg_live_path_${n}`;
      const m={id,accepted_sequence:n,sender_member_id:'mem_path_0',channel_id:'chn_global',recipient_member_ids:[],content:{format:'text/plain',text:`Live path ${n}`},priority:'normal',reply_to_message_id:null,created_at:clockStamp(),read_state:[],attachments:[]};
      if(i<(input.files??0)){const a={id:`att_live_${n}`,file_name:`live-${n}.log`,media_type:'text/plain',size_bytes:10,sha256:'b'.repeat(64),removed:false,message_id:id,channel_id:m.channel_id,sender_member_id:m.sender_member_id,created_at:m.created_at,accepted_sequence:n};m.attachments=[a];attachmentFiles.set(a.id,{...a,bytes:Buffer.from('new log')});}
      history.push(m);appended.push(id);publish('message.accepted',id);
    }
    return json(response,{ids:appended,through_sequence:snapshot.through_sequence,emission_ms:performance.now()-emissionStart});
  }
  if (url.pathname === "/test/snapshot" && request.method === "GET") return json(response, snapshot);
  if (url.pathname === "/test/member-hover" && request.method === "POST") {
    const {action} = await body(request);
    return json(response, memberHover.control(action));
  }
  // Caller tests supply payload-free hints; no native/model process is used.
  if (url.pathname === "/test/live-event" && request.method === "POST") {
    const hint = await body(request);
    snapshot = {...snapshot, through_sequence:snapshot.through_sequence + 1};
    for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify({...hint, sequence:snapshot.through_sequence})}\n\n`);
    return json(response, {ok:true});
  }
  if (url.pathname === "/test/mailbox" && request.method === "POST") { ({history, inbox} = await body(request)); return json(response, {ok: true}); }
  if (url.pathname === "/test/mailbox-calls") return json(response, mailboxCalls);
  if (url.pathname === "/test/search-calls") return json(response, searchCalls);
  if (url.pathname === "/test/snapshot" && request.method === "POST") { publishSnapshot(await body(request), url.searchParams.get("notify") !== "0"); return json(response, {ok: true}); }
  if (url.pathname === "/test/reset" && request.method === "POST") {
    memberHover.stop();
    pagepaths = false; pagepathsHold = false; roomInstructionCalls = [];recovery={quiet:false,duplicate:false,recording:false,events:[]};
    attachmentFiles = new Map(); attachmentLimits = {...defaultAttachmentLimits};
    projectDisplayName = null;
    formerMemberReads=0;failFormerMemberReads=0;failMentionPages=0;
    sidebarOrder = {revision: 0, channels: [], members: []}; sidebarOrderPuts = []; sidebarOrderFailNext = undefined;
    publishSnapshot(structuredClone(baselineSnapshot)); lastMessage = undefined; lastMemberMutation = undefined; history = []; inbox = emptyInbox(); readLog = []; readTrace = []; derivedInbox = false; persistSends = false; mailboxCalls = []; lastChannelCreate = undefined; rejectNextChannelCreate = false;
    for (const release of heldMessageReleases.splice(0)) release(); holdNextMessageResponse = false; loseNextMessageResponse = false; messageAdmissions = 0; messageAttempts = []; messagesByKey = new Map(); coreDown = false; paginate = false; workerRoom = null; resetWorkerScript();
    reactionCalls = []; reactionOperations = new Map(); reactionLose = {POST: 0, DELETE: 0}; reactionSummaryConflict = false; reactionReactorConflict = false;
    for (const group of heldReactionReads.splice(0)) for (const release of group) release();
    searchCalls = [];
    agentsAfterRestart={mode:"valid",value:"last_state",source:"default"};agentsRestartPuts=[];agentsConfigRevision=1;
    commandRequestCount=0;
    return json(response, {ok: true});
  }
  if (url.pathname === "/test/seed-demo" && request.method === "POST") { seedDemo(); return json(response, {ok: true}); }
  if (url.pathname === "/test/seed-readme" && request.method === "POST") { seedReadme(); return json(response, {ok: true}); }
  if (url.pathname === "/test/seed-command-budget" && request.method === "POST") {
    seedDemo();
    const agents = snapshot.members.filter(member => member.kind === "agent");
    while (agents.length < 6) {
      const clone = {...agents[0], id:`mem_budget_${agents.length}`, display_name:`Budget worker ${agents.length + 1}`};
      agents.push(clone); snapshot.members.push(clone); snapshot.live.members.push(structuredClone(clone));
    }
    workerRoom.commands = Array.from({length:20000}, (_, index) => ({
      command_id:`cmd_${String(index + 1).padStart(26, "0")}`, member_id:agents[index % 6].id, kind:"start", args:{},
      sender:{kind:"operator", member_id:null}, state:index % 1000 === 0 ? "pending" : "done", result_text:index % 1000 === 0 ? null : "Started.", created_at:now, finished_at:index % 1000 === 0 ? null : now
    }));
    commandRequestCount = 0; return json(response, {ok:true});
  }
  // Three payload-free hints per command, replacing predecessor service events.
  if (url.pathname === "/test/command-events" && request.method === "POST") {
    const {count = 1} = await body(request);
    for (let index = 0; index < count; index++) for (let hint = 0; hint < 3; hint++)
      workerHint("worker.command", "member", "mem_worker1", `cmd_${String(index + 1).padStart(26, "0")}`);
    return json(response, {ok:true});
  }
  if (request.method === "GET" && url.pathname === "/test/agents-restart-puts") return json(response, {puts:agentsRestartPuts});
  if (url.pathname === "/test/command-request-count" && request.method === "GET") return json(response,{count:commandRequestCount});
  if (url.pathname === "/test/budget-event" && request.method === "POST") { snapshot={...snapshot,through_sequence:snapshot.through_sequence+1};const event={sequence:snapshot.through_sequence,event_type:"room.settings.updated",resource_type:"room",resource_id:"prj_browser_test"};for(const stream of roomStreams)stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);return json(response,{ok:true}); }
  if (url.pathname === "/test/invalid-durable-event" && request.method === "POST") { for(const stream of roomStreams)stream.write('event: durable.event\ndata: {"sequence":"fixture_secret"}\n\n');return json(response,{ok:true}); }
  if (url.pathname === "/test/seed-real" && request.method === "POST") { seedReal(); return json(response, {ok: true}); }
  if (url.pathname === "/test/afterIdleReport" && request.method === "POST") {
    const input=await body(request);if(input.setting)agentsAfterRestart={...agentsAfterRestart,...input.setting};
    if(input.plugin&&workerRoom){workerRoom.plugins=workerRoom.plugins.map(plugin=>plugin.plugin_id==="teamup.session-manager"?{...plugin,...input.plugin}:plugin);}
    if(input.impact){const value=structuredClone(snapshot),live=value.live.members;const worker=live.find(member=>member.id==="mem_worker2");Object.assign(worker,{presence:"online",activity:{status:"busy",reason:null,observed_at:now,historical:true}});const base=structuredClone(live.find(member=>member.id==="mem_worker1"));Object.assign(base,{id:"mem_idle",display_name:"Idle managed",activity:{status:"idle",reason:null,observed_at:now,historical:false}});live.push(base);value.members=value.members.filter(member=>member.id!=="mem_worker2").concat(structuredClone(worker),structuredClone(base));publishSnapshot(value);}
    return json(response,{ok:true});
  }
  if (url.pathname === "/test/attachments" && request.method === "POST") {
    const input = await body(request);
    if (input.limits) attachmentLimits = input.limits;
    if (input.entries) attachmentFiles = new Map(input.entries.map(({base64, ...entry}) => [entry.id, {...entry, bytes: Buffer.from(base64 ?? "", "base64")}])) ;
    return json(response, {ok: true});
  }
  // a recipient's Seen/reply state changes, announced as
  // the core does: an envelope-only read-state event naming the message.
  if (url.pathname === "/test/update-read-state" && request.method === "POST") {
    const {id, read_state} = await body(request);
    history = history.map((message) => message.id === id ? {...message, read_state} : message);
    snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
    const event = {sequence: snapshot.through_sequence, event_type: "message.read_state.updated", resource_type: "message", resource_id: id};
    for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);
    return json(response, {ok: true});
  }
  if (url.pathname === "/test/hosts" && request.method === "POST") {
    const input = await body(request); workerRoom ??= emptyWorkerRoom(); workerRoom.hosts = input.hosts;
    workerHint("host.updated", "host", input.hosts[0]?.host_id ?? "svc_00000000000000000000000001");
    return json(response, {ok:true});
  }
  if (url.pathname === "/test/templates" && request.method === "POST") {
    workerRoom ??= emptyWorkerRoom(); workerRoom.templates = await body(request); return json(response, {ok:true});
  }
  if (url.pathname === "/test/worker" && request.method === "POST") {
    const {member_id, ...patch} = await body(request);
    if (!snapshot.members.some(member => member.id === member_id)) return json(response, {error:"unknown member"}, 404);
    patchWorkerMember(member_id, patch); workerHint("worker.state", "member", member_id);
    return json(response, {ok:true});
  }
  if (url.pathname === "/test/read-trace") { const trace = readTrace; if (url.searchParams.get("clear")) readTrace = []; return json(response, {trace}); }
  if (url.pathname === "/test/read-log") { const log = readLog; if (url.searchParams.get("clear")) readLog = []; return json(response, {reads: log}); }
  // The truth a fresh full inbox read would give: unread entries per channel, from the messages' read state.
  if (url.pathname === "/test/inbox-truth") {
    const perChannel = {}, first = {};
    for (const m of [...history].sort((x, y) => x.accepted_sequence - y.accepted_sequence)) if ((m.read_state ?? []).some(r => r.member_id === "human_self" && r.seen_at === null)) {
      perChannel[m.channel_id] = (perChannel[m.channel_id] ?? 0) + 1;
      first[m.channel_id] ??= m.id;
    }
    return json(response, {perChannel, firstUnread: first, total: Object.values(perChannel).reduce((a, b) => a + b, 0)});
  }
  if (url.pathname === "/test/persist-sends" && request.method === "POST") { persistSends = (await body(request)).on !== false; return json(response, {ok: true}); }
  if (url.pathname === "/test/derived-inbox" && request.method === "POST") { derivedInbox = (await body(request)).on !== false; return json(response, {ok: true}); }
  // Appends many messages to one channel at once and announces none: a room that
  // already holds them. unseen_for_human: true makes every one an unread entry for the person, a list of numbers only those (the others read).
  if (url.pathname === "/test/bulk-append" && request.method === "POST") {
    const input = await body(request), at = Date.now();
    if (input.clear) history = [];
    const unseen = n => input.unseen_for_human === true || (Array.isArray(input.unseen_for_human) && input.unseen_for_human.includes(n));
    for (let i = 0; i < input.count; i++) {
      const sequence = snapshot.through_sequence + 1;
      snapshot = {...snapshot, through_sequence: sequence};
      const n = input.start + i;
      history.push({id: `msg_${input.prefix}_${n}`, accepted_sequence: sequence, sender_member_id: input.sender, channel_id: input.channel_id,
        recipient_member_ids: input.recipients ?? [], priority: "normal", ...(input.mentions ? {mentions: input.mentions} : {}), created_at: new Date(at + i).toISOString(), attachments: [],
        content: {format: "text/markdown", text: `[${n}] ${input.markdown && n % 3 === 0 ? "**bold** and `code` with a [link](https://example.com)" : "plain body"}`},
        read_state: unseen(n) ? [{member_id: "human_self", seen_at: null, reply_state: null, replied_at: null}]
          : input.unseen_for_human === undefined ? [] : [{member_id: "human_self", seen_at: "2026-10-22T12:00:00Z", reply_state: null, replied_at: null}]});
    }
    return json(response, {through_sequence: snapshot.through_sequence});
  }
  // Removes a message and announces it as a durable event (the page then finds it gone).
  if (url.pathname === "/test/delete-message" && request.method === "POST") {
    const {id} = await body(request);
    history = history.filter(m => m.id !== id);
    snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
    const event = {sequence: snapshot.through_sequence, event_type: "message.accepted", resource_type: "message", resource_id: id};
    for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);
    return json(response, {ok: true});
  }
  if (url.pathname === "/test/append-message" && request.method === "POST") {
    const message = await body(request);
    history.push(message);
    snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
    const event = {sequence: snapshot.through_sequence, event_type: "message.accepted", resource_type: "message", resource_id: message.id};
    if(recovery.recording)recovery.events.push(event);
    for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);
    return json(response, {ok: true});
  }
  // Explicit fixture control: pending/done/refused/failed/unknown, held
  // admission and lost response. Scripts use kind, args and result_text.
  if (url.pathname === "/test/worker-script" && request.method === "POST") {
    resetWorkerScript(); workerScript = await body(request); return json(response, {ok:true});
  }
  if (url.pathname === "/test/worker-posts") return json(response, {posts:workerPosts});
  if (url.pathname === "/test/release-held-command" && request.method === "POST") { const release = heldCommands.shift(); release?.(); return json(response, {released:Boolean(release)}); }
  if (url.pathname === "/test/held-commands") return json(response, {held:heldCommands.length});
  if (url.pathname === "/test/finish-command" && request.method === "POST") {
    const {command_id, state, result_text, result} = await body(request);
    const command = workerRoom?.commands.find(item => item.command_id === command_id);
    if (!command) return json(response, {error:"unknown command"}, 404);
    if (!["pending", "done", "refused", "failed", "unknown"].includes(state)) return json(response, {error:"invalid command state"}, 400);
    Object.assign(command, {state, result_text:result_text ?? null, finished_at:state === "pending" ? null : clockStamp(), ...(result === undefined ? {} : {result})});
    storeAutocompact(command);
    if (["create","add_existing"].includes(command.kind) && ["failed","refused"].includes(state)) patchWorkerMember(command.member_id,{membership:"dismissed",presence:"offline",dismissed_at:clockStamp()});
    workerHint("worker.command", "member", command.member_id, command.command_id);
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
  if (url.pathname === "/test/qa-remove-asker" && request.method === "POST") {
    // QCLOSE in the room dismisses the asker and withdraws their open batch in
    // one transaction. Keep both member projections and the batch on one sequence.
    const {message_id} = await body(request);
    const message = history.find((item) => item.id === message_id);
    if (!message?.question_batch) return json(response, {error: "unknown message"}, 404);
    const askerID = message.sender_member_id;
    const asker = snapshot.live.members.find((member) => member.id === askerID);
    if (!asker) return json(response, {error: "unknown asker"}, 404);
    const sequence = snapshot.through_sequence + 1;
    const dismiss = (member) => member.id === askerID ? {...member, membership: "dismissed", presence: "offline", dismissed_at: now, revision: member.revision + 1, updated_at: now} : member;
    const dismissed = dismiss(asker);
    snapshot = {...snapshot, through_sequence: sequence, members: snapshot.members.map(dismiss), live: {...snapshot.live, members: snapshot.live.members.map(dismiss)}};
    message.question_batch = {...message.question_batch, state: "withdrawn", answers: null, sequence, closed_by_member_id: askerID, closed_at: now, reply_status: null, reply_message_id: null};
    for (const stream of roomStreams) {
      stream.write(`event: live.member\ndata: ${JSON.stringify(dismissed)}\n\n`);
      stream.write(`event: durable.event\ndata: ${JSON.stringify({sequence, event_type: "message.question_batch.updated", resource_type: "message", resource_id: message_id})}\n\n`);
    }
    return json(response, {ok: true, sequence});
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
  if ((pagepaths && path.startsWith("/api/")) || request.method === "GET" && (path === "/api/v1/messages" || path === "/api/v1/messages:batch-get" || path.startsWith("/api/v1/messages/") || path.endsWith("/inbox") || path === "/api/v1/events")) traceRead(request, response, url, path);
  // The new unread route is part of the frozen ROOMSCALE interface. This
  // test-only reply models the frozen interface until the proxy lands it.
  if(request.method === 'GET' && path==='/api/v1/members/human_self/unread') {
    readLog.push({path, query: url.search, at: Date.now()});
    return json(response,unreadSummary(history,snapshot.through_sequence));
  }
  // Like the real proxy: a route the browser may not reach is refused before anything answers it.
  if (path.startsWith("/api/") && !browserRouteAllowed(request.method, path.slice("/api".length))) { response.writeHead(404, {...securityHeaders, "content-type": "text/plain; charset=utf-8"}); return response.end("route is not available to the browser\n"); }
  if (request.method === "GET" && path === "/") return asset(response, "index.html", "text/html; charset=utf-8");
  if (request.method === "GET" && path === "/app.js") return asset(response, "app.js", "text/javascript; charset=utf-8");
  if (request.method === "GET" && path === "/app.css") return asset(response, "app.css", "text/css; charset=utf-8");
  if (request.method === "GET" && localeAsset(response, path)) return;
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
  if (request.method === "PUT" && path === "/api/v1/config/plugins/teamup.session-manager") {
    const input = await body(request);
    agentsRestartPuts.push(input);
    const fail = agentsAfterRestart.save;
    if (fail === "409") { agentsAfterRestart = {...agentsAfterRestart, mode:"valid", value:agentsAfterRestart.elsewhere ?? "on", save:undefined}; agentsConfigRevision++; return json(response, {error:{code:"config_edited",message:"Edited elsewhere."}}, 409); }
    if (fail === "422") return json(response, {error:{code:"config_invalid"}, problems:["plugins/teamup.session-manager.json: restart_policy: not allowed","second problem"]}, 422);
    if (fail === "500") return json(response, {error:{code:"internal",message:"fixture save failure"}}, 500);
    if (input.expected_revision !== `fixture-config-${agentsConfigRevision}`) return json(response, {error:{code:"config_stale"}}, 409);
    if (agentsAfterRestart.hold) await new Promise((resolve) => setTimeout(resolve, agentsAfterRestart.hold));
    agentsAfterRestart = {...agentsAfterRestart, mode:"valid", value:input.values?.restart_policy?.default}; agentsConfigRevision++;
    return json(response, {outcome:"applied", revision:`fixture-config-${agentsConfigRevision}`});
  }
  if (request.method === "GET" && path === "/api/v1/config") {
    if (agentsAfterRestart.mode === "500") return json(response, {error:{code:"internal",message:"fixture config read failure"}}, 500);
    if (agentsAfterRestart.mode === "unavailable") return json(response, {error:{code:"config_unavailable"}}, 503, {"X-Teamup-Proxy-Admission":"not-sent"});
    if (agentsAfterRestart.mode === "404") return json(response, {error:{code:"not_found"}}, 404);
    const plugins = {};
    if (agentsAfterRestart.mode === "unset") plugins["teamup.session-manager"] = {};
    else if (agentsAfterRestart.mode !== "absent") {
      const value = agentsAfterRestart.mode === "invalid" ? agentsAfterRestart.stored
        : agentsAfterRestart.mode === "changed" ? agentsAfterRestart.current.value : agentsAfterRestart.value;
      plugins["teamup.session-manager"] = {restart_policy:{default:value}};
    }
    return json(response, {
      revision:`fixture-config-${agentsConfigRevision}`,
      entries:Object.entries({...attachmentLimits,display_name:projectDisplayName}).map(([key,value]) => ({key,saved:value,running:value,default:value,start_only:false,applies_at_next_start:false,meaning:"Fixture attachment limit"})),
      templates:workerRoom?.templates ?? {}, plugins
    });
  }
  if (request.method === "GET" && path === "/api/v1/attachments") {
    const order = url.searchParams.get("order"), channel = url.searchParams.get("channel_id") ?? "";
    const limit = Number(url.searchParams.get("limit") ?? 50);
    if (!["size", "newest"].includes(order) || limit < 1 || limit > 100) return json(response, {error: {code: "invalid_request"}}, 400);
    const q = url.searchParams.get("q") ?? "";
    if ([...q].length > 200) return json(response, {error: {code: "invalid_request"}}, 400);
    const needle = q.toLowerCase();
    const rows = [...attachmentFiles.values()].filter((item) => !item.removed && (!channel || item.channel_id === channel) && (!needle || item.file_name.toLowerCase().includes(needle)));
    const key = (item) => order === "size" ? item.size_bytes : item.accepted_sequence;
    rows.sort((a, b) => key(b) - key(a) || b.id.localeCompare(a.id));
    let cursor;
    try { if (url.searchParams.has("cursor")) cursor = JSON.parse(Buffer.from(url.searchParams.get("cursor"), "base64url")); }
    catch { return json(response, {error: {code: "invalid_request"}}, 400); }
    if (cursor && (cursor.order !== order || cursor.channel !== channel || (cursor.q ?? "") !== q)) return json(response, {error: {code: "invalid_request"}}, 400);
    const eligible = cursor ? rows.filter((item) => key(item) < cursor.key || key(item) === cursor.key && item.id < cursor.id) : rows;
    const picked = eligible.slice(0, limit), last = picked.at(-1);
    return json(response, {attachments: picked.map(({bytes, ...entry}) => entry), total_bytes: rows.reduce((total, item) => total + BigInt(item.size_bytes), 0n).toString(),
      total_count: rows.length, next_cursor: eligible.length > picked.length ? Buffer.from(JSON.stringify({order, channel, q, key: key(last), id: last.id})).toString("base64url") : null});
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
    readLog.push({path, query: url.search, at: Date.now()});
    if (url.searchParams.has("after_sequence") && url.searchParams.has("channel_id") && !url.searchParams.has("at_or_before_sequence")) {
      const after = Number(url.searchParams.get("after_sequence")), limit = Math.min(Number(url.searchParams.get("limit") ?? 50), 100);
      const rest = history.filter(m => m.channel_id === url.searchParams.get("channel_id") && m.accepted_sequence > after).sort((x, y) => x.accepted_sequence - y.accepted_sequence);
      const page = rest.slice(0, limit);
      return json(response, {messages: page, has_more: rest.length > page.length, next_after_sequence: page.at(-1)?.accepted_sequence ?? after});
    }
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
          const found = searchMessage(message.content.text, message.attachments ?? [], q);
          if (found) eligible.push({...message, ...found});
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
  if (request.method === "GET" && path === "/api/v1/messages:batch-get") {
    readLog.push({path, query: url.search, at: Date.now()});
    const values = url.searchParams.getAll("message_ids");
    const ids = values.length === 1 ? values[0].split(",") : [];
    if (ids.length < 1 || ids.length > 100 || ids.some(id => id.length === 0) || new Set(ids).size !== ids.length) {
      return json(response, {error: {code: "invalid_request", message: "message_ids must name 1 to 100 distinct message IDs."}}, 400);
    }
    const messages = [], missing_message_ids = [];
    for (const id of ids) {
      const message = history.find(item => item.id === id);
      if (!message) { missing_message_ids.push(id); continue; }
      const {all_reactions, reactor_pages, ...wire} = structuredClone(message);
      messages.push(wire);
    }
    return json(response, {messages, missing_message_ids});
  }
  if (request.method === "GET" && path.startsWith("/api/v1/messages/")) {
    readLog.push({path, query: url.search, at: Date.now()});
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
    const member=snapshot.members.find(item=>item.id===id);
    if(member)return json(response,member);
    if(id==="human_former"){formerMemberReads++;if(failFormerMemberReads>0){failFormerMemberReads--;return json(response,{error:{code:"unavailable"}},503);}return json(response,{...members[0],id,display_name:"Former Teammate",membership:"dismissed",presence:"offline",last_online_at:now,dismissed_at:now});}
    return json(response,{error:{code:"not_found"}},404);
  }
  // Q&A batches : the answerer's queue, submit, withdraw and dismiss with
  // idempotent replay by key, and scripted outcomes. The mock keeps no rules
  // beyond what a test needs to observe.
  if (request.method === "GET" && path === "/api/v1/members/human_self/question-batches") {
    const state = url.searchParams.get("state") ?? "open";
    const after = Number(url.searchParams.get("after_sequence") ?? 0);
    const limit = Math.min(Number(url.searchParams.get("limit") ?? 50), 100);
    const all = history.filter((message) => message.question_batch?.answerer_member_id === "human_self" && message.question_batch.state === state)
      .sort((left, right) => left.accepted_sequence - right.accepted_sequence);
    if(state!=='open' && url.searchParams.has('before_sequence')) {
      const before=Number(url.searchParams.get('before_sequence')),items=all.filter(m=>m.accepted_sequence<before).reverse(),page=items.slice(0,limit);
      return json(response,{items:page,next_before_sequence:page.at(-1)?.accepted_sequence??before,has_more:items.length>page.length,total:null});
    }
    const items = all.filter((message) => message.accepted_sequence > after);
    const page = items.slice(0, limit);
    qaLedger.push({operation: "queue", state, after, returned: page.length});
    return json(response, {items: page, next_after_sequence: page.at(-1)?.accepted_sequence ?? after, has_more: items.length > page.length, total: all.length});
  }
  const qaAction = /^\/api\/v1\/messages\/([^/]+)\/question-batch:(submit|withdraw|dismiss)$/.exec(path);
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
    } else if (operation === "dismiss") {
      const sequence = close("dismissed");
      result = {message_id: messageID, state: "dismissed", sequence};
    } else {
      const sent = JSON.parse(text);
      const answers = message.question_batch.questions.map((question) => { const given = sent.answers.find((item) => item.question_id === question.id);
        return {question_id: question.id, choice_ids: question.choices.filter((choice) => given.choice_ids.includes(choice.id)).map((choice) => choice.id), text: given.text.trim() ? given.text : ""}; });
      const replyID = `msg_qa_reply_${history.length + 1}`;
      snapshot = {...snapshot, through_sequence: snapshot.through_sequence + 1};
      const lines = message.question_batch.questions.map((question, index) => { const answer = answers[index];
        const labels = question.choices.filter((choice) => answer.choice_ids.includes(choice.id)).map((choice) => choice.label).join(", ");
        return `${index + 1}. ${question.prompt}\n${labels ? `   Choice: ${labels}\n` : ""}${answer.text ? `   Answer:\n${answer.text}\n` : ""}`; });
      history.push({id: replyID, accepted_sequence: snapshot.through_sequence, sender_member_id: "human_self", channel_id: message.channel_id, recipient_member_ids: [message.sender_member_id],
        content: {format: "text/markdown", text: `Answers to your questions:\n\n${lines.join("\n")}`}, priority: "normal", reply_to_message_id: messageID, created_at: now,
        read_state: [{member_id: message.sender_member_id, seen_at: null, reply_state: null, replied_at: null}], attachments: [], question_batch: null,
        question_batch_answer: {source_message_id: messageID, questions: message.question_batch.questions, answers, closed_by_member_id: "human_self"}});
      for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify({sequence: snapshot.through_sequence, event_type: "message.accepted", resource_type: "message", resource_id: replyID})}\n\n`);
      entry.reply_created = true;
      const sequence = close("answered", {answers, reply_status: "sent", reply_message_id: replyID});
      result = {message_id: messageID, state: "answered", sequence, reply_status: "sent", reply_message_id: replyID};
    }
    if (key) qaOperations.set(key, {digest: text, result});
    entry.outcome = "committed";
    // A lost reply: the operation committed, but the answer never completes.
    if (step?.outcome === "lose") { response.writeHead(200, {...securityHeaders, "Content-Type": "application/json"}); response.write('{"message_id":', () => response.destroy()); return; }
    return json(response, result);
  }
  if (request.method === "GET" && path === "/api/v1/members/human_self/inbox") { readLog.push({path, query: url.search, at: Date.now()}); return json(response, derivedInbox ? derivedInboxPage(url) : inbox); }
  // the old acknowledgment route is removed.
  if (request.method === "POST" && path === "/api/v1/members/human_self/inbox:seen") {
    const {ids} = await body(request);
    mailboxCalls.push({path, ids});
    const items = ids.map(id => {
      const message = history.find(entry => entry.id === id);
      const receipt = message?.read_state?.find(entry => entry.member_id === "human_self");
      if (!receipt) return {id, state: "not_found"};
      const changed = receipt.seen_at === null;
      const seen_at = receipt.seen_at ?? clockStamp();
      message.read_state = message.read_state.map(entry => entry.member_id === "human_self"
        ? {member_id: entry.member_id, seen_at, reply_state: entry.reply_state ?? null, replied_at: entry.replied_at ?? null} : entry);
      if (changed) {
        snapshot.through_sequence++;
        for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify({sequence: snapshot.through_sequence, event_type: "message.read_state.updated", resource_type: "message", resource_id: id})}\n\n`);
      }
      return {id, state: "seen", seen_at};
    });
    const seenIDs = new Set(items.filter(item => item.state === "seen").map(item => item.id));
    const messages = inbox.messages.filter(message => !seenIDs.has(message.id));
    inbox = {messages, has_more: inbox.has_more, next_after_sequence: inbox.next_after_sequence,
      unseen_total: messages.length, unseen_urgent: messages.filter(message => message.priority === "urgent").length};
    return json(response, {items});
  }
  if (request.method === "POST" && path === "/api/v1/session:use") {
    mailboxCalls.push({path});
    response.writeHead(204, securityHeaders); return response.end();
  }
  if (request.method === "POST" && path === "/api/v1/session/human-activity") {
    mailboxCalls.push({path});
    const caller = snapshot.members.find((member) => member.id === snapshot.caller.member_id);
    if (caller.human_status.state === "away" && caller.human_status.automatic) {
      const value = structuredClone(snapshot); value.through_sequence++;
      for (const list of [value.members, value.live.members]) {
        const member = list.find((entry) => entry.id === value.caller.member_id);
        member.human_status = {state: "available", automatic: false, updated_at: clockStamp()};
        member.revision++;
      }
      publishSnapshot(value);
    }
    response.writeHead(204, securityHeaders); return response.end();
  }
  if (request.method === "PUT" && path === "/api/v1/session/human-status") {
    const choice = await body(request); mailboxCalls.push({path, ...choice});
    const current = snapshot.members.find((member) => member.id === snapshot.caller.member_id).human_status;
    let next = current;
    if (!choice.automatic || (choice.state === "away" && current.state === "available") ||
      (choice.state === "available" && current.state === "away" && current.automatic)) {
      next = {state: choice.state, automatic: choice.state === "away" && choice.automatic, updated_at: clockStamp()};
    }
    const value = structuredClone(snapshot); value.through_sequence++;
    for (const list of [value.members, value.live.members]) for (const member of list) if (member.id === value.caller.member_id) member.human_status = next;
    publishSnapshot(value); return json(response, {human_status: next});
  }
  if (request.method === "GET" && path === "/api/v1/events") {
    if(pagepathsHold){response.writeHead(503,securityHeaders);return response.end();}
    events(request, response, "live.snapshot", snapshot.live, recovery.quiet);
    for(const event of recovery.events.filter(e=>e.sequence>Number(url.searchParams.get("after_sequence")??0))){
      const wire=`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`;response.write(wire);if(recovery.duplicate)response.write(wire);
    }
    roomStreams.add(response);
    return;
  }
  if (request.method === "GET" && path === "/api/v1/diagnostics/storage") {
    if (snapshot.caller.role !== "operator") return json(response, {error: {code: "forbidden", message: "operation is not authorized", details: {}}}, 403);
    const attachments_bytes = [...attachmentFiles.values()].filter(item => !item.removed).reduce((total, item) => total + item.bytes.length, 0);
    // Matches settings.Default's attachment warning threshold; measure the actual generated payloads.
    return json(response, {
      attachments_bytes, attachments_warn_bytes: 5 * 1024 ** 3,
      parts: {
        database: {bytes: 1024 ** 2}, attachments: {bytes: attachments_bytes},
        logs: {bytes: 1024}, programs: {bytes: 0}, other: {bytes: 0}
      }
    });
  }
  if (request.method === "GET" && path === "/api/v1/diagnostics/resources") {
    if (snapshot.caller.role !== "operator") return json(response, {error: {code: "forbidden", message: "operation is not authorized", details: {}}}, 403);
    const groups = [
      {kind: "room", state: "measured", cpu_percent: 1.2, memory_bytes: 32 * 1024 ** 2, processes: 1},
      ...(workerRoom?.plugins ?? []).map(plugin => ({kind: "plugin", plugin_id: plugin.plugin_id, state: "not_running"})),
      ...snapshot.members.filter(member => member.control_mode === "managed" && member.membership === "active")
        .map(member => ({kind: "worker", member_id: member.id, state: "not_running"}))
    ];
    return json(response, {measured_at: clockStamp(), sample_ms: 1000, groups});
  }
  if (request.method === "GET" && path === "/api/v1/plugin-releases") return json(response, {releases_state:"none", accepts_releases:true, plugins:[]});
  if (request.method === "GET" && path === "/api/v1/plugins") return json(response, {plugins:workerRoom?.plugins ?? []});
  if (request.method === "GET" && path === "/api/v1/hosts") return json(response, {hosts:workerRoom?.hosts ?? []});
  // the browser asks the connected host for fresh candidates.
  // Reading/reporting a changed list is a later host action (/test/hosts), not
  // a side effect fabricated by this room route.
  const candidateRefresh = path.match(/^\/api\/v1\/hosts\/([^/]+)\/candidates:refresh$/);
  if (request.method === "POST" && candidateRefresh) {
    if (!["operator", "coordinator"].includes(snapshot.caller?.role))
      return workerError(response, "forbidden", "You can't control this worker.", 403);
    const chunks = []; for await (const chunk of request) chunks.push(chunk);
    if (Buffer.concat(chunks).length) return workerError(response, "invalid_request", "body is invalid", 400);
    if ([...url.searchParams].some(([key]) => key !== "tab" && key !== "load")) return workerError(response, "invalid_request", "query is invalid", 400);
    const hostID = candidateRefresh[1], host = workerRoom?.hosts?.find(item => item.host_id === hostID);
    if (!host) return workerError(response, "host_not_connected", `The host ${hostID} isn't connected.`, 409);
    // This hint belongs only on the host service stream, which this browser
    // fixture does not implement. Never emit it into roomStreams.
    response.writeHead(204, securityHeaders); return response.end();
  }

  if (request.method === "GET" && path === "/api/v1/workers/open-commands") {
    commandRequestCount++;
    return workerCommandPage(response,url);
  }
  const workerPath = path.match(/^\/api\/v1\/workers(?:\/([^/]+)\/commands(?:\/([^/]+))?)?$/);
  if (workerPath) {
    commandRequestCount++;
    const [, memberID, commandID] = workerPath;
    if (request.method === "GET" && memberID) {
      const commands = (workerRoom?.commands ?? []).filter(command => command.member_id === memberID);
      if (commandID) {
        const command = commands.find(command => command.command_id === commandID);
        return command ? json(response, command) : workerError(response, "not_found", "No such command.", 404);
      }
      return workerCommandPage(response,url,memberID);
    }
    if (request.method === "POST" && !commandID) return admitWorkerCommand(request, response, memberID);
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
      const messageID = files.length ? `msg_upload_${messageAdmissions}` : persistSends ? `msg_sent_${messageAdmissions}` : "msg_browser";
      const attachments = files.map((file, index) => {
        const id = `att_browser_${messageAdmissions}_${index}`;
        attachmentFiles.set(id, {...file, id, removed: false, message_id: messageID, channel_id: input.channel_id,
          sender_member_id: "human_self", created_at: now, accepted_sequence: snapshot.through_sequence + 1});
        const {bytes, ...metadata} = file; return {...metadata, id, removed: false};
      });
      const message = {id: messageID, accepted_sequence: snapshot.through_sequence + 1, sender_member_id: "human_self", ...input, created_at: now, attachments,
        read_state: input.recipient_member_ids.map((member_id) => ({member_id, seen_at: null, reply_state: null, replied_at: null}))};
      messagesByKey.set(key, {input, files: declarations, message});
      if (files.length || persistSends) {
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
  if(request.method === "GET" && path === "/api/v1/members")return json(response,{members:snapshot.members});
  const oneMember = path.match(/^\/api\/v1\/members\/([^/:]+)$/);
  if(request.method === "GET" && oneMember){const m=snapshot.members.find(m=>m.id===oneMember[1]);return m?json(response,m):json(response,{error:{code:"not_found"}},404);}
  // Member administration from the person menu: details, profile, removal.
  const memberPath = path.match(/^\/api\/v1\/members\/([^/:]+)(:dismiss|\/profile|\/dismissal)?$/);
  if (memberPath && !(memberPath[2] === undefined && request.method === "GET")) {
    const [, id, suffix] = memberPath;
    const member = snapshot.members.find((item) => item.id === id);
    if (!member) return json(response, {error: {code: "not_found"}}, 404);
    if (suffix === "/dismissal") return json(response, {dismissal_id: "dsm_demo", member_id: id, kind: "dismiss", created_at: now, options: null, cleanup: {state: "none"}});
    const input = await body(request);
    lastMemberMutation = {path, method: request.method, body: input};
    if (!suffix && request.method === "PATCH" && input.expected_revision !== member.revision) return json(response,{error:{code:"revision_conflict",message:"The member changed elsewhere."}},409);
    const changed = suffix === ":dismiss" ? {...member, membership: "dismissed", dismissed_at: now, presence: "offline", revision: member.revision + 1}
      : suffix === "/profile" ? {...member, profile: input.profile, revision: member.revision + 1}
      : {...member, ...(input.display_name !== undefined ? {display_name:input.display_name} : {}), ...(input.description !== undefined ? {description:input.description} : {}), ...(input.avatar_seed !== undefined ? {avatar_seed:input.avatar_seed || null} : {}), ...(input.avatar_family !== undefined ? {avatar_family:input.avatar_family || null} : {}), revision: member.revision + 1};
    const replace = (members) => members.map((item) => item.id === id ? changed : item);
    publishSnapshot({...snapshot, through_sequence: snapshot.through_sequence + 1, members: replace(snapshot.members), live: {...snapshot.live, members: replace(snapshot.live.members)}});
    for(const stream of roomStreams)stream.write(`event: live.member\ndata: ${JSON.stringify(changed)}\n\n`);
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
      return json(response, instruction);
    }
    const changed = suffix === ":archive" ? {...channel, status: "archived", archived_at: now, revision: channel.revision + 1}
      : {...channel, name: input.name, description: input.description, revision: channel.revision + 1};
    publishSnapshot({...snapshot, through_sequence, channels: snapshot.channels.map((item) => item.id === id ? changed : item)});
    return json(response, changed);
  }
  response.writeHead(404, securityHeaders); response.end();
}).listen(port, "127.0.0.1");

// Browser-only command ledger. Host results and worker reports are
// independent fixture inputs: a done command never invents a confirmed model.
// Read-only fixture projection, including cursors which left the open set.
function workerCommandPage(response,url,memberID) {
  const open=memberID===undefined,allowed=["operator","coordinator"].includes(snapshot.caller?.role);
  if(!allowed)return open?json(response,{items:[],has_more:false}):workerError(response,"forbidden","You can't control this worker.",403);
  if(!open&&!snapshot.members.some(member=>member.id===memberID))return workerError(response,"not_found","No such member.",404);
  const rawLimit=url.searchParams.get("limit"),limit=rawLimit===null?50:Number(rawLimit);
  if(rawLimit!==null&&!/^\d+$/.test(rawLimit)||!Number.isInteger(limit)||limit<1||limit>100)return workerError(response,"invalid_request","limit is invalid",400);
  const all=workerRoom?.commands??[],rawBefore=url.searchParams.get("before");
  const cursor=rawBefore===null?undefined:all.find(command=>command.command_id===rawBefore&&(open||command.member_id===memberID));
  if(rawBefore!==null&&(!/^cmd_[0-9a-hjkmnp-tv-z]{26}$/.test(rawBefore)||!cursor))return workerError(response,"invalid_request","before is invalid",400);
  const order=(a,b)=>Date.parse(b.created_at)-Date.parse(a.created_at)||(a.command_id<b.command_id?1:a.command_id>b.command_id?-1:0);
  const selected=all.filter(command=>(open?command.state==="pending"||command.kind==="remove"&&command.state==="failed":command.member_id===memberID)&&(!cursor||order(command,cursor)>0)).sort(order);
  const items=selected.slice(0,limit).map(command=>open?{command,member_name:snapshot.members.find(member=>member.id===command.member_id)?.display_name}:command);
  return json(response,{items,has_more:selected.length>limit});
}
function emptyWorkerRoom() { return {plugins:[], hosts:[], templates:{}, commands:[], replays:new Map(), assignedHosts:new Map()}; }
let workerRoom = null;
let workerScript = [];
let workerPosts = [];
const heldCommands = [];
function resetWorkerScript() { for (const release of heldCommands.splice(0)) release(); workerScript = []; workerPosts = []; }
function workerError(response, code, message, status) { return json(response, {error:{code, message}}, status); }
function workerHint(event_type, resource_type, resource_id, correlation_id) {
  snapshot = {...snapshot, through_sequence:snapshot.through_sequence + 1};
  const event = {sequence:snapshot.through_sequence, event_type, resource_type, resource_id, ...(correlation_id ? {correlation_id} : {})};
  for (const stream of roomStreams) stream.write(`event: durable.event\ndata: ${JSON.stringify(event)}\n\n`);
}
function patchWorkerMember(memberID, patch) {
  const value = structuredClone(snapshot); value.through_sequence++;
  for (const list of [value.members, value.live.members]) {
    const member = list.find(member => member.id === memberID);
    if (member) Object.assign(member, patch, {revision:member.revision + 1});
  }
  publishSnapshot(value);
  const member = value.live.members.find(member => member.id === memberID);
  if (member) for (const stream of roomStreams) stream.write(`event: live.member\ndata: ${JSON.stringify(member)}\n\n`);
}
// 2a host oracle (worker/autocompact.go); a successful change has no native effect.
function autocompactProblem(value, offer, adapter) {
  if (value === "auto") return null;
  if (typeof value !== "number" || !Number.isInteger(value) || value <= 0)
    return "autocompact must be auto or a positive integer";
  const app = {"claude-stream-json":"Claude Code", "codex-app-server":"Codex", "opencode-service":"OpenCode", "copilot-acp":"Copilot"}[adapter];
  if (!offer?.autocompact) return `${app} doesn't let Teamup set when it compacts.`;
  const {min,max} = offer.autocompact;
  return value < min || value > max ? `The auto-compact limit for ${app} must be between ${min} and ${max} tokens.` : null;
}
function storeAutocompact(command) {
  if (command.state !== "done" || command.kind !== "change_autocompact") return;
  const member = snapshot.members.find(member => member.id === command.member_id);
  if (command.kind === "change_autocompact" && member?.worker) {
    patchWorkerMember(command.member_id, {worker:{...member.worker,autocompact:command.args.autocompact}});
    workerHint("worker.state", "member", command.member_id);
  }
}
async function admitWorkerCommand(request, response, memberID) {
  const input = await body(request);
  const {kind, args, idempotency_key} = input;
  if (!kind || !args || typeof args !== "object" || Array.isArray(args) || typeof idempotency_key !== "string" || !idempotency_key)
    return workerError(response, "invalid_request", "Invalid worker command.", 400);
  workerRoom ??= emptyWorkerRoom();
  const entry = {member_id:memberID ?? null, kind, args, idempotency_key, command_id:null, reply:null}; workerPosts.push(entry);
  const key = `${memberID ?? "create"}:${idempotency_key}`, previous = workerRoom.replays.get(key);
  if (previous) {
    if (JSON.stringify(previous.input) !== JSON.stringify(input)) return workerError(response, "idempotency_conflict", "Idempotency key reused with different arguments.", 409);
    entry.command_id = previous.command.command_id; entry.reply = "replayed";
    return json(response, previous.body, 201);
  }
  const creating = memberID === undefined;
  if (creating && !["create", "add_existing"].includes(kind) || !creating && !["pause", "resume", "start", "stop", "clear", "compact", "change_model", "change_autocompact", "stop_task", "remove"].includes(kind))
    return workerError(response, "invalid_request", "Invalid worker command kind.", 400);
  const member = creating ? null : snapshot.members.find(member => member.id === memberID);
  if (!creating && !member) return workerError(response, "not_found", "No such member.", 404);
  if (member?.membership === "dismissed") return workerError(response, "member_removed", "The worker was removed.", 409);
  if (member?.control_mode === "byoc" && !["pause", "resume", "remove"].includes(kind))
    return workerError(response, "byoc_worker", "This agent runs outside Teamup. Start or stop it in its own app.", 409);
  if (creating && !workerRoom.hosts.length) return workerError(response, "no_host", "No worker host is connected.", 409);
  const hostID = creating ? args.host : workerRoom.assignedHosts.get(memberID) ?? member.worker?.host_id;
  const host = workerRoom.hosts.find(host => host.host_id === hostID);
  if (creating && !host) return workerError(response, "host_not_connected", `The host ${args.host} isn't connected.`, 409);
  if (!creating && !["pause", "resume", "remove"].includes(kind) && !host) return workerError(response, "host_offline", "The worker's host is offline.", 409);
  if (creating && !workerRoom.templates[args.template]) return workerError(response, "unknown_value", `Unknown template: ${args.template}.`, 422);
  const scriptIndex = workerScript.findIndex(step => step.kind === kind);
  const step = scriptIndex < 0 ? {} : workerScript.splice(scriptIndex, 1)[0];
  if (step.hold) await new Promise(resolve => heldCommands.push(resolve));
  const adapter = creating ? workerRoom.templates[args.template].adapter : member.worker?.adapter;
  const offer = host?.report?.adapters.find(item => item.adapter === adapter);
  const problem = creating || kind === "change_autocompact" ? autocompactProblem(args.autocompact, offer, adapter) : null;
  if (problem) Object.assign(step, {state:"refused",result_text:problem});
  const index = workerRoom.commands.length + 1;
  const command = {command_id:`cmd_${String(index).padStart(26, "0")}`, member_id:memberID ?? `mem_${String(index).padStart(26, "0")}`, kind, args,
    sender:{kind:"operator", member_id:null}, state:step.state ?? (["pause", "resume"].includes(kind) ? "done" : "pending"), result_text:step.result_text ?? null,
    created_at:clockStamp(), finished_at:null};
  if (command.state !== "pending") command.finished_at = command.created_at;
  if (creating) {
    workerRoom.assignedHosts.set(command.member_id, args.host);
    const created = {id:command.member_id, kind:"agent", display_name:args.display_name, description:args.description, membership:["failed","refused"].includes(command.state)?"dismissed":"active", ...(["failed","refused"].includes(command.state)?{dismissed_at:command.created_at}:{}), presence:"offline", control_mode:"managed", profile:"worker", mail_paused:false, worker:null, runtime:null, activity:null, human_status:null, last_online_at:null, revision:1, authority_epoch:1, created_at:command.created_at, updated_at:command.created_at};
    publishSnapshot({...snapshot, through_sequence:snapshot.through_sequence + 1, members:[...snapshot.members, created], live:{...snapshot.live, members:[...snapshot.live.members, created]}});
  } else if (["pause", "resume"].includes(kind) && command.state === "done") patchWorkerMember(memberID, {mail_paused:kind === "pause"});
  else if (kind === "remove") patchWorkerMember(memberID, {membership:"dismissed", presence:"offline", dismissed_at:command.created_at});
  storeAutocompact(command);
  workerRoom.commands.push(command);
  const admitted = creating ? {member_id:command.member_id, command:structuredClone(command)} : structuredClone(command);
  workerRoom.replays.set(key, {input, command, body:admitted});
  entry.command_id = command.command_id;
  workerHint("worker.command", "member", command.member_id, command.command_id);
  if (step.lose) {
    response.writeHead(201, {...securityHeaders, "Content-Type":"application/json"});
    response.write('{"command":', () => {entry.reply = "truncated"; response.destroy();}); return;
  }
  entry.reply = "complete"; return json(response, admitted, 201);
}
let qaScript = [];
let qaLedger = [];
let qaOperations = new Map();
const qaHeld = [];
let paginate = false;
/** The `real` seed: awkward surviving room/message/People surfaces. */
function seedReal() {
  seedDemo();
  const room = realRoom();
  workerRoom = {...emptyWorkerRoom(), ...room.runtime};
  publishSnapshot(room.snapshot);
  history = room.history;
  inbox = room.inbox;
  attachmentFiles = new Map(room.attachments.map(({base64, ...entry}) => [entry.id, {...entry, bytes: Buffer.from(base64, "base64")}]));

}
function seedDemo() {
  paginate = true;
  const room = demoRoom();
  workerRoom = {...emptyWorkerRoom(), ...room.runtime};
  publishSnapshot(room.snapshot);
  history = room.history;
  inbox = room.inbox;
}
function seedReadme() {
  paginate = false;
  fixtureClock = Date.parse(readmeNow);
  const room = readmeRoom();
  workerRoom = {...emptyWorkerRoom(), ...room.runtime};
  publishSnapshot(room.snapshot);
  history = room.history;
  inbox = room.inbox;
  attachmentFiles = new Map(room.attachments.map(({base64, ...entry}) => [
    entry.id,
    {...entry, bytes: Buffer.from(base64, "base64")},
  ]));
}
if (process.argv.includes("--seed") && process.argv[process.argv.indexOf("--seed") + 1] === "demo") seedDemo();
if (process.argv.includes("--seed") && process.argv[process.argv.indexOf("--seed") + 1] === "real") seedReal();
if (process.argv.includes("--seed") && process.argv[process.argv.indexOf("--seed") + 1] === "readme") seedReadme();
