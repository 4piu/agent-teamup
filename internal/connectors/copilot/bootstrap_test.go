package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCopilotBootstrapInstallUpdateIdempotentAndUninstall(t *testing.T) {
	root := t.TempDir()
	extensions := filepath.Join(root, ".github", "extensions")
	if err := os.MkdirAll(filepath.Join(extensions, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(extensions, "other", "extension.mjs")
	if err := os.WriteFile(sibling, []byte("// keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Existed || plan.Changes[0].Remove {
		t.Fatalf("initial plan = %#v", plan)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, filepath.FromSlash(extensionRelativePath))
	installed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(installed, []byte(`const teamupExecutable = "/opt/teamup/bin/teamup";`)) ||
		!bytes.Contains(installed, []byte(`["connector", "copilot", "bridge"]`)) ||
		!bytes.Contains(installed, []byte(`@github/copilot-sdk/extension`)) {
		t.Fatalf("installed extension is incomplete:\n%s", installed)
	}

	second, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(second.Changes[0].Before, second.Changes[0].After) {
		t.Fatal("second install was not idempotent")
	}
	if err := ApplyBootstrap(root, second); err != nil {
		t.Fatal(err)
	}

	updated, err := PlanBootstrap(root, "/new/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(updated.Changes[0].Before, updated.Changes[0].After) {
		t.Fatal("owned executable update was not planned")
	}
	if err := ApplyBootstrap(root, updated); err != nil {
		t.Fatal(err)
	}

	uninstall, err := PlanUnbootstrap(root)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstall.Changes[0].Remove {
		t.Fatal("uninstall did not plan owned artifact removal")
	}
	if err := ApplyBootstrap(root, uninstall); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("extension remains after uninstall: %v", err)
	}
	if kept, err := os.ReadFile(sibling); err != nil || string(kept) != "// keep\n" {
		t.Fatalf("sibling changed: %q, %v", kept, err)
	}
	for _, directory := range []string{filepath.Join(root, ".github"), extensions, filepath.Join(extensions, "teamup")} {
		if info, err := os.Stat(directory); err != nil || !info.IsDir() {
			t.Fatalf("parent directory removed: %s: %v", directory, err)
		}
	}

	again, err := PlanUnbootstrap(root)
	if err != nil {
		t.Fatal(err)
	}
	if again.Changes[0].Remove || again.Changes[0].Existed {
		t.Fatalf("second uninstall = %#v", again)
	}
}

func TestCopilotBootstrapRefusesForeignModifiedAndStaleArtifacts(t *testing.T) {
	for _, action := range []string{"install", "uninstall"} {
		t.Run(action, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, filepath.FromSlash(extensionRelativePath))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("// someone else's extension\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var err error
			if action == "install" {
				_, err = PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000")
			} else {
				_, err = PlanUnbootstrap(root)
			}
			if err == nil || !strings.Contains(err.Error(), "non-Teamup") {
				t.Fatalf("foreign %s accepted: %v", action, err)
			}
			content, _ := os.ReadFile(path)
			if string(content) != "// someone else's extension\n" {
				t.Fatalf("foreign extension changed: %q", content)
			}
		})
	}

	root := t.TempDir()
	plan, err := PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	path := plan.Changes[0].Path
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("raced\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err == nil || !strings.Contains(err.Error(), "changed after") {
		t.Fatalf("stale plan accepted: %v", err)
	}
	if content, _ := os.ReadFile(path); string(content) != "raced\n" {
		t.Fatalf("stale plan overwrote collision: %q", content)
	}
}

func TestCopilotBootstrapRecognizesOnlyExactGeneratedArtifact(t *testing.T) {
	generated, err := renderExtension(`/path/with "quote"/teamup`, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	executable, owned := ownedExtensionExecutable(generated)
	if !owned || executable != `/path/with "quote"/teamup` {
		t.Fatalf("owned=%t executable=%q\n%s", owned, executable, generated)
	}
	modified := append([]byte(nil), generated...)
	modified = append(modified, []byte("// local edit\n")...)
	if _, owned := ownedExtensionExecutable(modified); owned {
		t.Fatal("modified generated artifact retained ownership")
	}
	previousBody, err := renderExtensionBody(`/path/with "quote"/teamup`, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	previousBody = append(previousBody, []byte("\n// prior Teamup template revision\n")...)
	previousGenerated := envelopeExtension(previousBody)
	if executable, owned := ownedExtensionExecutable(previousGenerated); !owned || executable != `/path/with "quote"/teamup` {
		t.Fatalf("checksummed prior template was not upgradeable: owned=%t executable=%q", owned, executable)
	}
	if _, err := renderExtension("relative/teamup", "prj_00000000000000000000000000"); err == nil {
		t.Fatal("relative executable accepted")
	}
}

func TestCopilotBootstrapRejectsUnsafeTreeEntries(t *testing.T) {
	t.Run("symlinked parent", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, ".github")); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000"); err == nil || !strings.Contains(err.Error(), "unsafe") {
			t.Fatalf("symlinked parent accepted: %v", err)
		}
	})

	t.Run("non-directory parent", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".github"), []byte("collision"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000"); err == nil || !strings.Contains(err.Error(), "unsafe") {
			t.Fatalf("file parent accepted: %v", err)
		}
	})

	t.Run("symlinked target", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, filepath.FromSlash(extensionRelativePath))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "foreign.mjs")
		if err := os.WriteFile(target, []byte("foreign"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000"); err == nil || !strings.Contains(err.Error(), "non-regular or symlinked") {
			t.Fatalf("symlinked target accepted: %v", err)
		}
	})

	t.Run("directory target", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, filepath.FromSlash(extensionRelativePath))
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000"); err == nil || !strings.Contains(err.Error(), "non-regular") {
			t.Fatalf("directory target accepted: %v", err)
		}
	})
}

