# AT-348 tester-first cases

## Changelog

- 2026-11-30: spec c1195b3: A-7 waits for the first conversation-bearing status call after restart; diagnostic text checks read connector .log files; destroy coverage U-9 remains developer-owned.

- 2026-11-30: initial cases from the frozen AT-348 contract; model-free real-process hooks, tmux injection and install/uninstall checks; native cases reserved for the reviewed candidate.

Contract: `dev-notes/implementation/2026-11-29-at345-antigravity-byoc-contract-claude.md`.
Wire oracle: `dev-notes/implementation/interfaces/at345-byoc.yaml`.
Product control: `dae48e3c868138aba2215842b01a99d4238e044a`.
These tests do not operate on the live room or start a real model. Theo owns the later assigned acceptance; this checkpoint proves feature absence on main.

## Cases

| ID | Plain-English case and strict oracle | Rules / execution |
|---|---|---|
| A-1 | Start the actual own-app connector in a new scratch room, with no TMUX/TMUX_PANE or managed environment. List exactly 25 tools, none exposing session_id. Join with the canonical conversation UUID in `_meta`, then read status. Send urgent mail from an independent CLI session. Run the actual hook command with PreInvocation at invocation 1: its injectSteps contains that mail and batch header. It is not Seen until the later recorded PostInvocation with that header. Send normal mail: fullyIdle=false Stop and PreInvocation print `{}`; fullyIdle=true Stop prints continue with the normal prompt, and the next PreInvocation accepts it. Both receipts become Seen. The exact no-tmux idle note is logged once for the connector process, even across both deliveries. | AB-1,4,5,10–14,16; executable `TestA1HooksRealConnector`. |
| A-2 | In a scratch project, install the workspace MCP/hooks with the owner's signed-in agy. Use gemini-3.8-flash · low. Start it in an owned tmux pane, accept only this scratch folder's trust prompt, confirm tools listed, ask it to join. The Antigravity member appears and tool calls require no approval. | AB-1,18; native, later reviewed head. |
| A-3 | A-2 idle: send one mail. Its prompt reaches that owned pane once, starts a turn, becomes Seen, and activity changes busy then idle. A supplementary model-free test starts a controlled MCP client inside a private real tmux server/pane, sends urgent mail, and accepts only the batch header that actually reaches terminal input. | AB-6,7,15; executable `TestA3TmuxInjection` is transport proof, not real-agy acceptance. |
| A-4 | A-2 working on a bounded long task: send urgent mail. Observe Antigravity queue it as a separate prompt; it runs after the task and becomes accepted only then. Capture pane/history and delivery records to prove no second paste while busy. | AB-6–8; native; same owned session, no unrelated turns. |
| A-5 | Run signed-in agy outside tmux, joined. Normal mail while working continues the same turn at its end; normal mail while idle stays unread until the person's next prompt, then lands at its turn's end. The exact once-per-process note is `Antigravity reads new Teamup messages while it works. While Antigravity is idle, they wait until you send it a message.` It describes the idle limitation, never claims an idle push. | AB-10–12,14; native; A-1 supplements the delivery/no-tmux-note proof model-free. |
| A-6 | In A-5's running turn that calls a tool, send urgent mail. It becomes an injected user message at the next PreInvocation (including invocation 1), later header-bearing hook accepts, and Seen follows. | AB-10,12; native. |
| A-7 | In a scratch process with a taken but unconfirmed batch, kill only the owned connector. At the next agy session it restarts with no active attachment. Before any conversation-bearing Teamup tool call, verify no mail is delivered and it remains waiting in the room. Make exactly one status tool call naming the same member conversation through _meta; only then does delivery resume and replay with a new batch ID. Each message reaches the conversation at most twice. Retain the restart, status-call and delivery ordering, both batch IDs and exact receipt boundaries. | §3.7, AB-1, AB-16; native; no live process touched. |
| A-8 | In the joined scratch session, have the model use the person's own MCP tool and a shell tool. Both behave as without Teamup; no PreToolUse handler exists and no tool is denied by Teamup. | AB-5; native. |
| A-9 | Install, reinstall, then uninstall only the scratch project's setup. The workspace entries exist, no PreToolUse exists, the user rule exists and is not duplicated. Uninstall removes only Teamup's workspace entries, keeps the shared permission rule and unrelated entries byte-for-byte, prints the rule-kept line; diagnostics says not_installed and names the user rule file. | AB-18–20; executable `TestA9InstallUninstall` uses a disposable home because it explicitly tests user settings. Native A-2 project also gets this cleanup. |

## Method and limits

- Exact diagnostic text assertions read `.teamup/logs/connectors/<member>.log`, as amended in spec c1195b3; delivery traces alone are not evidence for those texts. The executable helper already scans `.log` as well as `.trace`.
- The added destroy dry-run/removal/foreign-entry preservation check is developer-owned U-9. It does not replace A-9 uninstall acceptance.

- Executable cases are above unit: they launch the exact core binary and actual MCP/hook processes against real fresh rooms. MCP client and tmux peer stand in for the native app; neither replaces the connector, server or delivery actor. No mock connector or direct receipt mutation is used.
- Build and execute once: `python3 acceptance/at348/run.py --product-base <exact base> --evidence <new absolute directory>`; the runner records tester head, binary SHA-256, command, resource samples and first failure. No root suite or browser run.
- Isolate HOME/XDG only for these model-free fixtures and setup/uninstall settings tests. Actual agy acceptance uses the owner's signed-in app from a scratch folder, never logs it out, records every created conversation ID and deletes only those IDs. No disposable home for ordinary native operation.
- Real-app turns require the assigned reviewed head and the minimum turn grant. This tests-first checkpoint spends zero. Dave's current assignment says one real turn; A-2–A-8 contain several distinct native journeys, so this checkpoint does not claim they ran or silently exceed that bound. Theo's later acceptance assignment must name which native sequence/turns are authorized.
- A missing tmux executable fails the model-free tmux check visibly; it is never converted into a passing no-tmux case. The hooks route is separately tested with all inherited tmux variables removed.
- S-1 is an install smoke, outside this task; it needs live authorization.

Cleanup: each model-free case closes its MCP session, stops its own server and private tmux server, and removes its short scratch room. The runner removes its owned build directory and retains evidence outside the worktree. Native acceptance removes only its created sessions and scratch setup.
