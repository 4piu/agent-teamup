# AT-166 native acceptance cases

Use a scratch room and a fresh project for each case. Use the owner's signed-in
apps, disable Copilot sync and automatic updates for the run, and record only the
session IDs and processes created by these cases. Keep the room quiet and send
no model prompts. Record the candidate head, app versions, worker and native
session IDs, command results and native observations.

For each Remove, send `POST /v1/workers/<member>/commands` as the scratch-room
operator with `kind: "remove"`, `args: {"conversation": "delete"}` and a fresh
idempotency key. Read the final command and its steps. Admission of the command
alone does not establish successful removal.

## AT-166a A-1 — Copilot removes a stopped conversation

1. Start a named Copilot session in the scratch project and exit without sending
   a prompt. Verify its exact ID is visible in Copilot's native resume picker
   and in a fresh SDK `session.list` filtered to the scratch project. Use
   `copilot --no-auto-update --sync-session=off --headless --stdio` for the list.
2. Use Add existing to attach that exact ID to a managed Copilot worker. Confirm
   the worker runs the same conversation. Using an existing session avoids the
   automatic model turn in Copilot's Create path. If the new session cannot be
   adopted, record the missing fixture precondition.
3. Stop the worker, verify its process exited, and check the ID is still listed.
   Issue Remove with delete and require the command and deletion step to succeed.
4. Recheck with a fresh native SDK process. The ID must be absent from
   `session.list`. In Copilot's terminal, `/resume <id>` must report
   `No session, task, or name matched '<id>'`.

## AT-166a A-3 — Copilot refuses a conversation still in use

Repeat the setup through the managed worker's Stop, using a separate owned ID.
Resume that ID in a fresh native Copilot process and leave it open without a
prompt. Verify it really opened the target. Issue Remove with delete. Require a
failed Remove step with `Copilot is still using this conversation.`. The
native process must stay open and the exact ID must remain in a fresh
`session.list`. Close the owned process before cleaning up its session.

## AT-166b A-1 — Claude Code removes the transcript and its directory

1. Create and stop a real managed Claude worker in the scratch project without
   sending a model prompt. Record its UUID and verify that the worker process
   has exited. The target transcript must already exist and the native resume
   picker must list the target. If the model-free path fails to persist the
   transcript, record the missing fixture precondition. Use a local
   session action such as `/rename` only if it persists the owned session
   without a model turn.
2. Ensure the parallel `<id>/` directory exists next to the transcript. If the
   app did not create it, create the directory and put a marker inside. Keep a
   separate scratch-owned sibling marker to detect collateral deletion.
3. Issue Remove with delete and require successful completion. Check that the
   exact `<id>.jsonl` and `<id>/` paths are absent and the sibling marker
   remains. Check that the native resume picker omits the target.
4. Run the following from the same project and require exit 1 with
   `No conversation found with session ID: <id>`.

   ```sh
   claude -p --verbose --input-format stream-json --output-format stream-json \
     --strict-mcp-config --mcp-config '{"mcpServers":{}}' --resume "$id" </dev/null
   ```

## AT-166b A-4 — Claude Code accepts an already absent conversation

Use a second scratch-owned worker and confirm its process has exited. Move any
transcript and associated directory for only that UUID to scratch storage, and
verify both original paths are absent. Remove with delete. The command and
deletion step must succeed, and both paths must remain absent.

Close only the apps and room started here. Remove only the recorded scratch
sessions and paths. Retain the command evidence with the install logs.
