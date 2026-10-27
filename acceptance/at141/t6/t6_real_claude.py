#!/usr/bin/env python3
"""AT-141 T-6 (tester-owned): a real, idle Claude Code session joined to a scratch room is woken after a room restart.

Real model calls (the cheapest model) in a disposable HOME that holds copies of the user's Claude credentials; the
room is a scratch project with a real server process. Claude Code runs interactively in a pseudo-terminal, so its
MCP connector gets Claude Code's own native messaging socket, as in the live room.

Usage: t6_real_claude.py <teamup-binary> <variant> <log-dir>
  variant: restart          join, idle, restart the server, idle, urgent message
           compact-restart  the same with /compact before going idle
           many             no restart: 115 idle urgent wakes in a row from one connector process (AT141_MANY overrides);
                            each must be acknowledged by the agent within 90 s. Reports the first one that isn't.
           install          the room runs <old-binary> (AT141_OLD_BINARY); then the server is stopped, the new binary is
                            installed, the database migrated (AT141_MIGRATE command), and the server started again
Pass: the urgent message after the restart reaches Claude Code as a wake (a peer message in its transcript) and the
agent replies in the room, with no one typing into its app.
"""
import glob, json, os, pty, select, shutil, signal, subprocess, sys, tempfile, time

binary, variant, logdir = sys.argv[1], sys.argv[2], sys.argv[3]
repo = subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip()
os.makedirs(logdir, exist_ok=True)
log = open(os.path.join(logdir, f"t6-{variant}.log"), "a")
t0 = time.time()


def note(text):
    line = f"{time.strftime('%H:%M:%S', time.gmtime())} +{time.time() - t0:6.1f}s {text}"
    print(line, flush=True)
    log.write(line + "\n"); log.flush()


root = tempfile.mkdtemp(prefix="tu-at141-t6-", dir="/tmp")
home, project, bindir = os.path.join(root, "home"), os.path.join(root, "project"), os.path.join(root, "bin")
for d in (home, project, bindir, os.path.join(root, "run")):
    os.makedirs(d, mode=0o700)
env = dict(os.environ, HOME=home, XDG_CONFIG_HOME=os.path.join(root, "config"), XDG_DATA_HOME=os.path.join(root, "data"),
           XDG_STATE_HOME=os.path.join(root, "state"), XDG_RUNTIME_DIR=os.path.join(root, "run"),
           PATH=bindir + ":" + os.environ["PATH"],
           # The connector inherits this from Claude Code and traces every wake: received, dropped, queued, and the
           # outcome of each native submission. Its stderr lands in Claude Code's MCP log, kept below.
           TEAMUP_WAKE_TRACE="1")
claude_pid = None


def teamup(*args, check=True):
    exe = os.path.join(project, ".teamup", "bin", "teamup-core")
    exe = exe if os.path.exists(exe) else binary
    out = subprocess.run([exe, *args], cwd=project, env=env, capture_output=True, text=True)
    if check and out.returncode != 0:
        raise SystemExit(f"teamup {args}: {out.returncode}\n{out.stdout}{out.stderr}")
    return out.stdout


def install(b):
    entry = os.path.join(root, "teamup-entry")
    built = subprocess.run(["go", "build", "-o", entry, "./cmd/teamup"], cwd=repo,
                           env=dict(env, GOWORK="off", GOPROXY="off", GOSUMDB="off", CGO_ENABLED="0"),
                           capture_output=True, text=True)
    if built.returncode != 0:
        raise SystemExit(f"build teamup entry: {built.stdout}{built.stderr}")
    out = subprocess.run([entry, "install", b], cwd=project, env=env, capture_output=True, text=True)
    if out.returncode != 0:
        raise SystemExit(f"install {b}: {out.stdout}{out.stderr}")


