#!/usr/bin/env python3
"""Use a running room through its local socket, for the installer harness.

    room_seed.py seed SOCKET    put members, messages, a question and an agent in the room
    room_seed.py read SOCKET    print the room's members and messages as JSON

Only the standard library; the room's local API is the only thing it talks to.
"""

import http.client
import json
import socket
import sys
import time


class Unix(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__("teamup.local", timeout=30)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.settimeout(30)
        self.sock.connect("\0" + self.path[1:] if self.path.startswith("@") else self.path)


counter = 0


def call(path, method, route, body=None, handle=None):
    global counter
    counter += 1
    headers = {"Content-Type": "application/json"}
    if handle:
        headers["Authorization"] = "TeamupSession " + handle
    if method != "GET":
        headers["Idempotency-Key"] = "seed-%d-%d" % (time.time_ns(), counter)
    connection = Unix(path)
    connection.request(method, route, json.dumps(body) if body is not None else None, headers)
    response = connection.getresponse()
    data = response.read()
    connection.close()
    if response.status >= 300:
        raise SystemExit("%s %s: %d %s" % (method, route, response.status, data.decode(errors="replace")))
    return json.loads(data) if data else {}


def operator(path):
    session = call(path, "POST", "/v1/sessions/operator", {"connector_protocol": 1, "attach_human": True})
    return session["session_handle"]


def members(path, handle):
    listed = call(path, "GET", "/v1/members", handle=handle)
    return listed.get("members", listed.get("items", []))


def messages(path, handle):
    found, cursor = [], None
    while True:
        route = "/v1/messages?limit=100" + ("&cursor=" + cursor if cursor else "")
        page = call(path, "GET", route, handle=handle)
        found += page.get("messages", page.get("items", []))
        cursor = page.get("next_cursor")
        if not cursor:
            return found


def seed(path):
    handle = operator(path)
    joined = call(path, "POST", "/v1/sessions/agent:join", {
        "connector_protocol": 1, "adapter_id": "install-test-agent", "adapter_version": "1",
        "subject_namespace": "install-test", "subject_value": "agent-one", "display_name": "Ada the Agent",
        "idempotency_key": "seed-join-agent-one"})
    agent = joined["member"]["id"]
    channel = call(path, "GET", "/v1/channels", handle=handle)
    channels = channel.get("channels", channel.get("items", []))
    channel_id = channels[0]["id"]
    sent = []
    for text in ("Hello from the older release.", "A second message, kept through the update.", "A third one."):
        reply = call(path, "POST", "/v1/messages", {
            "channel_id": channel_id, "recipient_member_ids": [agent],
            "content": {"format": "text/plain", "text": text}}, handle)
        sent.append(reply["message"]["id"])
    asked = call(path, "POST", "/v1/messages", {
        "channel_id": channel_id, "recipient_member_ids": [agent],
        "content": {"format": "text/plain", "text": "Which colour should the banner be?"},
        "question_batch": {"answerer_member_id": agent, "questions": [{
            "id": "colour", "prompt": "Which colour?",
            "choices": [{"id": "blue", "label": "Blue"}, {"id": "green", "label": "Green"}]}]}}, handle)
    sent.append(asked["message"]["id"])
    print(json.dumps({"agent": agent, "messages": len(sent)}))


def read(path):
    handle = operator(path)
    listed = members(path, handle)
    stored = messages(path, handle)
    print(json.dumps({
        "members": sorted(m.get("display_name", "") for m in listed),
        "messages": sorted(m["content"]["text"] for m in stored if m.get("content", {}).get("text")),
    }))


if __name__ == "__main__":
    if len(sys.argv) != 3 or sys.argv[1] not in ("seed", "read"):
        raise SystemExit(__doc__)
    {"seed": seed, "read": read}[sys.argv[1]](sys.argv[2])
