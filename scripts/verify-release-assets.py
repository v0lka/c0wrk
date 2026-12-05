"""Verify staged c0wrk release archives without running their executables."""

import argparse
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import tarfile
import tempfile
import zipfile

APP = "c0wrk-desktop"
MODULE = "github.com/v0lka/c0wrk"
MAC_CONTENTS = f"{APP}.app/Contents/"
ARCHIVES = {
    f"{APP}-macos-arm64.zip": ("darwin", "arm64", f"{MAC_CONTENTS}MacOS/{APP}"),
    f"{APP}-linux-amd64.tar.gz": ("linux", "amd64", APP),
    f"{APP}-linux-arm64.tar.gz": ("linux", "arm64", APP),
    f"{APP}-linux-amd64-cuda13.tar.gz": ("linux", "amd64", APP),
    f"{APP}-linux-amd64-openvino.tar.gz": ("linux", "amd64", APP),
    f"{APP}-windows-amd64.zip": ("windows", "amd64", f"{APP}.exe"),
}
FORMATS = {
    ("linux", "amd64"): r"^ELF 64-bit LSB (?:pie )?executable, x86-64,",
    ("linux", "arm64"): r"^ELF 64-bit LSB (?:pie )?executable, ARM aarch64,",
    ("darwin", "arm64"): r"^Mach-O 64-bit arm64 executable\b",
    ("windows", "amd64"): r"^PE32\+ executable(?: for MS Windows [\d.]+)? \([^)]*\),? x86-64\b",
}
NOTICE_FILES = (
    "LICENSE", "THIRD_PARTY_NOTICES.md", "LICENSES/sp4rk-MIT.txt",
    "LICENSES/fl1nt-MIT.txt", "LICENSES/flowsh-MIT.txt",
)
# These are the versions covered by THIRD_PARTY_NOTICES.md, not floating pins.
NOTICE_PINS = {"github.com/v0lka/fl1nt": "v0.1.0", "github.com/v0lka/flowsh": "v0.9.2"}
SP4RK = "github.com/v0lka/sp4rk"


def command(*args, **env):
    return subprocess.check_output(args, text=True, env={**os.environ, **env}).strip()


def selected_pins():
    rows = command("go", "list", "-mod=readonly", "-m", "-f",
                   "{{.Path}} {{.Version}}{{if .Replace}} replaced{{end}}", "all", GOWORK="off")
    selected = {}
    for row in rows.splitlines():
        path, *fields = row.split()
        if len(fields) > 1:
            raise ValueError(f"standalone graph contains a replacement: {row}")
        selected[path] = fields[0] if fields else ""
    if SP4RK in selected:
        raise ValueError(f"standalone graph unexpectedly selects {SP4RK}")
    for path, version in NOTICE_PINS.items():
        if selected.get(path) != version:
            raise ValueError(f"standalone pin for {path}: expected notice version {version}, "
                             f"found {selected.get(path)!r}")
    return {path: selected[path] for path in NOTICE_PINS}


def split_go_flags(value):
    """Match cmd/internal/quoted.Split, not shell tokenization."""
    whitespace = " \t\n\r"
    fields = []
    i = 0
    while i < len(value):
        first = value[i]
        if first in whitespace:
            i += 1
        elif first in "\"'":
            end = value.find(first, i + 1)
            if end == -1:
                raise ValueError(f"unterminated {first} string in Go build flags")
            fields.append(value[i + 1:end])
            i = end + 1
        else:
            end = i + 1
            while end < len(value) and value[end] not in whitespace:
                end += 1
            fields.append(value[i:end])
            i = end
    return fields


