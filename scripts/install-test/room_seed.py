#!/usr/bin/env python3
"""Use a running room through its local socket, for the installer harness.

    room_seed.py seed SOCKET    put members, messages, a question and an agent in the room
    room_seed.py read SOCKET    print the room's members and messages, by ID, as JSON
    room_seed.py holds READ SEEDED   succeed only if the read holds the seeded agent and messages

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


def need(document, key, what):
    if not isinstance(document, dict) or not isinstance(document.get(key), list):
        raise SystemExit("%s: the room's answer has no %r list: %r" % (what, key, document))
    return document[key]


def members(path, handle):
    return need(call(path, "GET", "/v1/members", handle=handle), "members", "members")


def messages(path, handle):
    # The fixture fits one page; a longer answer is a set-up failure.
    page = call(path, "GET", "/v1/messages?limit=100", handle=handle)
    found = need(page, "messages", "messages")
    if page.get("has_more") is not False:
        raise SystemExit("messages: the room reports more than one page (has_more=%r)" % (page.get("has_more"),))
    return found


def seed(path):
    handle = operator(path)
    joined = call(path, "POST", "/v1/sessions/agent:join", {
        "connector_protocol": 1, "adapter_id": "install-test-agent", "adapter_version": "1",
        "subject_namespace": "install-test", "subject_value": "agent-one", "display_name": "Ada the Agent",
        "idempotency_key": "seed-join-agent-one"})
    agent = joined["member"]["id"]
    channels = need(call(path, "GET", "/v1/channels", handle=handle), "channels", "channels")
    if not channels:
        raise SystemExit("channels: the room has none")
    channel_id = channels[0]["id"]
    sent = []
    texts = []
    for text in ("Hello from the older release.", "A second message, kept through the update.", "A third one."):
        reply = call(path, "POST", "/v1/messages", {
            "channel_id": channel_id, "recipient_member_ids": [agent],
            "content": {"format": "text/plain", "text": text}}, handle)
        sent.append(reply["message"]["id"])
        texts.append(text)
    asked = call(path, "POST", "/v1/messages", {
        "channel_id": channel_id, "recipient_member_ids": [agent],
        "content": {"format": "text/plain", "text": "Which colour should the banner be?"},
        "question_batch": {"answerer_member_id": agent, "questions": [{
            "id": "colour", "prompt": "Which colour?",
            "choices": [{"id": "blue", "label": "Blue"}, {"id": "green", "label": "Green"}]}]}}, handle)
    sent.append(asked["message"]["id"])
    texts.append("Which colour should the banner be?")
    print(json.dumps({"agent": agent, "messages": dict(zip(sent, texts))}))


def read(path):
    handle = operator(path)
    listed = members(path, handle)
    stored = messages(path, handle)
    print(json.dumps({
        "members": {m["id"]: m.get("display_name", "") for m in listed},
        "messages": {m["id"]: m["content"]["text"] for m in stored if m.get("content", {}).get("text")},
    }, sort_keys=True))


def holds(read_file, seeded_file):
    """Exit 0 only when the agent and every seeded message, by ID and text, are in the read."""
    read_now = json.load(open(read_file))
    seeded = json.load(open(seeded_file))
    if seeded["agent"] not in read_now["members"] or "Owner" not in read_now["members"].values():
        raise SystemExit("the seeded agent or the owner is missing from the members")
    if len(seeded["messages"]) != 4:
        raise SystemExit("the seed did not record four messages")
    for identity, text in seeded["messages"].items():
        if read_now["messages"].get(identity) != text:
            raise SystemExit("seeded message %s is missing or changed" % identity)


if __name__ == "__main__":
    if sys.argv[1:2] == ["holds"] and len(sys.argv) == 4:
        holds(sys.argv[2], sys.argv[3])
    elif len(sys.argv) == 3 and sys.argv[1] in ("seed", "read"):
        {"seed": seed, "read": read}[sys.argv[1]](sys.argv[2])
    else:
        raise SystemExit(__doc__)
