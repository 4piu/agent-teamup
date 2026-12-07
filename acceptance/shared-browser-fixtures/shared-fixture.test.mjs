// Protocol fixture check, not core/host acceptance. Uses an isolated mock process
// and the candidate proxy allowlist; no browser interception or native app.
import assert from "node:assert/strict";
import {spawn} from "node:child_process";
import {once} from "node:events";
import {createServer} from "node:net";
import {resolve} from "node:path";
import {setTimeout as delay} from "node:timers/promises";
import {test} from "node:test";

test("shared mock implements host, report and command routes with authenticated browser admission", async () => {
  const root = resolve(process.env.TEAMUP_BROWSER_FIXTURE_ROOT ?? "plugins/webui");
  const reservation = createServer(); reservation.listen(0, "127.0.0.1"); await once(reservation, "listening");
  const port = reservation.address().port; reservation.close(); await once(reservation, "close");
  assert.notEqual(port, 4179);
  const origin = `http://127.0.0.1:${port}`;
  const server = spawn(process.execPath, ["browser-tests/mock-server.mjs"], {cwd:root, env:{...process.env, TEAMUP_MOCK_PORT:String(port)}, stdio:["ignore", "pipe", "pipe"]});
  let output = ""; server.stderr.on("data", chunk => {output += chunk;});
  try {
    let ready = false;
    for (let attempt = 0; attempt < 100; attempt++) {
      try {ready = (await fetch(`${origin}/health`)).ok;} catch {}
      if (ready) break;
      if (server.exitCode !== null) throw new Error(output);
      await delay(25);
    }
    assert.ok(ready, output);
    const control = async (path, data) => {
      const response = await fetch(`${origin}/test/${path}`, {method:"POST", headers:{"content-type":"application/json"}, body:JSON.stringify(data ?? {})});
      assert.equal(response.status, 200, path); return response.json();
    };
    await control("seed-demo");
    let auth, cookie, csrf_token;
    async function pair() {
      auth = await (await fetch(`${origin}/test/auth`)).json();
      const paired = await fetch(`${origin}${auth.public_prefix}pair`, {method:"POST", headers:{origin, "content-type":"application/json"}, body:JSON.stringify({name:"Browser fixture probe", code:auth.code})});
      assert.equal(paired.status, 200);
      cookie = paired.headers.get("set-cookie").split(";")[0];
      const activated = await fetch(`${origin}${auth.path}browser-session:activate`, {method:"POST", headers:{origin, cookie, "content-type":"application/json"}, body:"{}"});
      assert.equal(activated.status, 200);
      ({csrf_token} = await activated.json());
    }
    await pair();
    const api = async (path, data, csrf = true, method = data ? "POST" : "GET") => {
      const response = await fetch(`${origin}${auth.path}api/v1/${path}`, {method, headers:{origin, cookie, "content-type":"application/json", ...(csrf ? {"x-teamup-csrf":csrf_token} : {})}, ...(data ? {body:JSON.stringify(data)} : {})});
      const text = await response.text();
      return {status:response.status, body:text.startsWith("{") ? JSON.parse(text) : text};
    };
    const hosts = await api("hosts"); assert.equal(hosts.status, 200, "hosts route");
    assert.equal(hosts.body.hosts.length, 1);
    const host = hosts.body.hosts[0]; assert.match(host.host_id, /^svc_[0-9a-hjkmnp-tv-z]{26}$/);
    assert.ok(host.report.default_folder.startsWith("/"));
    const config = (await api("config")).body; assert.ok(Object.keys(config.templates).length > 0);
    const roster = (await api("members")).body;
    const checkMembers = members => {
      assert.ok(members.some(member => member.kind === "human"), "exercise the human branch");
      assert.ok(members.some(member => member.kind === "agent"), "exercise the agent branch");
      for (const member of members) {
        if (member.kind === "human") assert.ok(!("mail_paused" in member), "published Member: mail_paused absent for humans");
        else assert.equal(typeof member.mail_paused, "boolean", "published Member: agent mail_paused required even when false");
        assert.ok("worker" in member); assert.ok(!("delivery_paused" in member));
      }
    };
    checkMembers(roster.members);
    const snapshot = (await api("snapshot")).body;
    checkMembers(snapshot.members); checkMembers(snapshot.live.members);
    const worker = roster.members.find(member => member.id === "mem_worker1");
    assert.deepEqual((await api("workers/open-commands")).body, {items:[], has_more:false});
    assert.equal(worker.worker.adapter, "opencode-service");
    assert.deepEqual(worker.worker.context,{used_tokens:40000,window_tokens:null});
    const pause = {kind:"pause", args:{}, idempotency_key:"fixture-pause"};
    assert.equal((await api(`workers/${worker.id}/commands`, pause, false)).status, 403);
    const paused = await api(`workers/${worker.id}/commands`, pause); assert.equal(paused.status, 201); assert.equal(paused.body.state, "done");
    assert.equal((await api(`members/${worker.id}`)).body.mail_paused, true);
    assert.deepEqual((await api(`workers/${worker.id}/commands`, pause)).body, paused.body, "idempotent body");
    assert.equal((await api(`workers/${worker.id}/commands`, {...pause, kind:"resume"})).status, 409);
    const create = {kind:"create", args:{host:host.host_id, template:Object.keys(config.templates)[0], folder:host.report.default_folder, model:"claude-opus-5-5", effort:"high", autocompact:"auto", display_name:"Fixture new worker", description:"probe"}, idempotency_key:"fixture-create"};
    const created = await api("workers", create); assert.equal(created.status, 201); assert.equal(created.body.command.state, "pending");
    const {member_id, command} = created.body; assert.match(member_id, /^mem_[0-9a-hjkmnp-tv-z]{26}$/); assert.match(command.command_id, /^cmd_[0-9a-hjkmnp-tv-z]{26}$/);
    assert.deepEqual((await api("workers", create)).body, created.body);
    assert.deepEqual((await api("workers/open-commands")).body, {items:[{command,member_name:"Fixture new worker"}],has_more:false});
    assert.deepEqual((await api(`workers/${member_id}/commands/${command.command_id}`)).body, command);
    assert.equal((await api(`workers/${worker.id}/commands/${command.command_id}`)).status, 404, "exact member ownership");
    await control("finish-command", {command_id:command.command_id, state:"done", result_text:"Created."});
    assert.equal((await api(`workers/${member_id}/commands/${command.command_id}`)).body.state, "done");
    assert.deepEqual((await api("workers/open-commands")).body.items, []);
    const history = (await api(`workers/${member_id}/commands?limit=1`)).body;
    assert.equal(history.items.length, 1); assert.equal(history.has_more, false);
    const started = await api(`workers/${member_id}/commands`, {kind:"start", args:{}, idempotency_key:"fixture-before-report"});
    assert.equal(started.status, 201, "retains the admitted host before a first report");
    assert.equal(started.body.state, "pending");
    // Command completion never fabricates a host report: model/state reports are independent.
    assert.equal((await api(`members/${member_id}`)).body.worker, null);
    await control("worker", {member_id, worker:{...worker.worker, adapter:"claude-stream-json", state:"running", sub_state:"idle"}});
    assert.equal((await api(`members/${member_id}`)).body.worker.state, "running");
    await control("worker-script", [{kind:"change_model", state:"refused", result_text:"Choose a supported model."}]);
    const changed = await api(`workers/${worker.id}/commands`, {kind:"change_model", args:{model:"absent", effort:null}, idempotency_key:"fixture-model"});
    assert.equal(changed.body.state, "refused"); assert.equal(changed.body.result_text, "Choose a supported model.");
    assert.equal((await api(`members/${worker.id}`)).body.worker.model, worker.worker.model);
    await control("worker",{member_id,display_name:"Renamed before remove"});
    const removed = await api(`workers/${member_id}/commands`, {kind:"remove", args:{conversation:"keep"}, idempotency_key:"fixture-remove"});
    assert.equal(removed.body.state, "pending"); assert.equal((await api(`members/${member_id}`)).body.membership, "dismissed");
    assert.equal((await api(`workers/${member_id}/commands/${removed.body.command_id}`)).status, 200);
    const openFirst=(await api("workers/open-commands?limit=1")).body;
    assert.equal(openFirst.has_more,true);assert.equal(openFirst.items[0].command.command_id,removed.body.command_id);
    assert.equal(openFirst.items[0].member_name,"Renamed before remove");
    assert.equal((await api(`workers/open-commands?limit=1&before=${changed.body.command_id}`)).body.items[0].command.command_id,started.body.command_id);
    for(const suffix of ["limit=0","limit=101","limit=1.5","limit=nope"]){const refused=await api(`workers/open-commands?${suffix}`);assert.equal(refused.status,400);assert.deepEqual(refused.body.error,{code:"invalid_request",message:"limit is invalid"});}
    for(const cursor of ["not-a-command","cmd_zzzzzzzzzzzzzzzzzzzzzzzzzz"]){const refused=await api(`workers/open-commands?before=${cursor}`);assert.equal(refused.status,400);assert.deepEqual(refused.body.error,{code:"invalid_request",message:"before is invalid"});}
    const foreign=await api(`workers/${worker.id}/commands?before=${removed.body.command_id}`);assert.equal(foreign.status,400);assert.equal(foreign.body.error.message,"before is invalid");
    const savedSnapshot=await(await fetch(`${origin}/test/snapshot`)).json();
    await control("snapshot",{...savedSnapshot,caller:{...savedSnapshot.caller,role:"agent"}});
    assert.deepEqual((await api("workers/open-commands?limit=0")).body,{items:[],has_more:false});
    assert.equal((await api(`workers/${member_id}/commands`)).status,403);
    await control("snapshot",savedSnapshot);
    const openNext=(await api(`workers/open-commands?limit=1&before=${removed.body.command_id}`)).body;
    assert.equal(openNext.has_more,false);assert.equal(openNext.items[0].command.command_id,started.body.command_id);
    await control("finish-command",{command_id:removed.body.command_id,state:"failed",result_text:"Couldn't remove it."});
    assert.equal((await api("workers/open-commands")).body.items[0].command.result_text,"Couldn't remove it.");
    await control("finish-command",{command_id:removed.body.command_id,state:"done"});
    assert.equal((await api("workers/open-commands")).body.items.some(item=>item.command.command_id===removed.body.command_id),false);
    await control("finish-command",{command_id:started.body.command_id,state:"done"});
    for(const state of ["failed","refused"]){
      await control("worker-script",[{kind:"create",state,result_text:"Fixture creation failed."}]);
      const rejected=await api("workers",{...create,idempotency_key:`fixture-create-${state}`,args:{...create.args,display_name:`Rejected ${state}`}});
      assert.equal(rejected.body.command.state,state);
      assert.equal((await api(`members/${rejected.body.member_id}`)).body.membership,"dismissed");
    }
    assert.deepEqual((await api("workers/open-commands")).body.items, []);
    for (const path of ["services", "service-commands", `members/${worker.id}/room-actions`, `members/${worker.id}/delivery-fence`]) assert.equal((await api(path)).status, 404, path);
    // Retain the former browser fixture guard's method, suffix and query arms.
    const denied = [
      ["GET", "deliveries"], ["GET", "session:use"],
      ["GET", "members/mem_1/room-actions/extra"], ["GET", "members/mem_1/room-actions?from_us=1&to_us=2"],
      ["GET", "members/mem_1/delivery-fence"], ["POST", "members/mem_1:fence-deliveries"],
      ["POST", "members/mem_1:release-deliveries"], ["POST", "members/mem_1:recover-deliveries"],
      ["GET", "services"], ["GET", "services/svc_manager"], ["POST", "services/svc_manager/commands"],
      ["GET", "service-commands"], ["GET", "service-commands/cmd_old"], ["POST", "service-commands/cmd_old:cancel"]
    ];
    for (const [method, path] of denied) {
      const refused = await api(path, method === "POST" ? {} : undefined, true, method);
      assert.deepEqual(refused, {status:404, body:"route is not available to the browser\n"}, `${method} ${path}`);
    }
    // Fixture admission validates the offer; only successful completion stores a limit.
    await control("worker", {member_id:worker.id, worker:{...worker.worker, adapter:"codex-app-server", state:"running", sub_state:"idle", autocompact:"auto"}});
    const current = async () => (await api(`members/${worker.id}`)).body.worker;
    let limitCommand = 0;
    const changeLimit = async autocompact => {
      const admitted = await api(`workers/${worker.id}/commands`, {kind:"change_autocompact", args:{autocompact}, idempotency_key:`fixture-limit-${++limitCommand}`});
      assert.equal(admitted.status, 201);
      return admitted.body;
    };
    for (const value of [100000, 1000000, "auto"]) {
      const before = await current(), admitted = await changeLimit(value);
      assert.equal(admitted.state, "pending");
      assert.deepEqual(await current(), before);
      await control("finish-command", {command_id:admitted.command_id, state:"done"});
      assert.deepEqual(await current(), {...before, autocompact:value});
    }
    for (const value of [0, -1, 1.5, "200000", 99999, 1000001]) {
      const before = await current(), refused = await changeLimit(value);
      assert.equal(refused.state, "refused");
      assert.equal(refused.result_text, typeof value === "number" && value > 1 && Number.isInteger(value)
        ? "The auto-compact limit for Codex must be between 100000 and 1000000 tokens."
        : "autocompact must be auto or a positive integer");
      assert.deepEqual(await current(), before);
    }
    const {hosts:limitHosts} = (await api("hosts")).body;
    delete limitHosts[0].report.adapters.find(adapter => adapter.adapter === "codex-app-server").autocompact;
    await control("hosts", {hosts:limitHosts});
    const unsupported = await changeLimit(200000);
    assert.equal(unsupported.state, "refused");
    assert.equal(unsupported.result_text, "Codex doesn't let Teamup set when it compacts.");
    assert.equal((await changeLimit("auto")).state, "pending");
    await control("hosts", {hosts:[]});
    assert.equal((await api("hosts")).body.hosts.length, 0);
    assert.equal((await api(`workers/${worker.id}/commands`, {kind:"start", args:{}, idempotency_key:"fixture-offline"})).status, 409);
    assert.equal((await api(`workers/${worker.id}/commands`, {kind:"resume", args:{}, idempotency_key:"fixture-resume"})).body.state, "done");
    assert.equal((await api("workers", {...create, idempotency_key:"fixture-offline-create", args:{...create.args, display_name:"Offline"}})).status, 409);
    await control("reset");
    await pair(); // /test/reset intentionally revokes the fixture browser too.
    assert.deepEqual((await api("hosts")).body.hosts, []);
  } finally {
    if (server.exitCode === null) {server.kill("SIGTERM"); await once(server, "exit");}
  }
});
