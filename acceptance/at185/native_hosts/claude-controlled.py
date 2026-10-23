#!/usr/bin/python3
"""Controlled stream-JSON executable: no network, credentials or provider calls."""
import json
import os
import signal
import subprocess
import sys

args = sys.argv[1:]
ledger = os.path.join(os.path.dirname(os.path.abspath(__file__)), "native.ndjson")


def record(kind, **fields):
    with open(ledger, "a") as out:
        out.write(json.dumps(dict(kind=kind, pid=os.getpid(), **fields)) + "\n")


def option(name):
    return args[args.index(name) + 1] if name in args else None


record("launch", args=args)
exit_marker = os.path.join(os.path.dirname(ledger), "exit-next-launch")
if os.path.exists(exit_marker):
    os.unlink(exit_marker)
    record("controlled_early_exit")
    sys.exit(23)
session = option("--session-id") or option("--resume")
model = option("--model")
effort = option("--effort")
state_path = os.path.join(os.path.dirname(ledger), "native-settings-" + session + ".json")
if "--resume" in args:
    with open(state_path) as state_file:
        saved = json.load(state_file)
    model, effort = saved["model"], saved["effort"]


def save_settings():
    with open(state_path, "w") as state_file:
        json.dump(dict(model=model, effort=effort), state_file)


save_settings()
config = json.loads(option("--mcp-config"))["mcpServers"]["teamup"]
env = dict(os.environ, **config.get("env", {}))
proxy = subprocess.Popen([config["command"]] + config["args"], stdin=subprocess.PIPE,
                         stdout=subprocess.PIPE, stderr=sys.stderr, text=True, env=env)


def cleanup(*_):
    proxy.stdin.close()
    try:
        proxy.wait(timeout=3)
    except subprocess.TimeoutExpired:
        proxy.terminate()
        proxy.wait(timeout=3)
    sys.exit(0)


signal.signal(signal.SIGTERM, cleanup)
sequence = 0


def rpc(method, params):
    global sequence
    sequence += 1
    proxy.stdin.write(json.dumps(dict(jsonrpc="2.0", id=sequence, method=method, params=params)) + "\n")
    proxy.stdin.flush()
    while True:
        line = proxy.stdout.readline()
        if not line:
            raise RuntimeError("proxy closed before response")
        response = json.loads(line)
        if response.get("id") != sequence:
            continue
        if "error" in response:
            raise RuntimeError(response)
        result = response["result"]
        if result.get("isError"):
            raise RuntimeError(result)
        return result


rpc("initialize", dict(protocolVersion="2025-06-18", capabilities={}, clientInfo=dict(name="at185-controlled", version="1")))
proxy.stdin.write(json.dumps(dict(jsonrpc="2.0", method="notifications/initialized")) + "\n")
proxy.stdin.flush()


def emit(**fields):
    print(json.dumps(dict(session_id=session, **fields)), flush=True)


attached = False
try:
    for line in sys.stdin:
        frame = json.loads(line)
        if frame["type"] == "control_request":
            request = frame["request"]
            subtype = request["subtype"]
            if subtype == "list_models":
                payload = dict(models=[dict(value="sonnet", resolvedModel="sonnet", displayName="Sonnet")])
            elif subtype == "get_settings":
                payload = dict(applied=dict(model=model, effort=effort))
            elif subtype == "set_model":
                if request["model"] == "not-in-native-catalog":
                    record("model_refused", model=request["model"])
                    emit(type="control_response", response=dict(subtype="error", request_id=frame["request_id"], error="Controlled model not found", error_code="catalog_unknown"))
                    continue
                model = request["model"]
                save_settings()
                record("set_model", model=model)
                payload = {}
            else:
                raise RuntimeError("unsupported control: " + subtype)
            emit(type="control_response", response=dict(subtype="success", request_id=frame["request_id"], response=payload))
            continue
        assert frame["type"] == "user", frame
        uid = frame["uuid"]
        record("user_input", session=session, command=uid, message=frame["message"])
        emit(type="command_lifecycle", command_uuid=uid, state="queued")
        emit(type="command_lifecycle", command_uuid=uid, state="started")
        emit(type="system", subtype="init", claude_code_version="2.1.278",
             capabilities=["interrupt_receipt_v1", "interrupt_cancel_queued_v1", "msg_lifecycle_v1"])
        if not attached:
            receipt = rpc("tools/call", dict(name="attach", arguments=dict(native_subject=session)))
            record("attached", session=session, receipt=receipt)
            attached = True
        emit(type="user", uuid=uid, message=frame["message"])
        emit(type="assistant", message=dict(role="assistant", content="AT185 controlled READY"))
        emit(type="result", subtype="success", terminal_reason="completed", is_error=False,
             result="AT185 controlled READY", user_message_uuid=uid)
        emit(type="command_lifecycle", command_uuid=uid, state="completed")
        record("turn_completed", session=session, command=uid, model=model, effort=effort)
finally:
    cleanup()
