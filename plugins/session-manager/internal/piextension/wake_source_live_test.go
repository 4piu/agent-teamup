package piextension

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// This probe runs the installed harness's actual sendUserMessage and prompt
// methods. Only their native queue/model boundaries and session dependencies
// are replaced: no provider request, model turn, room or installation changes.
func TestLivePiWakeSourceModelFree(t *testing.T) {
	packageDirectory := os.Getenv("TEAMUP_PI_WAKE_SOURCE_DIRECTORY")
	if packageDirectory == "" {
		t.Skip("set TEAMUP_PI_WAKE_SOURCE_DIRECTORY to the installed pi-coding-agent package for the model-free native wake probe")
	}
	if !filepath.IsAbs(packageDirectory) {
		t.Fatal("TEAMUP_PI_WAKE_SOURCE_DIRECTORY must be absolute")
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, bun, "--eval", piWakeSourceProbe, packageDirectory)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("native Pi wake probe: %v\n%s", err, output)
	} else {
		t.Logf("%s", output)
	}
}

const piWakeSourceProbe = `
import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { createHash } from "node:crypto";
const directory = process.argv[1];
const filename = path.join(directory, "dist/core/agent-session.js");
const { AgentSession } = await import(pathToFileURL(filename));
const metadata = JSON.parse(fs.readFileSync(path.join(directory, "package.json"), "utf8"));
const calls = [];
const session = {
  isStreaming: false,
  model: { provider: "fixture-no-network" },
  _modelRuntime: {
    hasConfiguredAuth: () => true,
    checkAuth: () => { throw new Error("must not request real authentication"); },
  },
  _runInputHandlers: async (text, images) => ({ text, images }),
  _flushPendingBashMessages() {},
  _flushPendingCustomMessages() {},
  _findLastAssistantMessage: () => undefined,
  _baseSystemPromptOptions: { selectedTools: [] },
  _extensionRunner: { emitBeforeAgentStart: async () => ({ systemPromptOptions: { selectedTools: [] }, messages: [] }) },
  getActiveToolNames: () => [],
  _normalizePromptImages: async () => ({ hints: [], images: [] }),
  _pendingNextTurnMessages: [],
  _preparePromptAndToolLoadout: () => undefined,
  _runAgentPrompt: async messages => calls.push({ boundary: "start", messages }),
  _queueFollowUp: async text => calls.push({ boundary: "queue", text }),
  _queueSteer: async text => calls.push({ boundary: "steer", text }),
};
session.prompt = AgentSession.prototype.prompt.bind(session);
const send = AgentSession.prototype.sendUserMessage.bind(session);
const summary = "Teamup: 1 unread message. Read your inbox.";
await send(summary, { deliverAs: "followUp", expandPromptTemplates: false });
session.isStreaming = true;
await send(summary, { deliverAs: "followUp", expandPromptTemplates: false });
await send(summary, { deliverAs: "steer", expandPromptTemplates: false });
if (calls.length !== 3 || calls.map(call => call.boundary).join(",") !== "start,queue,steer" ||
    calls[0].messages.length !== 1 || calls[0].messages[0].role !== "user" ||
    calls[0].messages[0].content.length !== 1 || calls[0].messages[0].content[0].text !== summary ||
    calls[1].text !== summary || calls[2].text !== summary) throw new Error("wrong native wake boundaries: " + JSON.stringify(calls));
console.log(JSON.stringify({ version: metadata.version, path: filename,
  sha256: createHash("sha256").update(fs.readFileSync(filename)).digest("hex"),
  boundaries: calls.map(call => call.boundary) }));
`
