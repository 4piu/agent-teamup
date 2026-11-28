#!/usr/bin/python3
"""AT-334 model-free real OpenCode relay, isolated in a network namespace.

No native response is replaced. Credential presence is recorded without values
or authorization headers. Every launch uses the fixture's private native home.
Prompt requests are rejected before reaching the native app.
"""
import base64
import gzip
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer, HTTPServer
import json
import os
from pathlib import Path
import socket
import socketserver
import subprocess
import sys
import threading
import time
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parent


def note(kind, **fields):
    with (ROOT / 'native.jsonl').open('a') as f:
        f.write(json.dumps(dict(at_ns=time.time_ns(), pid=os.getpid(), kind=kind, **fields)) + '\n')


class UnixHTTP(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.host)


class UnixServer(socketserver.ThreadingMixIn, HTTPServer):
    address_family = socket.AF_UNIX
    daemon_threads = True


def serve(inner):
    cfg = json.loads((ROOT / 'native-config.json').read_text())
    env = {k: v for k, v in os.environ.items()
           if not k.startswith(('XDG_', 'CLAUDE_CODE_'))}
    env.update(HOME=cfg['home'], OPENCODE_DISABLE_AUTOUPDATE='1')
    offline = (ROOT / 'offline').exists()
    address = str(ROOT / ('native-' + str(os.getpid()) + '.sock'))
    if inner or not offline:
        command = ['/usr/bin/opencode', *sys.argv[1:]]
        if inner:
            command = ['/usr/bin/opencode', *sys.argv[3:]]
    else:
        command = ['bwrap', '--die-with-parent', '--unshare-net', '--ro-bind', '/', '/',
                   '--bind', cfg['home'], cfg['home'], '--bind', str(ROOT), str(ROOT),
                   '--tmpfs', '/tmp', '--proc', '/proc', '--dev', '/dev',
                   '/usr/bin/python3', str(Path(__file__).resolve()), '--inner', address,
                   *sys.argv[1:]]
    note('launch', offline=offline, inner=inner, netns=os.readlink('/proc/self/ns/net'))
    p = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                         stderr=(ROOT / 'native-stderr.log').open('ab'), env=env, bufsize=0)
    note('child', native_pid=p.pid, offline=offline, inner=inner,
         configured_mcp=list(json.loads(env.get('OPENCODE_CONFIG_CONTENT', '{}')).get('mcp', {})))
    server = None
    try:
        first = json.loads(p.stdout.readline())
        if offline and not inner:
            upstream = first['socket']
            connect = lambda: UnixHTTP(upstream, timeout=35)
        else:
            upstream = urlsplit(first['url'])
            connect = lambda: http.client.HTTPConnection(upstream.hostname, upstream.port, timeout=35)

        class Relay(BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'

            def forward(self):
                if self.command == 'POST' and urlsplit(self.path).path.endswith('/prompt'):
                    note('prompt', status='blocked', path=urlsplit(self.path).path)
                    self.send_error(403, 'model-free acceptance forbids prompts')
                    return
                c = connect()
                try:
                    n = int(self.headers.get('Content-Length', 0))
                    body = self.rfile.read(n) if n else None
                    headers = {k: v for k, v in self.headers.items() if k.lower() not in ('host', 'connection')}
                    c.request(self.command, self.path, body, headers)
                    r = c.getresponse()
                    stream = 'text/event-stream' in r.getheader('Content-Type', '')
                    self.send_response(r.status)
                    for k, v in r.getheaders():
                        if k.lower() not in ('connection', 'transfer-encoding', 'content-length'):
                            self.send_header(k, v)
                    if stream:
                        self.send_header('Transfer-Encoding', 'chunked')
                        self.end_headers()
                        while chunk := r.read1(65536):
                            self.wfile.write(('%x\r\n' % len(chunk)).encode() + chunk + b'\r\n')
                            self.wfile.flush()
                        self.wfile.write(b'0\r\n\r\n')
                    else:
                        data = r.read()
                        self.send_header('Content-Length', str(len(data)))
                        self.end_headers()
                        self.wfile.write(data)
                        if inner or not offline:
                            path = urlsplit(self.path).path
                            if path == '/api/model':
                                raw = gzip.decompress(data) if r.getheader('Content-Encoding') == 'gzip' else data
                                models = json.loads(raw).get('data', [])
                                # Establish the real native precondition while preserving its answer.
                                auth = 'Basic ' + base64.b64encode(('opencode:' + env['OPENCODE_PASSWORD']).encode()).decode()
                                cc = connect()
                                try:
                                    cc.request('GET', '/api/credential', headers={'Authorization': auth})
                                    cr = cc.getresponse()
                                    credentials = json.loads(cr.read()).get('data', [])
                                    note('catalog', status=r.status, enabled_models=sum(m.get('enabled', False) for m in models),
                                         enabled_providers=sorted(set(m.get('providerID') for m in models if m.get('enabled', False))), opencode_go_models=sum(
                                        m.get('providerID') == 'opencode-go' and m.get('enabled', False) for m in models),
                                         credential_status=cr.status,
                                         active_credentials=sum(x.get('active') is True for x in credentials))
                                finally:
                                    cc.close()
                            elif self.command == 'GET' and path.startswith('/api/session/') and path.count('/') == 3:
                                raw = gzip.decompress(data) if r.getheader('Content-Encoding') == 'gzip' else data
                                doc = json.loads(raw).get('data', {})
                                note('session', status=r.status, session=doc.get('id'), model=doc.get('model'))
                                cc = connect()
                                try:
                                    auth = 'Basic ' + base64.b64encode(('opencode:' + env['OPENCODE_PASSWORD']).encode()).decode()
                                    cc.request('GET', '/api/mcp', headers={'Authorization': auth})
                                    cr = cc.getresponse()
                                    note('mcp-status', status=cr.status, data=json.loads(cr.read()))
                                finally:
                                    cc.close()
                            elif self.command == 'POST' and path.endswith('/prompt'):
                                note('prompt', status=r.status, path=path)
                except (BrokenPipeError, ConnectionResetError):
                    pass
                finally:
                    c.close()

            do_GET = do_POST = do_PUT = do_PATCH = do_DELETE = forward

            def log_message(self, *_):
                pass

        if inner:
            server = UnixServer(sys.argv[2], Relay)
            print(json.dumps({'socket': sys.argv[2]}), flush=True)
        else:
            server = ThreadingHTTPServer(('127.0.0.1', 0), Relay)
            server.daemon_threads = True
            print(json.dumps({'url': 'http://127.0.0.1:' + str(server.server_port)}), flush=True)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        # Stdio lifetime remains the native server's lifetime.
        for data in sys.stdin.buffer:
            p.stdin.write(data)
            p.stdin.flush()
    finally:
        p.stdin.close()
        try:
            p.wait(5)
        except subprocess.TimeoutExpired:
            p.terminate()
            try:
                p.wait(5)
            except subprocess.TimeoutExpired:
                p.kill()
                p.wait()
        if server:
            server.server_close()
        if inner:
            Path(sys.argv[2]).unlink(missing_ok=True)
        note('exit', code=p.returncode, inner=inner)


if __name__ == '__main__':
    if sys.argv[1:] == ['--version']:
        os.execv('/usr/bin/opencode', ['/usr/bin/opencode', '--version'])
    serve(len(sys.argv) > 1 and sys.argv[1] == '--inner')
