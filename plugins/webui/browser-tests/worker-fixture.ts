import {expect, type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";

// Browser-only fixture for the worker report and host offer wire shapes.
// Route interception deliberately does not assert proxy conformance.
export const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
export function fixtureHost(id = "svc_00000000000000000000000001") {
  return {host_id:id, display_name:"Browser test host", reported_at:new Date().toISOString(), report:{
    default_folder:"/project/browser", adapters:[{adapter:"claude-stream-json", available:true, capabilities:{compact:false, stop_task:false, change_model:true}, autocompact:{min:100000, max:1000000}, default_model:"model-a", default_effort:"high",
      models:[{model:"model-a", efforts:["low", "high"]}, {model:"model-no-levels", efforts:[]}],
      remove_options:["keep"], candidates:[{conversation:"existing-1", title:"Previous work", folder:"/project/previous"}]}]}};
}
export function workerCommand(kind: string, args: Record<string, unknown>, id = "cmd_00000000000000000000000001") {
  return {command_id:id, member_id:"mem_00000000000000000000000001", kind, args, sender:{kind:"operator", member_id:null},
    state:"pending", result_text:null as string|null, created_at:new Date().toISOString(), finished_at:null as string|null};
}
export async function workerFixture(page: Page) {
  await page.request.post(`${mock}/test/reset`);
  await page.request.post(`${mock}/test/seed-demo`);
  const snapshot = await (await page.request.get(`${mock}/test/snapshot`)).json();
  for (const members of [snapshot.members, snapshot.live.members]) for (const member of members) {
    delete member.delivery_paused;
    if (member.kind === "agent") member.mail_paused = false; else delete member.mail_paused;
    member.worker = null;
  }
  await page.request.post(`${mock}/test/snapshot`, {data:snapshot});
  const fixture = {
    hosts:[fixtureHost()],
    templates:{
      first:{adapter:"claude-stream-json", model:"model-a", reasoning_effort:"high"},
      unavailable:{adapter:"codex-app-server", model:"absent"},
      second:{adapter:"claude-stream-json", model:"model-no-levels"}
    } as Record<string, Record<string, string>>,
    posts:[] as Array<{kind:string; args:Record<string, unknown>; idempotency_key:string}>,
    reads:[] as string[], commands:new Map<string, ReturnType<typeof workerCommand>>(),
    loseNext:false, readState:"pending", readText:null as string|null,
    async hint(id: string) {
      const result = await page.request.post(`${mock}/test/live-event`, {data:{event_type:"worker.command", resource_type:"member", resource_id:"mem_00000000000000000000000001", correlation_id:id}});
      expect(result.ok()).toBe(true);
    },
    async member(patch: Record<string, unknown>) {
      const value = await (await page.request.get(`${mock}/test/snapshot`)).json();
      value.through_sequence++;
      for (const list of [value.members, value.live.members]) Object.assign(list.find((member: {id:string}) => member.id === "mem_worker1"), patch);
      const response = await page.request.post(`${mock}/test/snapshot`, {data:value});
      expect(response.ok()).toBe(true);
    }
  };
  await page.route(url => url.pathname.includes("/api/v1/"), async route => {
    const request = route.request(), path = new URL(request.url()).pathname.replace(/^.*\/api\/v1/, "");
    if (request.method() === "GET" && path === "/hosts") return route.fulfill({json:{hosts:fixture.hosts}});
    if (request.method() === "GET" && path === "/config") return route.fulfill({json:{revision:"browser-worker", entries:[], templates:fixture.templates, plugins:{}}});
    if (request.method() === "POST" && path === "/workers") {
      const sent = request.postDataJSON(); fixture.posts.push(sent);
      let command = [...fixture.commands.values()].find(item => (item as any).key === sent.idempotency_key);
      if (!command) {command = workerCommand(sent.kind, sent.args, `cmd_${String(fixture.commands.size + 1).padStart(26, "0")}`); Object.defineProperty(command, "key", {value:sent.idempotency_key}); fixture.commands.set(command.command_id, command);}
      if (fixture.loseNext) {fixture.loseNext = false; return route.abort("failed");}
      return route.fulfill({status:201, json:{member_id:command.member_id, command}});
    }
    if (request.method() === "GET" && path.startsWith("/workers/mem_00000000000000000000000001/commands")) {
      fixture.reads.push(path);
      const id = path.split("/")[4];
      if (!id) return route.fulfill({json:{items:[workerCommand("create", {}, "cmd_00000000000000000000000009")], has_more:false}});
      const command = fixture.commands.get(id);
      if (!command) return route.fulfill({status:404, json:{error:{code:"not_found", message:"No such command."}}});
      return route.fulfill({json:{...command, state:fixture.readState, result_text:fixture.readText, finished_at:fixture.readState === "pending" ? null : new Date().toISOString()}});
    }
    if (request.method() === "GET" && /^\/workers\/[^/]+\/commands$/.test(path)) return route.fulfill({json:{items:[], has_more:false}});
    await route.continue();
  });
  return fixture;
}
export function fixtureWorker(state = "stopped", sub_state: string|null = null) {
  return {adapter:"claude-stream-json", state, sub_state, reason:null, reason_detail:null, host_id:"svc_00000000000000000000000001", model:"model-a", effort:"high", autocompact:state === "stopped" ? null : "auto", context:null, resumes_at:null, limits:[], reported_at:new Date().toISOString()};
}
export async function openAddWorker(page: Page, mode: "create"|"add_existing" = "create") {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name:"Members", exact:true}).click();
  await page.getByRole("button", {name:"Add agent", exact:true}).click();await page.getByRole("menuitem", {name:mode === "create" ? "Create agent" : "Add existing conversation", exact:true}).click();
  return page.getByRole("dialog", {name:mode === "create" ? "Create agent" : "Add existing conversation", exact:true});
}