func TestGeneratedCopilotExtensionHelloReadyAndGoodbye(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	capture := filepath.Join(root, "bridge-frames.ndjson")
	fakeTeamup := filepath.Join(root, "teamup")
	fakeBridge := strings.Join([]string{
		"#!/bin/sh",
		"if [ \"$1\" != \"connector\" ] || [ \"$2\" != \"copilot\" ] || [ \"$3\" != \"bridge\" ]; then exit 20; fi",
		"IFS= read -r hello || exit 21",
		"printf '%s\\n' \"$hello\" > \"$TEAMUP_FAKE_CAPTURE\"",
		"printf '%s\\n' '{\"version\":1,\"kind\":\"event\",\"method\":\"bridge.ready\",\"payload\":{\"adapter_id\":\"teamup.copilot\",\"adapter_version\":\"1\",\"native_subject\":\"" + testCopilotSession + "\",\"chat_enabled\":true}}'",
		"padding=$(head -c 143360 /dev/zero | tr '\\000' x)",
		"printf '{\"version\":1,\"kind\":\"event\",\"method\":\"bridge.padding\",\"payload\":{\"text\":\"%s\"}}\\n{\"version\":1,\"kind\":\"event\",\"method\":\"bridge.padding\",\"payload\":{\"text\":\"%s\"}}\\n' \"$padding\" \"$padding\"",
		"IFS= read -r goodbye || exit 22",
		"printf '%s\\n' \"$goodbye\" >> \"$TEAMUP_FAKE_CAPTURE\"",
	}, "\n") + "\n"
	if err := os.WriteFile(fakeTeamup, []byte(fakeBridge), 0o700); err != nil {
		t.Fatal(err)
	}

	moduleDirectory := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
	if err := os.MkdirAll(moduleDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	packageJSON := "{\"type\":\"module\",\"exports\":{\"./extension\":\"./extension.mjs\"}}\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "package.json"), []byte(packageJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeSDK := strings.Join([]string{
		"export async function joinSession(options) {",
		"  if (!Array.isArray(options.tools) || options.tools.length !== 28 || Object.keys(options.hooks ?? {}).length !== 3) {",
		"    throw new Error(\"generated extension omitted C2 tools or hooks\");",
		"  }",
		"  for (const name of ['join','status','read_instructions','room_snapshot','history','inbox','send','message','acknowledge','leave','create_channel','update_channel','set_instruction','set_channel_agents','archive_channel','set_room_instructions','worker_conversation','worker_message','worker_add','worker_remove','worker_clear','worker_compact','react_add','react_remove','reactions','question_batch_submit','question_batch_withdraw','question_batches']) if (!options.tools.some(tool => tool.name === 'teamup_' + name)) throw new Error('missing common tool ' + name);",
		"  const history = options.tools.find(tool => tool.name === 'teamup_history');",
		"  if (history.parameters.properties.query?.type !== 'string' || !history.description.includes('8192 UTF-8 bytes')) throw new Error('history search contract missing');",
		"  const instructions = options.tools.find(tool => tool.name === 'teamup_read_instructions').parameters;",
		"  if (instructions.not.properties.room.const !== true || instructions.not.anyOf.map(item => item.required[0]).sort().join(',') !== 'after_channel_id,channel_id,revision') throw new Error('room selector exclusions missing');",
		"  const listeners = new Map();",
		"  const session = {",
		"    sessionId: \"" + testCopilotSession + "\",",
		"    log: async () => {},",
		"    on: (name, callback) => {",
		"      listeners.set(name, callback);",
		"      if (name === \"session.shutdown\") setTimeout(callback, 75);",
		"      return () => listeners.delete(name);",
		"    },",
		"  };",
		"  return session;",
		"}",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "extension.mjs"), []byte(fakeSDK), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanBootstrap(root, fakeTeamup, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	generated := plan.Changes[0].After
	for _, required := range []string{
		"within 5 seconds", "bridge.kill(\"SIGTERM\")", "bridge.kill(\"SIGKILL\")",
		"line.length + 1 > maxFrameBytes", "maxPayloadBytes", "hasExactKeys",
		"startHeartbeat", "bridge.stdout.once(\"end\"", "}, 1500);",
	} {
		if !bytes.Contains(generated, []byte(required)) {
			t.Fatalf("generated extension omitted %q", required)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, plan.Changes[0].Path)
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_FAKE_CAPTURE="+capture)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var processOutput bytes.Buffer
	command.Stdout = &processOutput
	command.Stderr = &processOutput
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	var frames []byte
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		frames, err = os.ReadFile(capture)
		if err == nil && bytes.Count(frames, []byte{'\n'}) >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = stdin.Close()
	if waitErr := command.Wait(); waitErr != nil {
		t.Fatalf("generated extension failed: %v\n%s", waitErr, processOutput.String())
	}
	if bytes.Count(frames, []byte{'\n'}) < 2 {
		t.Fatalf("generated extension did not complete handshake: %v\n%s\n%s", err, frames, processOutput.String())
	}

	lines := bytes.Split(bytes.TrimSpace(frames), []byte{'\n'})
	if len(lines) != 2 {
		t.Fatalf("bridge frames = %q", frames)
	}
	var hello Frame
	if err := json.Unmarshal(lines[0], &hello); err != nil {
		t.Fatal(err)
	}
	if err := hello.Validate(); err != nil || hello.Kind != "hello" {
		t.Fatalf("hello = %+v, %v", hello, err)
	}
	var payload Hello
	if err := DecodePayload(hello.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.SessionID != testCopilotSession || payload.ProjectRoot != root || payload.ExtensionPID <= 0 {
		t.Fatalf("hello payload = %+v", payload)
	}
	var goodbye Frame
	if err := json.Unmarshal(lines[1], &goodbye); err != nil {
		t.Fatal(err)
	}
	if err := goodbye.Validate(); err != nil || goodbye.Kind != "goodbye" {
		t.Fatalf("goodbye = %+v, %v", goodbye, err)
	}
}

func TestGeneratedCopilotExtensionRootAuthorizationAndInitialContext(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	resultPath := filepath.Join(root, "sdk-result.json")
	fakeTeamup := filepath.Join(root, "teamup")
	bridge := strings.Join([]string{
		"#!" + node,
		"const readline = require('node:readline');",
		"const rl = readline.createInterface({ input: process.stdin });",
		"let subject = '';",
		"let updateChecks = 0;",
		"let applicationRequests = 0;",
		"rl.on('line', (line) => {",
		"  const frame = JSON.parse(line);",
		"  if (frame.kind === 'hello') {",
		"    subject = frame.payload.session_id;",
		"    process.stdout.write(JSON.stringify({ version: 1, kind: 'event', method: 'bridge.ready', payload: { adapter_id: 'teamup.copilot', adapter_version: '1', native_subject: subject, chat_enabled: true } }) + '\\n');",
		"  } else if (frame.kind === 'request') {",
		"    let payload;",
		"    if (frame.method === 'bridge.ping') {",
		"      if (JSON.stringify(frame.payload) !== '{}') process.exit(31);",
		"      payload = { ok: true, chat_enabled: true };",
		"    }",
		"    else if (frame.method === 'chat.onboard') payload = { member_id: 'member-root', channel_ids: ['channel-1'], instructions: [{ channel_id: 'channel-1', text: 'Use exact evidence.', revision: 1 }] };",
		"    else if (frame.method === 'chat.status') {",
		"      applicationRequests++;",
		"      const concurrent = applicationRequests > 1;",
		"      setTimeout(() => {",
		"        applicationRequests--;",
		"        process.stdout.write(JSON.stringify({ version: 1, kind: 'response', id: frame.id, payload: { attached: true, connected: true, concurrent, attachment: { member_id: 'member-root', channel_ids: ['channel-1'], instructions: [] } } }) + '\\n');",
		"      }, 75);",
		"      return;",
		"    }",
		"    else if (frame.method === 'chat.instruction_updates') payload = { changed: ++updateChecks === 1 };",
		"    else if (frame.method === 'chat.send_budget') process.exit(32); // sends return at admission; there is no wait budget",
		"    else if (frame.method === 'chat.snapshot') process.exit(33); // invisible snapshots must not consume model context",
		"    else if (frame.method === 'chat.send') payload = { ...frame.payload, instruction_updates: [{ channel_id: 'channel-1', text: 'First-send context.', revision: 2 }] };",
		"    else payload = {};",
		"    process.stdout.write(JSON.stringify({ version: 1, kind: 'response', id: frame.id, payload }) + '\\n');",
		"  } else if (frame.kind === 'goodbye') process.exit(0);",
		"});",
	}, "\n") + "\n"
	if err := os.WriteFile(fakeTeamup, []byte(bridge), 0o700); err != nil {
		t.Fatal(err)
	}

	moduleDirectory := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
	if err := os.MkdirAll(moduleDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moduleDirectory, "package.json"), []byte("{\"type\":\"module\",\"exports\":{\"./extension\":\"./extension.mjs\"}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeSDK := strings.Join([]string{
		"import { writeFileSync } from 'node:fs';",
		"export async function joinSession(options) {",
		"  if (options.tools.length !== 28) throw new Error('missing Teamup tools');",
		"  if (options.tools.some(tool => tool.name === 'teamup_reply')) throw new Error('retired reply tool advertised');",
		"  const send = options.tools.find(tool => tool.name === 'teamup_send');",
		"  if (!send.parameters.properties.reply_to_message_id || send.parameters.required.includes('reply_to_message_id')) throw new Error('optional reply target missing');",
		"  if (Object.keys(send.parameters.properties).sort().join(',') !== 'acknowledge_ids,attachment_paths,channel_id,format,idempotency_key,mentions,priority,question_batch,recipient_member_ids,reply_by,reply_to_message_id,reply_within_ms,text' || send.parameters.additionalProperties !== false || send.parameters.properties.attachment_paths.type !== 'array' || send.parameters.required.includes('attachment_paths') || send.parameters.properties.acknowledge_ids.type !== 'array' || send.parameters.required.includes('acknowledge_ids')) throw new Error('send schema changed: ' + JSON.stringify(send.parameters));",
		"  if (send.parameters.properties.reply_by.type.join(',') !== 'string,null' || send.parameters.properties.reply_within_ms.type.join(',') !== 'integer,null' || send.parameters.properties.reply_within_ms.minimum !== 1) throw new Error('reply deadline schema changed');",
		"  if (send.parameters.properties.priority.type !== 'string' || 'enum' in send.parameters.properties.priority) throw new Error('send schema validates priority locally: ' + JSON.stringify(send.parameters.properties.priority));",
		"  const listeners = new Map();",
		"  const session = { sessionId: '" + testCopilotSession + "', log: async () => {}, on: (name, callback) => { listeners.set(name, callback); return () => {}; } };",
		"  setTimeout(async () => {",
		"    const result = {};",
		"    try {",
		"      const start = await options.hooks.onSessionStart({ sessionId: session.sessionId }, { sessionId: session.sessionId });",
		"      result.initialContext = start?.additionalContext;",
		"      result.denied = await options.hooks.onPreToolUse({ toolName: 'teamup_status', sessionId: 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa' }, { sessionId: session.sessionId });",
		"      result.deniedInvocation = await options.hooks.onPreToolUse({ toolName: 'teamup_status', sessionId: session.sessionId }, { sessionId: 'dddddddd-dddd-4ddd-8ddd-dddddddddddd' });",
		"      result.allowed = await options.hooks.onPreToolUse({ toolName: 'teamup_status', sessionId: session.sessionId }, { sessionId: session.sessionId });",
		"      result.allowedSecond = await options.hooks.onPreToolUse({ toolName: 'teamup_status', sessionId: session.sessionId }, { sessionId: session.sessionId });",
		"      result.allowedExpiring = await options.hooks.onPreToolUse({ toolName: 'teamup_status', sessionId: session.sessionId }, { sessionId: session.sessionId });",
		"      const tool = options.tools.find((candidate) => candidate.name === 'teamup_status');",
		"      try { await tool.handler({}, { sessionId: 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb', toolCallId: 'wrong-session', toolName: 'teamup_status' }); result.wrongHandlerSessionDenied = false; } catch { result.wrongHandlerSessionDenied = true; }",
		"      const toolResults = await Promise.all([",
		"        tool.handler({}, { sessionId: session.sessionId, toolCallId: 'allow-1', toolName: 'teamup_status' }),",
		"        tool.handler({}, { sessionId: session.sessionId, toolCallId: 'allow-2', toolName: 'teamup_status' }),",
		"      ]);",
		"      result.toolResult = toolResults[0];",
		"      result.secondToolResult = toolResults[1];",
		"      try { await tool.handler({}, { sessionId: session.sessionId, toolCallId: 'allow-1', toolName: 'teamup_status' }); result.replayDenied = false; } catch { result.replayDenied = true; }",
		"      await new Promise((resolve) => setTimeout(resolve, 50));",
		"      try { await tool.handler({}, { sessionId: session.sessionId, toolCallId: 'expired-1', toolName: 'teamup_status' }); result.expiredDenied = false; } catch { result.expiredDenied = true; }",
		"      result.updateNotice = await options.hooks.onUserPromptSubmitted({ sessionId: session.sessionId }, { sessionId: session.sessionId });",
		"      result.unchangedNotice = await options.hooks.onUserPromptSubmitted({ sessionId: session.sessionId }, { sessionId: session.sessionId });",
		"      try { await tool.handler({}, { sessionId: session.sessionId, toolCallId: 'bypass-1', toolName: 'teamup_status' }); result.bypassDenied = false; } catch { result.bypassDenied = true; }",
		"      result.sendTargets = [];",
		"      result.sendInstructions = [];",
		"      for (const target of ['', 'msg_parent']) {",
		"        await options.hooks.onPreToolUse({ toolName: 'teamup_send', sessionId: session.sessionId }, { sessionId: session.sessionId });",
		"        const input = { idempotency_key: 'send-' + target, channel_id: 'channel-1', recipient_member_ids: ['member-peer'], text: 'hello', ...(target ? { reply_to_message_id: target } : {}) };",
		"        const sent = await send.handler(input, { sessionId: session.sessionId, toolCallId: 'send-' + target, toolName: 'teamup_send' });",
		"        result.sendTargets.push(JSON.parse(sent.textResultForLlm).reply_to_message_id ?? '');",
		"        result.sendInstructions.push(JSON.parse(sent.textResultForLlm).instruction_updates);",
		"      }",
		"    } catch (error) { result.error = String(error?.stack ?? error); }",
		"    writeFileSync(process.env.TEAMUP_SDK_RESULT, JSON.stringify(result));",
		"    listeners.get('session.shutdown')?.();",
		"  }, 50);",
		"  return session;",
		"}",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "extension.mjs"), []byte(fakeSDK), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, fakeTeamup, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	shortHeartbeat := bytes.Replace(plan.Changes[0].After, []byte("  }, 5000);\n"), []byte("  }, 50);\n"), 1)
	if bytes.Equal(shortHeartbeat, plan.Changes[0].After) {
		t.Fatal("could not shorten generated heartbeat interval for the fixture")
	}
	shortAuthorizationExpiry := bytes.Replace(shortHeartbeat, []byte(", 30000);\n"), []byte(", 20);\n"), 1)
	if bytes.Equal(shortAuthorizationExpiry, shortHeartbeat) {
		t.Fatal("could not shorten generated tool authorization expiry for the fixture")
	}
	plan.Changes[0].After = shortAuthorizationExpiry
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, plan.Changes[0].Path)
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_SDK_RESULT="+resultPath)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	var data []byte
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err = os.ReadFile(resultPath)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = stdin.Close()
	if waitErr := command.Wait(); waitErr != nil {
		t.Fatalf("extension authorization fixture failed: %v\n%s", waitErr, output.String())
	}
	if err != nil {
		t.Fatalf("authorization result missing: %v\n%s", err, output.String())
	}
	var result struct {
		InitialContext string `json:"initialContext"`
		Denied         struct {
			PermissionDecision string `json:"permissionDecision"`
		} `json:"denied"`
		DeniedInvocation struct {
			PermissionDecision string `json:"permissionDecision"`
		} `json:"deniedInvocation"`
		Allowed struct {
			PermissionDecision string `json:"permissionDecision"`
		} `json:"allowed"`
		AllowedSecond struct {
			PermissionDecision string `json:"permissionDecision"`
		} `json:"allowedSecond"`
		AllowedExpiring struct {
			PermissionDecision string `json:"permissionDecision"`
		} `json:"allowedExpiring"`
		ToolResult struct {
			Text string `json:"textResultForLlm"`
		} `json:"toolResult"`
		SecondToolResult struct {
			Text string `json:"textResultForLlm"`
		} `json:"secondToolResult"`
		UpdateNotice struct {
			AdditionalContext string `json:"additionalContext"`
		} `json:"updateNotice"`
		UnchangedNotice           any             `json:"unchangedNotice"`
		ReplayDenied              bool            `json:"replayDenied"`
		BypassDenied              bool            `json:"bypassDenied"`
		WrongHandlerSessionDenied bool            `json:"wrongHandlerSessionDenied"`
		ExpiredDenied             bool            `json:"expiredDenied"`
		SendTargets               []string        `json:"sendTargets"`
		SendInstructions          [][]instruction `json:"sendInstructions"`
		Error                     string          `json:"error"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if result.Error != "" || result.Denied.PermissionDecision != "deny" || result.DeniedInvocation.PermissionDecision != "deny" ||
		result.Allowed.PermissionDecision != "allow" || result.AllowedSecond.PermissionDecision != "allow" || result.AllowedExpiring.PermissionDecision != "allow" ||
		!result.ReplayDenied || !result.BypassDenied || !result.WrongHandlerSessionDenied || !result.ExpiredDenied {
		t.Fatalf("authorization result = %s", data)
	}
	if !strings.Contains(result.InitialContext, "Use exact evidence.") || strings.Contains(result.InitialContext, testCopilotSession) {
		t.Fatalf("initial context = %q", result.InitialContext)
	}
	if !strings.Contains(result.ToolResult.Text, "member-root") || strings.Contains(result.ToolResult.Text, testCopilotSession) {
		t.Fatalf("tool result = %q", result.ToolResult.Text)
	}
	if strings.Contains(result.ToolResult.Text, `"concurrent":true`) || strings.Contains(result.SecondToolResult.Text, `"concurrent":true`) {
		t.Fatalf("concurrent application requests crossed the bridge: %s", data)
	}
	if !strings.Contains(result.UpdateNotice.AdditionalContext, "teamup_read_instructions") ||
		strings.Contains(result.UpdateNotice.AdditionalContext, "Use exact evidence.") || result.UnchangedNotice != nil {
		t.Fatalf("instruction notices = %s", data)
	}
	if len(result.SendTargets) != 2 || result.SendTargets[0] != "" || result.SendTargets[1] != "msg_parent" {
		t.Fatalf("send reply targets not forwarded: %s", data)
	}
	if len(result.SendInstructions) != 2 {
		t.Fatalf("send instructions not forwarded: %s", data)
	}
	for _, updates := range result.SendInstructions {
		if len(updates) != 1 || updates[0].ChannelID != "channel-1" || updates[0].Text != "First-send context." || updates[0].Revision != 2 {
			t.Fatalf("actual send result lost context: %s", data)
		}
	}
}

func TestGeneratedCopilotExtensionQueueWakeStaysSummaryAtIdleAndBusy(t *testing.T) {
	runCopilotNativePolicyFixture(t, false)
}

func runCopilotNativePolicyFixture(t *testing.T, policyHints bool) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	bridgeResult := filepath.Join(root, "bridge-result.json")
	sdkResult := filepath.Join(root, "sdk-result.json")
	fakeTeamup := filepath.Join(root, "teamup")
	bridge := strings.Join([]string{
		"#!" + node,
		"const { writeFileSync } = require('node:fs');",
		"const readline = require('node:readline');",
		"const rl = readline.createInterface({ input: process.stdin });",
		"const signals = [];",
		"const exact = (value, keys) => value && typeof value === 'object' && !Array.isArray(value) && Object.keys(value).sort().join(',') === [...keys].sort().join(',');",
		"const respond = (id, payload) => process.stdout.write(JSON.stringify({ version: 1, kind: 'response', id, payload }) + '\\n');",
		"const event = (method, payload) => process.stdout.write(JSON.stringify({ version: 1, kind: 'event', method, payload }) + '\\n');",
		"rl.on('line', (line) => {",
		"  const frame = JSON.parse(line);",
		"  if (frame.kind === 'hello') {",
		"    event('bridge.ready', { adapter_id: 'teamup.copilot', adapter_version: '1', native_subject: frame.payload.session_id, chat_enabled: true });",
		"    event('mailbox.wake', { prompt: 'Teamup: 1 unread; from Alice. Read inbox.', content: 'PRIVATE busy queue body' });",
		"  } else if (frame.kind === 'request' && frame.method === 'session.signal') {",
		"    if (frame.payload.kind === 'error') { if (!exact(frame.payload, ['kind', 'error_type']) || frame.payload.error_type !== 'quota') process.exit(34); }",
		"    else if (!exact(frame.payload, ['kind']) || !['working', 'idle'].includes(frame.payload.kind)) process.exit(35);",
		"    signals.push(frame.payload); respond(frame.id, { recorded: true });",
		// A later wake-up is enqueued too; an invalid one retires the bridge.
		"    if (signals.length === 5) { event('mailbox.wake', { prompt: 'Teamup: 2 unread; from Alice. Read inbox.', content: 'PRIVATE idle queue body' }); setTimeout(() => event('mailbox.wake', {}), 100); }",
		"  } else if (frame.kind === 'request' && frame.method === 'bridge.ping') respond(frame.id, { ok: true, chat_enabled: true });",
		"  else if (frame.kind === 'goodbye') { writeFileSync(process.env.TEAMUP_BRIDGE_RESULT, JSON.stringify({ signals })); process.exit(0); }",
		"  else if (frame.kind === 'request') respond(frame.id, {});",
		"});",
	}, "\n") + "\n"
	if policyHints {
		bridge = strings.Replace(bridge, "event('mailbox.wake', { prompt: 'Teamup: 1 unread; from Alice. Read inbox.', content: 'PRIVATE busy queue body' });", "event('room.instructions.changed', {prompt:'unknown policy hint'}); event('mailbox.wake', { prompt: 'Teamup: 1 unread; from Alice. Read inbox.', content: 'PRIVATE busy queue body' });", 1)
		bridge = strings.Replace(bridge, "signals.push(frame.payload); respond(frame.id, { recorded: true });", "signals.push(frame.payload); respond(frame.id, { recorded: true }); event('room.instructions.changed', {prompt:'policy hint '+signals.length});", 1)
	}

	if err := os.WriteFile(fakeTeamup, []byte(bridge), 0o700); err != nil {
		t.Fatal(err)
	}

	moduleDirectory := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
	if err := os.MkdirAll(moduleDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moduleDirectory, "package.json"), []byte("{\"type\":\"module\",\"exports\":{\"./extension\":\"./extension.mjs\"}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The first enqueue emits the SDK signals: by then bridge.ready was
	// processed, so production does not discard them.
	fakeSDK := strings.Join([]string{
		"import { writeFileSync } from 'node:fs';",
		"export async function joinSession(options) {",
		"  const listeners = new Map();",
		"  const sends = [];",
		"  const session = {",
		"    sessionId: '" + testCopilotSession + "', log: async () => {},",
		"    send: async (input) => {",
		"      sends.push(input); writeFileSync(process.env.TEAMUP_SDK_RESULT, JSON.stringify(sends));",
		"      if (sends.length === 1) setTimeout(() => {",
		"        listeners.get('assistant.turn_start')?.({ type: 'assistant.turn_start', data: {} });",
		"        listeners.get('assistant.turn_start')?.({ type: 'assistant.turn_start', agentId: 'subagent-1', data: {} });",
		"        listeners.get('session.error')?.({ type: 'session.error', data: { errorType: 'quota', message: 'private provider text' } });",
		"        listeners.get('session.idle')?.({ type: 'session.idle', data: {} });",
		"        listeners.get('assistant.turn_start')?.({ type: 'assistant.turn_start', data: {} });",
		"        listeners.get('session.idle')?.({ type: 'session.idle', data: {} });",
		"      }, 0);",
		"      return 'native-message-' + sends.length;",
		"    },",
		"    on: (name, callback) => { listeners.set(name, callback); return () => listeners.delete(name); },",
		"  };",
		"  return session;",
		"}",
	}, "\n") + "\n"
	if policyHints {
		fakeSDK = strings.Replace(fakeSDK, "return 'native-message-' + sends.length;", "if (input.prompt.startsWith('policy hint')) throw new Error('uncertain policy enqueue'); return 'native-message-' + sends.length;", 1)
		fakeSDK = strings.Replace(fakeSDK, "}, 0);", "}, 0); if (sends.length===1) setTimeout(()=>{listeners.get('assistant.turn_start')?.({type:'assistant.turn_start'});setTimeout(()=>listeners.get('session.idle')?.({type:'session.idle'}),25);},30);", 1)
	}

	if err := os.WriteFile(filepath.Join(moduleDirectory, "extension.mjs"), []byte(fakeSDK), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, fakeTeamup, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, plan.Changes[0].Path)
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_BRIDGE_RESULT="+bridgeResult, "TEAMUP_SDK_RESULT="+sdkResult)
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Run(); err != nil {
		t.Fatalf("generated enqueue fixture failed: %v\n%s", err, output.String())
	}
	sdkData, err := os.ReadFile(sdkResult)
	if err != nil {
		t.Fatal(err)
	}
	var sends []map[string]any
	if err := json.Unmarshal(sdkData, &sends); err != nil {
		t.Fatal(err)
	}
	wantSends := 2
	if policyHints {
		wantSends = 3
	}
	if len(sends) != wantSends || sends[0]["prompt"] != "Teamup: 1 unread; from Alice. Read inbox." || sends[1]["prompt"] != "Teamup: 2 unread; from Alice. Read inbox." {
		t.Fatalf("session.send inputs = %s", sdkData)
	}
	if policyHints && sends[2]["prompt"] != "policy hint 5" {
		t.Fatalf("unknown/busy/unavailable hint submitted or idle hint retried: %s", sdkData)
	}
	for _, send := range sends {
		if send["source"] != "agent-teamup" || send["mode"] != "enqueue" || len(send) != 3 {
			t.Fatalf("session.send input = %s", sdkData)
		}
	}
	bridgeData, err := os.ReadFile(bridgeResult)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Signals []map[string]any `json:"signals"`
	}
	if err := json.Unmarshal(bridgeData, &result); err != nil {
		t.Fatal(err)
	}
	wantSignals := 5
	if policyHints {
		wantSignals = 7
	}
	if len(result.Signals) != wantSignals || result.Signals[0]["kind"] != "working" || result.Signals[1]["error_type"] != "quota" || result.Signals[2]["kind"] != "idle" {
		t.Fatalf("native signals = %s", bridgeData)
	}
}

func TestGeneratedCopilotExtensionKillsBridgeThatClosesOutput(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	pidPath := filepath.Join(root, "bridge.pid")
	logPath := filepath.Join(root, "extension.log")
	fakeTeamup := filepath.Join(root, "teamup")
	bridge := strings.Join([]string{
		"#!" + node,
		"const { writeFileSync } = require(\"node:fs\");",
		"process.on(\"SIGTERM\", () => {});",
		"process.stdin.once(\"data\", (data) => {",
		"  const hello = JSON.parse(String(data).split(\"\\n\")[0]);",
		"  writeFileSync(process.env.TEAMUP_FAKE_PID, String(process.pid));",
		"  process.stdout.write(JSON.stringify({ version: 1, kind: \"event\", method: \"bridge.ready\", payload: { adapter_id: \"teamup.copilot\", adapter_version: \"1\", native_subject: hello.payload.session_id, chat_enabled: true } }) + \"\\n\", () => process.stdout.end());",
		"  setInterval(() => {}, 1000);",
		"});",
	}, "\n") + "\n"
	if err := os.WriteFile(fakeTeamup, []byte(bridge), 0o700); err != nil {
		t.Fatal(err)
	}

	moduleDirectory := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
	if err := os.MkdirAll(moduleDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	packageJSON := "{\"type\":\"module\",\"exports\":{\"./extension\":\"./extension.mjs\"}}\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "package.json"), []byte(packageJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeSDK := strings.Join([]string{
		"import { appendFileSync } from \"node:fs\";",
		"export async function joinSession() {",
		"  return {",
		"    sessionId: \"" + testCopilotSession + "\",",
		"    log: async (message) => appendFileSync(process.env.TEAMUP_FAKE_LOG, String(message) + \"\\n\"),",
		"    on: () => () => {},",
		"  };",
		"}",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "extension.mjs"), []byte(fakeSDK), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanBootstrap(root, fakeTeamup, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, plan.Changes[0].Path)
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_FAKE_PID="+pidPath, "TEAMUP_FAKE_LOG="+logPath)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var processOutput bytes.Buffer
	command.Stdout = &processOutput
	command.Stderr = &processOutput
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(1400*time.Millisecond, func() { _ = stdin.Close() })
	if err := command.Wait(); err != nil {
		t.Fatalf("output-close extension failed: %v\n%s", err, processOutput.String())
	}
	logged, err := os.ReadFile(logPath)
	if err != nil || !bytes.Contains(logged, []byte("output closed unexpectedly")) {
		t.Fatalf("output closure was not diagnosed: %q, %v", logged, err)
	}
	rawPID, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(rawPID))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); err == nil || !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("output-closed bridge PID %d survived escalation: %v", pid, err)
	}
}

func TestGeneratedCopilotExtensionTimesOutAndKillsUnresponsiveBridge(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	pidPath := filepath.Join(root, "bridge.pid")
	logPath := filepath.Join(root, "extension.log")
	fakeTeamup := filepath.Join(root, "teamup")
	stubbornBridge := strings.Join([]string{
		"#!" + node,
		"const { writeFileSync } = require(\"node:fs\");",
		"process.on(\"SIGTERM\", () => {});",
		"process.stdin.once(\"data\", () => {",
		"  writeFileSync(process.env.TEAMUP_FAKE_PID, String(process.pid));",
		"  setInterval(() => {}, 1000);",
		"});",
	}, "\n") + "\n"
	if err := os.WriteFile(fakeTeamup, []byte(stubbornBridge), 0o700); err != nil {
		t.Fatal(err)
	}

	moduleDirectory := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
	if err := os.MkdirAll(moduleDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	packageJSON := "{\"type\":\"module\",\"exports\":{\"./extension\":\"./extension.mjs\"}}\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "package.json"), []byte(packageJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeSDK := strings.Join([]string{
		"import { appendFileSync } from \"node:fs\";",
		"export async function joinSession(options) {",
		"  if (options.tools.length !== 28) throw new Error(\"C2 tools missing\");",
		"  return {",
		"    sessionId: \"" + testCopilotSession + "\",",
		"    log: async (message) => appendFileSync(process.env.TEAMUP_FAKE_LOG, String(message) + \"\\n\"),",
		"    on: () => () => {},",
		"  };",
		"}",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "extension.mjs"), []byte(fakeSDK), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanBootstrap(root, fakeTeamup, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	shortTimeout := bytes.Replace(plan.Changes[0].After, []byte("}, 5000);"), []byte("}, 50);"), 1)
	if bytes.Equal(shortTimeout, plan.Changes[0].After) {
		t.Fatal("could not shorten generated startup timeout for the fixture")
	}
	plan.Changes[0].After = shortTimeout
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, plan.Changes[0].Path)
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_FAKE_PID="+pidPath, "TEAMUP_FAKE_LOG="+logPath)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var processOutput bytes.Buffer
	command.Stdout = &processOutput
	command.Stderr = &processOutput
	started := time.Now()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(1300*time.Millisecond, func() { _ = stdin.Close() })
	if err := command.Wait(); err != nil {
		t.Fatalf("timeout extension failed: %v\n%s", err, processOutput.String())
	}
	if elapsed := time.Since(started); elapsed < time.Second || elapsed > 3*time.Second {
		t.Fatalf("timeout/kill escalation took %s", elapsed)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil || !bytes.Contains(logged, []byte("did not become ready")) {
		t.Fatalf("startup timeout was not logged: %q, %v", logged, err)
	}
	rawPID, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(rawPID))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); err == nil || !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("unresponsive bridge PID %d survived escalation: %v", pid, err)
	}
}