def verify_binary(binary, target, revision, pins):
    description = command("file", "-b", str(binary), LC_ALL="C")
    if not re.search(FORMATS[target], description):
        raise ValueError(f"expected {'/'.join(target)} executable, found {description}")
    output = command("go", "version", "-m", "-json", str(binary))
    if not output:
        raise ValueError("executable has no Go build info")
    info = json.loads(output)
    if info.get("Path") != MODULE or info.get("Main", {}).get("Path") != MODULE:
        raise ValueError(f"expected Go main package and module {MODULE}")
    settings = {row["Key"]: row.get("Value", "") for row in info.get("Settings", [])}
    if (settings.get("GOOS"), settings.get("GOARCH")) != target:
        raise ValueError(f"Go build target does not match {'/'.join(target)}")
    tags = set(re.split(r"[,\s]+", settings.get("-tags", "")))
    required_tags = {"desktop", "production"}
    if target[0] == "linux":
        required_tags.add("webkit2_41")
    if not required_tags <= tags:
        raise ValueError(f"missing Go build tags: {sorted(required_tags - tags)}")

    # Wails v2.16.0 disables VCS stamping. Release builds do not opt into
    # -trimpath, so Go retains the workflow's existing GitCommit ldflag.
    if "vcs.revision" in settings:
        matches = settings["vcs.revision"] == revision
    else:
        prefix = f"{MODULE}/core/version.GitCommit="
        args = split_go_flags(settings.get("-ldflags", ""))
        commits = [value.removeprefix(prefix) for flag, value in zip(args, args[1:])
                   if flag == "-X" and value.startswith(prefix)]
        matches = (len(commits) == 1 and re.fullmatch(r"[0-9a-f]{7,40}", commits[0])
                   and revision.startswith(commits[0]))
    if not matches:
        raise ValueError(f"missing or wrong build revision; expected {revision}")

    deps = {dep["Path"]: dep for dep in info.get("Deps", [])}
    if SP4RK in deps:
        raise ValueError(f"binary unexpectedly links {SP4RK}")
    for mod in [info["Main"], *deps.values()]:
        if mod.get("Replace"):
            raise ValueError(f"binary contains a module replacement: {mod['Path']}")
    for path, version in pins.items():
        embedded = deps.get(path, {}).get("Version")
        if embedded != version:
            raise ValueError(f"binary pin for {path}: expected {version}, found {embedded!r}")


def verify_members(members, entry, executable, target, notices, revision, pins):
    seen = set()
    for member in members:
        name, regular, mode, open_member = entry(member)
        name = name.removeprefix("./")
        if name != executable and name not in notices:
            continue
        if name in seen or not regular:
            raise ValueError(f"duplicate or non-file member: {name}")
        seen.add(name)
        with open_member() as source:
            if name in notices:
                expected = notices[name]
                if source.read(len(expected) + 1) != expected:
                    raise ValueError(f"notice content differs: {name}")
            else:
                if target[0] != "windows" and not mode & 0o111:
                    raise ValueError(f"missing executable permissions: {name}")
                # Stage only this member under a fixed name; never extract archive paths.
                with tempfile.TemporaryDirectory() as tmp:
                    binary = Path(tmp) / "desktop-bin"
                    with binary.open("wb") as staged:
                        shutil.copyfileobj(source, staged)
                    verify_binary(binary, target, revision, pins)
    if missing := ({executable} | notices.keys()) - seen:
        raise ValueError(f"missing required members: {sorted(missing)}")


def verify_archive(path, spec, notices, revision, pins):
    goos, arch, executable = spec
    if goos == "darwin":
        notices = {f"{MAC_CONTENTS}Resources/{name}": data for name, data in notices.items()}
    args = (executable, (goos, arch), notices, revision, pins)
    if path.suffix == ".zip":
        with zipfile.ZipFile(path) as archive:
            def entry(member):
                mode = member.external_attr >> 16
                regular = not member.is_dir() and stat.S_IFMT(mode) in (0, stat.S_IFREG)
                return member.filename, regular, mode, lambda: archive.open(member)

            verify_members(archive.infolist(), entry, *args)
    else:
        with tarfile.open(path, "r|gz") as archive:
            def entry(member):
                return member.name, member.isfile(), member.mode, lambda: archive.extractfile(member)

            verify_members(archive, entry, *args)


def main(assets):
    found = {path.name for path in assets.iterdir()}
    if found != ARCHIVES.keys():
        raise ValueError(f"incorrect archive inventory: missing {sorted(ARCHIVES.keys() - found)}, "
                         f"unexpected {sorted(found - ARCHIVES.keys())}")
    revision = command("git", "rev-parse", "HEAD")
    pins = selected_pins()
    notices = {name: Path(name).read_bytes() for name in NOTICE_FILES}
    for name, spec in ARCHIVES.items():
        try:
            verify_archive(assets / name, spec, notices, revision, pins)
        except (ValueError, OSError, EOFError, subprocess.CalledProcessError,
                tarfile.TarError, zipfile.BadZipFile) as exc:
            raise ValueError(f"{name}: {exc}") from exc
        print(f"{name}: verified {'/'.join(spec[:2])} executable, revision, pins and notices")


def cli():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--check-pins", action="store_true", help="check notice pins before building")
    mode.add_argument("assets", nargs="?", type=Path, help="directory of staged release archives")
    args = parser.parse_args()
    try:
        if args.check_pins:
            selected_pins()
        else:
            main(args.assets)
    except (ValueError, OSError, subprocess.CalledProcessError) as exc:
        raise SystemExit(str(exc)) from exc


if __name__ == "__main__":
    cli()
