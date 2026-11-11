# AT-309 SAYWAITING tester cases

Run `python3 acceptance/saywaiting/run.py` from a clean tester-composed checkout.
Requires Go, Docker, the pinned Playwright v1.63.0 image and the shared Web UI dependencies.
No model, signed-in app or live room is used. Both cases use the shared W6 real-room harness,
production Claude MCP connector and committed Web UI assets, desktop only, zero retries.

- A-1/W-1: root hook sequence user_prompt_submit → permission_request → post_tool_use → permission_request → permission_denied → stop. Assert real member activity busy/waiting/busy/waiting/busy/idle, exact waiting reason, matching desktop roster badge and warning tone.
- A-2/W-1: create a real Claude member on base 16549d72, stop connector and room, install the candidate core using the real launcher, restart and reconnect the same subject. Assert retained member facts and waiting status/reason/badge on permission_request.

The fixture excludes only transient activity, presence, observation timestamps and the current session’s connector-build diagnostic (a live projection, not member storage) from the stable-member comparison. It never modifies product or shipping files. Exact head, binary/asset hashes, commands, first failing reports/traces and cleanup are retained under teamup-work/logs/saywaiting/<UTC stamp>.