def cleanup():
    if claude_pid:
        try:
            os.kill(claude_pid, signal.SIGTERM)
            for _ in range(50):  # wait for Claude Code to exit, so it can't write into the room after removal
                if os.waitpid(claude_pid, os.WNOHANG)[0]: break
                time.sleep(0.2)
            else:
                os.kill(claude_pid, signal.SIGKILL); os.waitpid(claude_pid, 0)
        except (ProcessLookupError, ChildProcessError): pass
    subprocess.run([os.path.join(project, ".teamup", "bin", "teamup-core"), "server", "down", "--force"], cwd=project,
                   env=env, capture_output=True)
    for path in glob.glob(os.path.join(home, ".cache", "claude-cli-nodejs", "*", "mcp-logs-teamup", "*.jsonl")):
        shutil.copy2(path, os.path.join(logdir, f"t6-{variant}-mcp-teamup-{os.path.basename(path)}"))
    if not os.environ.get("AT141_KEEP"):
        shutil.rmtree(root, ignore_errors=True)
        note(f"removed {root} (credential copies included)")


try:
    first = os.environ.get("AT141_OLD_BINARY") if variant == "install" else binary
    subprocess.run([first, "init", project], cwd=root, env=env, check=True, capture_output=True)
    cfg = os.path.join(project, ".teamup", "config.json")
    doc = json.load(open(cfg)); doc["normal_delay_ms"] = 0; json.dump(doc, open(cfg, "w"))
    install(first)
    os.symlink(os.path.join(project, ".teamup", "bin", "teamup-core"), os.path.join(bindir, "teamup"))
    teamup("connector", "claude", "install")
    teamup("server", "up", "-d")
    room_id = [l.split(": ", 1)[1] for l in teamup("server", "status").splitlines() if l.startswith("Room: ")][0]
    note(f"room {room_id} at {project}, server build {os.path.basename(first)}")

    # A disposable Claude home: credential copies, onboarding done, this folder trusted, project MCP servers allowed.
    os.makedirs(os.path.join(home, ".claude"), mode=0o700)
    shutil.copy2(os.path.expanduser("~/.claude/.credentials.json"), os.path.join(home, ".claude", ".credentials.json"))
    state = json.load(open(os.path.expanduser("~/.claude.json")))
    keep = {k: state[k] for k in ("oauthAccount", "hasCompletedOnboarding", "lastOnboardingVersion", "userID", "theme") if k in state}
    keep["projects"] = {project: {"hasTrustDialogAccepted": True, "enabledMcpjsonServers": ["teamup"], "hasCompletedProjectOnboarding": True}}
    json.dump(keep, open(os.path.join(home, ".claude.json"), "w")); os.chmod(os.path.join(home, ".claude.json"), 0o600)
    os.makedirs(os.path.join(project, ".claude"), exist_ok=True)
    local = os.path.join(project, ".claude", "settings.local.json")
    doc = json.load(open(local)) if os.path.exists(local) else {}
    doc["enableAllProjectMcpServers"] = True
    # Only what the test needs, instead of bypass mode: Bash (to read the session ID) and the teamup tools.
    doc.setdefault("permissions", {}).setdefault("allow", []).extend(["Bash", "mcp__teamup"])
    json.dump(doc, open(local, "w"))

    claude_pid, fd = pty.fork()
    if claude_pid == 0:
        os.chdir(project)
        args = ["claude", "--model", "haiku"]
        if os.environ.get("AT141_CLAUDE_DEBUG"):  # where an MCP server's stderr (the wake trace) is kept
            args += ["--debug-file", os.path.join(logdir, f"t6-{variant}-claude-debug.txt")]
        os.execvpe("claude", args, env)
    screen = open(os.path.join(logdir, f"t6-{variant}.screen"), "ab")

    def pump(seconds):
        end = time.time() + seconds
        while time.time() < end:
            r, _, _ = select.select([fd], [], [], 0.5)
            if r:
                try: screen.write(os.read(fd, 65536)); screen.flush()
                except OSError: return

    def type_line(text):
        os.write(fd, text.encode()); pump(0.5); os.write(fd, b"\r"); pump(1)

    def transcript():
        files = glob.glob(os.path.join(home, ".claude", "projects", "*", "*.jsonl"))
        return max(files, key=os.path.getmtime) if files else None

    def peer_wakes():
        path = transcript(); found = []
        if not path: return found
        for line in open(path):
            try: d = json.loads(line)
            except ValueError: continue
            o = d.get("origin") or {}
            if d.get("type") == "user" and o.get("kind") == "peer":
                c = (d.get("message") or {}).get("content"); text = c if isinstance(c, str) else json.dumps(c)
                found.append((d.get("timestamp"), text[:120]))
        return found

    def members():
        return json.loads(teamup("chat", "members", "--json"))["members"]

    def replies_to(message_id):
        hist = json.loads(teamup("chat", "history", "--channel", global_id, "--json"))
        return [m for m in (hist.get("messages") or hist.get("items") or []) if m.get("reply_to_message_id") == message_id]

    pump(15)
    type_line("Run `echo $CLAUDE_CODE_SESSION_ID` in Bash, then call the teamup MCP tool `join` with that session_id and "
              "idempotency_key t6-join. Then stop and wait; do nothing else until a Teamup wake-up arrives. When one "
              "arrives, read the inbox and do exactly what each message asks, with the teamup tools, then stop.")
    agent = None
    for _ in range(90):
        pump(2)
        agent = next((m for m in members() if m.get("kind") == "agent"), None)
        if agent: break
    if not agent:
        raise SystemExit("FAIL setup: the Claude session never joined the room")
    note(f"joined as {agent['display_name']} {agent['id']}")
    channels = json.loads(teamup("chat", "channels", "--json"))["channels"]
    global_id = next(c["id"] for c in channels if c["name"] == "global")
    pump(20)

    # Baseline: an idle wake before any restart.
    sent = json.loads(teamup("chat", "send", "--channel", global_id, "--to", agent["id"], "--priority", "urgent",
                             "--text", "T-6 baseline: reply \"baseline ok\" to this message, then stop.", "--json"))["message"]["id"]
    for _ in range(60):
        pump(2)
        if replies_to(sent): break
    note(f"baseline reply: {bool(replies_to(sent))}; peer wakes so far: {len(peer_wakes())}")
    if not replies_to(sent):
        raise SystemExit("FAIL setup: the baseline wake didn't get a reply")
    pump(10)

    if variant == "many":
        def state(mid):
            shown = json.loads(teamup("chat", "show", mid, "--json"))
            rs = (shown.get("message") or shown).get("read_state", [])
            return next((r["state"] for r in rs if r["member_id"] == agent["id"]), None)
        total = int(os.environ.get("AT141_MANY", "115"))
        for i in range(1, total + 1):
            mid = json.loads(teamup("chat", "send", "--channel", global_id, "--to", agent["id"], "--priority", "urgent",
                                    "--text", f"T-6 many {i}: acknowledge this message, do not reply, then stop.", "--json"))["message"]["id"]
            ok = False
            for _ in range(45):
                pump(2)
                if state(mid) == "acknowledged":
                    ok = True; break
            if not ok:
                note(f"FAIL: wake {i} of {total} not acknowledged within 90 s (state {state(mid)})")
                break
            if i % 10 == 0:
                note(f"{i} of {total} acknowledged")
        else:
            note(f"PASS: all {total} idle wakes acknowledged by one Claude Code session from one connector process")
        raise SystemExit(0)

    if variant == "compact-restart":
        type_line("/compact"); pump(60); note("compacted")
    if variant == "install":
        teamup("server", "down")
        install(binary)
        subprocess.run(os.environ["AT141_MIGRATE"].split() + [room_id, os.path.join(project, ".teamup", "data", "room.sqlite3")],
                       check=True, env=env)
        teamup("server", "up", "-d")
        note("installed the new build and migrated; the connector process keeps the old build")
    else:
        before = teamup("server", "status")
        teamup("server", "down"); teamup("server", "up", "-d")
        note("server restarted")
    pump(30)
    wakes_before = len(peer_wakes())
    sent = json.loads(teamup("chat", "send", "--channel", global_id, "--to", agent["id"], "--priority", "urgent",
                             "--text", "T-6 after the restart: reply \"restart ok\" to this message, then stop.", "--json"))["message"]["id"]
    note(f"urgent sent {sent}")
    got = None
    for _ in range(45):
        pump(2)
        if replies_to(sent):
            got = replies_to(sent); break
    wakes = peer_wakes()
    note(f"peer wakes after the restart: {wakes[wakes_before:]}")
    if got:
        note(f"PASS: woken and replied {got[0].get('created_at')}")
    else:
        note("FAIL: no reply within 90 s after the urgent message; " + ("a wake did reach Claude Code" if len(wakes) > wakes_before else "no wake reached Claude Code"))
finally:
    cleanup()
