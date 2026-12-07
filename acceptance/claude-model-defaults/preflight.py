#!/usr/bin/python3
"""Local protocol preflight only; its mock MCP peer is not acceptance evidence."""
import json
import os
import pathlib
import shutil
import subprocess
import sys

if sys.argv[1:] == ["--mcp-peer"]:
    for line in sys.stdin:
        frame = json.loads(line)
        if "id" not in frame:
            continue
        if frame["method"] == "initialize":
            result = dict(protocolVersion="2025-06-18", capabilities={}, serverInfo=dict(name="local-preflight", version="1"))
        elif frame["method"] == "tools/call":
            assert frame["params"]["name"] == "attach"
            subject = frame["params"]["arguments"]["native_subject"]
            result = dict(content=[dict(type="text", text=json.dumps(dict(attached=True, native_subject=subject)))])
        else:
            raise AssertionError(frame)
        print(json.dumps(dict(jsonrpc="2.0", id=frame["id"], result=result)), flush=True)
    sys.exit(0)

root = pathlib.Path(sys.argv[1])
root.mkdir(mode=0o700)
native = root / "claude-controlled"
shutil.copyfile(pathlib.Path(__file__).with_name("native.py"), native)
native.chmod(0o700)
session = "11111111-1111-4111-8111-111111111111"
uid = "22222222-2222-4222-8222-222222222222"
config = dict(mcpServers=dict(teamup=dict(command="/usr/bin/python3", args=[str(pathlib.Path(__file__).resolve()), "--mcp-peer"])))
env = {name: value for name, value in os.environ.items() if name in {
    "HOME", "PATH", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR", "CODEX_HOME",
    "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"}}
assert "CLAUDE_MODEL_DEFAULT_LEDGER" not in env
frames = [dict(type="user", uuid=uid, session_id=session, message=dict(role="user", content="Controlled onboarding"))]
for sequence, request in enumerate([dict(subtype="list_models"), dict(subtype="get_settings"), dict(subtype="set_model", model="sonnet"), dict(subtype="get_settings")]):
    frames.append(dict(type="control_request", request_id=str(sequence), request=request))
run = subprocess.run([str(native), "--session-id", session, "--mcp-config", json.dumps(config)],
                     input="".join(json.dumps(f)+"\n" for f in frames), text=True,
                     capture_output=True, timeout=10, env=env)
print("FILTERED ENV KEYS:", sorted(env))
print("NATIVE STDOUT:\n" + run.stdout)
print("NATIVE STDERR:\n" + run.stderr)
assert run.returncode == 0, run.returncode
output = [json.loads(line) for line in run.stdout.splitlines()]
assert any(f.get("type") == "system" and f.get("subtype") == "init" for f in output)
assert any(f.get("type") == "result" and f.get("user_message_uuid") == uid and f.get("is_error") is False for f in output)
responses = {f["response"]["request_id"]: f["response"]["response"] for f in output if f["type"] == "control_response"}
assert responses["1"]["applied"] == dict(model=None, effort=None)
assert responses["3"]["applied"] == dict(model="sonnet", effort=None)
ledger = [json.loads(line) for line in (root / "native.ndjson").read_text().splitlines()]
assert [e["kind"] for e in ledger] == ["launch", "attached", "turn_completed", "set_model"]
print("PASS: copied executable records beside itself and completes stream/control protocol without CLAUDE_MODEL_DEFAULT_LEDGER; local mock MCP peer only")
