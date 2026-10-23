// Controlled native host only. The installed Teamup wrapper, bridge and server
// remain real; this fixture never imports a provider SDK or starts a model.
import { pathToFileURL } from 'node:url';
import { createInterface } from 'node:readline';
const root = process.env.AT185_PROJECT;
const sessionID = process.env.AT185_SUBJECT;
const route = process.env.AT185_ROUTE;
const output = frame => process.stdout.write(JSON.stringify(frame) + '\n');
const tools = new Map();
const events = [];
let notify = () => {};
let unload;
if (route === 'opencode') {
  const plugin = (await import(pathToFileURL(root + '/.opencode/plugins/teamup.js').href)).default;
  const ctx = {
    location: { directory: root, project: { canonical: root } },
    session: {
      get: async ({ sessionID: id }) => ({ id, location: { directory: root } }),
      hook: async () => ({ dispose: async () => {} }),
      prompt: async input => { output({ kind: 'native', input }); return { id: 'at185-native', sessionID: input.sessionID, type: 'user', delivery: input.delivery }; },
    },
    event: { subscribe: ({ signal }) => ({ async *[Symbol.asyncIterator]() {
      while (!signal.aborted) {
        if (events.length) { yield events.shift(); continue; }
        await new Promise(resolve => { notify = resolve; signal.addEventListener('abort', resolve, { once: true }); });
      }
    } }) },
    tool: { transform: async callback => { callback({ namespace: () => {}, add: definition => tools.set(definition.name, definition) }); return { dispose: async () => {} }; } },
  };
  unload = await plugin.setup(ctx);
} else if (route === 'copilot') {
  await import(pathToFileURL(root + '/.github/extensions/teamup/extension.mjs').href);
  // The installed SDK hook waits for the actual bridge.ready event. Import
  // completion alone is not readiness for the bound root pre-tool hook.
  await globalThis.at185Copilot.options.hooks.onSessionStart({ sessionId: sessionID });
} else {
  throw new Error('unknown controlled native host route');
}
output({ kind: 'ready' });
const input = createInterface({ input: process.stdin });
let stopped = false;
for await (const line of input) {
  const request = JSON.parse(line);
  try {
    let text = '';
    if (request.method === 'shutdown') {
      stopped = true;
      if (route === 'opencode') await unload();
      else globalThis.at185Copilot.listeners.get('session.shutdown')?.();
      output({ kind: 'reply', id: request.id, text: 'closed' });
      input.close();
      break;
    } else if (request.method === 'signal') {
      if (route === 'opencode') {
        events.push({ type: request.args.state === 'idle' ? 'session.execution.succeeded' : 'session.execution.started', data: { sessionID } });
        notify();
      } else {
        const type = request.args.state === 'idle' ? 'session.idle' : 'assistant.turn_start';
        globalThis.at185Copilot.listeners.get(type)?.({ type, data: {} });
      }
      text = 'signalled';
    } else if (route === 'opencode') {
      const result = await tools.get(request.method).execute(request.args ?? {}, { sessionID, signal: new AbortController().signal });
      text = typeof result.content === 'string' ? result.content : JSON.stringify(result.content);
    } else {
      const host = globalThis.at185Copilot;
      const name = 'teamup_' + request.method;
      const permission = await host.options.hooks.onPreToolUse({ toolName: name, sessionId: sessionID }, { sessionId: sessionID });
      if (permission?.permissionDecision === 'deny') throw new Error('controlled tool denied: ' + JSON.stringify(permission));
      const tool = host.options.tools.find(tool => tool.name === name);
      if (!tool) throw new Error('missing installed tool ' + name);
      const result = await tool.handler(request.args ?? {}, { sessionId: sessionID, toolCallId: 'at185-' + request.id, toolName: name });
      text = typeof result === 'string' ? result : JSON.stringify(result);
    }
    output({ kind: 'reply', id: request.id, text });
  } catch (error) {
    output({ kind: 'reply', id: request.id, error: String(error.stack ?? error) });
  }
}
if (!stopped) {
  if (route === 'opencode') await unload();
  else globalThis.at185Copilot.listeners.get('session.shutdown')?.();
}
