#!/usr/bin/env python3
"""A fake GitHub release source for scripts/install-test/run.sh.

Usage: fake_release_source.py STATE_FILE CERT KEY PORT_FILE

Serves https://127.0.0.1:PORT/releases (the list, as GitHub's API) and the
release assets. STATE_FILE is read again on every request, so a test changes
the releases between runs. It holds a JSON list of releases:
  {"tag": "v0.1.0", "prerelease": false, "draft": false, "dir": "<folder of built assets>",
   "drop_prefix": ["teamup_"], "tamper": true}
`drop_prefix` leaves out assets whose name starts with it; `tamper` serves the
launcher archive with a changed byte (its checksum line stays the real one);
`refuse_prefix` lists assets that are listed but whose download answers 403.
Every request's path is appended to STATE_FILE.requests.
"""
import json
import os
import ssl
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit

state_file, cert, key, port_file = sys.argv[1:5]


def releases():
    with open(state_file) as handle:
        return json.load(handle)


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def send_bytes(self, data, kind="application/octet-stream"):
        self.send_response(200)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        # One line per request, so a test can see whether anything asked for a release.
        with open(state_file + ".requests", "a") as log:
            log.write(self.path + "\n")
        parts = urlsplit(self.path)
        base = "https://127.0.0.1:%d" % self.server.server_address[1]
        if parts.path == "/releases" or parts.path.startswith("/releases/tags/"):
            page = 1
            for pair in parts.query.split("&"):
                if pair.startswith("page="):
                    page = int(pair[5:])
            out = []
            for index, rel in enumerate(releases()):
                assets = []
                for name in sorted(os.listdir(rel["dir"])):
                    if any(name.startswith(p) for p in rel.get("drop_prefix", [])):
                        continue
                    assets.append({"name": name, "browser_download_url": "%s/assets/%d/%s" % (base, index, name)})
                out.append({"tag_name": rel["tag"], "draft": rel.get("draft", False),
                            "prerelease": rel.get("prerelease", False), "assets": assets})
            if parts.path.startswith("/releases/tags/"):
                tag = parts.path.rsplit("/", 1)[-1]
                document = next((rel for rel in out if rel["tag_name"] == tag), None)
                if document is None:
                    self.send_error(404)
                else:
                    self.send_bytes(json.dumps(document).encode(), "application/json")
            else:
                self.send_bytes(json.dumps(out if page == 1 else []).encode(), "application/json")
            return
        pieces = parts.path.split("/")
        if len(pieces) == 4 and pieces[1] == "assets":
            rel = releases()[int(pieces[2])]
            if any(pieces[3].startswith(p) for p in rel.get("refuse_prefix", [])):
                self.send_error(403)
                return
            path = os.path.join(rel["dir"], os.path.basename(pieces[3]))
            if os.path.isfile(path):
                with open(path, "rb") as handle:
                    data = handle.read()
                if rel.get("tamper") and pieces[3].startswith("teamup_"):
                    data = data[:-1] + bytes([data[-1] ^ 1])
                self.send_bytes(data)
                return
        self.send_error(404)


server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain(cert, key)
server.socket = context.wrap_socket(server.socket, server_side=True)
with open(port_file, "w") as handle:
    handle.write(str(server.server_address[1]))
server.serve_forever()
