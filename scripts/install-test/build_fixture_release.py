#!/usr/bin/env python3
"""Build native release-shaped assets for the installer integration harness."""

import datetime
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile


def fail(message):
    raise SystemExit(f"build-fixture-release: {message}")


def sha256(path):
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def build(repo, module, package, output, goos, goarch, ldflags):
    environment = os.environ.copy()
    environment.update(
        {
            "CGO_ENABLED": "0",
            "GOARCH": goarch,
            "GOENV": "off",
            "GOEXPERIMENT": "",
            "GOFLAGS": "",
            "GOOS": goos,
            "GOTOOLCHAIN": "local",
            "GOWORK": "off",
        }
    )
    command = [
        "go",
        "build",
        "-buildvcs=false",
        "-trimpath",
        f"-ldflags={ldflags}",
        "-o",
        str(output),
        package,
    ]
    subprocess.run(command, cwd=repo / module, env=environment, check=True)
    output.chmod(0o755)


def add_path(archive, source, name, mode):
    info = archive.gettarinfo(str(source), arcname=name)
    info.uid = 0
    info.gid = 0
    info.uname = ""
    info.gname = ""
    info.mtime = 0
    info.mode = mode
    with source.open("rb") as handle:
        archive.addfile(info, handle)


def make_archive(path, entries):
    with path.open("wb") as raw:
        with gzip.GzipFile(filename="", mode="wb", fileobj=raw, mtime=0) as compressed:
            with tarfile.open(fileobj=compressed, mode="w", format=tarfile.USTAR_FORMAT) as archive:
                for source, name, mode in sorted(entries, key=lambda item: item[1]):
                    parents = Path(name).parents
                    for parent in reversed(parents):
                        if str(parent) == ".":
                            continue
                        directory = tarfile.TarInfo(str(parent))
                        directory.type = tarfile.DIRTYPE
                        directory.uid = 0
                        directory.gid = 0
                        directory.uname = ""
                        directory.gname = ""
                        directory.mtime = 0
                        directory.mode = 0o755
                        try:
                            archive.getmember(str(parent))
                        except KeyError:
                            archive.addfile(directory)
                    add_path(archive, source, name, mode)


def plugin_entries(repo, scratch, plugin, version, executable):
    module = repo / "plugins" / plugin
    bundle = f"teamup-{plugin}_{version}_{platform}"
    manifest = json.loads((module / "manifest.json").read_text())
    manifest["plugin_version"] = version
    manifest["entrypoint"]["executable"] = executable.name
    manifest_path = scratch / f"{plugin}-manifest.json"
    manifest_path.write_text(json.dumps(manifest, indent=2) + "\n")
    entries = [
        (executable, f"{bundle}/{executable.name}", 0o755),
        (manifest_path, f"{bundle}/manifest.json", 0o644),
        (module / "THIRD_PARTY_NOTICES.txt", f"{bundle}/THIRD_PARTY_NOTICES.txt", 0o644),
    ]
    license_path = repo / "LICENSE"
    if license_path.is_file():
        entries.append((license_path, f"{bundle}/LICENSE", 0o644))
    for name in ("schemas", "config-defaults"):
        directory = module / name
        if directory.is_dir():
            for path in directory.rglob("*"):
                if path.is_file():
                    entries.append((path, f"{bundle}/{name}/{path.relative_to(directory)}", 0o644))
    return entries


if len(sys.argv) != 7:
    fail("usage: build_fixture_release.py REPO VERSION COMMIT EPOCH PLATFORM OUTPUT")

repo = Path(sys.argv[1]).resolve()
version, commit, epoch_text, platform, output_text = sys.argv[2:]
output = Path(output_text).resolve()
if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z][0-9A-Za-z.-]*)?", version):
    fail("invalid version")
if not re.fullmatch(r"[0-9a-f]{40}", commit):
    fail("invalid commit")
try:
    epoch = int(epoch_text)
    build_time = datetime.datetime.fromtimestamp(epoch, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
except (ValueError, OverflowError, OSError):
    fail("invalid source epoch")
if "_" not in platform:
    fail("invalid platform")
goos, goarch = platform.split("_", 1)
exe = ".exe" if goos == "windows" else ""
if output.exists() and any(output.iterdir()):
    fail(f"output directory is not empty: {output}")
output.mkdir(parents=True, exist_ok=True)

with tempfile.TemporaryDirectory(prefix="teamup-install-release-") as temporary:
    scratch = Path(temporary)
    manager = scratch / f"teamup{exe}"
    core = scratch / f"teamup-core{exe}"
    module = "github.com/4piu/agent-teamup/internal/buildinfo"
    identity_flags = (
        f"-s -w -buildid= -X {module}.Version={version} "
        f"-X {module}.Commit={commit} -X {module}.BuildTime={build_time}"
    )
    build(repo, Path("."), "./cmd/teamup", manager, goos, goarch, identity_flags)
    build(repo, Path("."), "./cmd/teamup-core", core, goos, goarch, identity_flags)

    manager_archive = output / f"teamup_{version}_{platform}.tar.gz"
    core_archive = output / f"teamup-core_{version}_{platform}.tar.gz"
    make_archive(manager_archive, [(manager, manager.name, 0o755)])
    make_archive(core_archive, [(core, core.name, 0o755)])

    for plugin in ("webui", "session-manager"):
        executable = scratch / f"teamup-{plugin}{exe}"
        build(repo, Path("plugins") / plugin, f"./cmd/teamup-{plugin}", executable, goos, goarch, "-s -w -buildid=")
        archive = output / f"teamup-{plugin}_{version}_{platform}.tar.gz"
        make_archive(archive, plugin_entries(repo, scratch, plugin, version, executable))
        archive.with_name(archive.name + ".sha256").write_text(f"{sha256(archive)}  {archive.name}\n")

    shutil.copy2(repo / "scripts" / "install.sh", output / "install.sh")
    (output / "install.sh").chmod(0o755)
    shutil.copy2(repo / "scripts" / "install.ps1", output / "install.ps1")
    names = sorted(path.name for path in output.iterdir() if path.name.startswith("teamup") or path.name.startswith("install."))
    (output / "SHA256SUMS").write_text("".join(f"{sha256(output / name)}  {name}\n" for name in names))

print(output)
