#!/usr/bin/env python3
"""Collect an ESP-IDF build into a self-contained flash bundle.

The bundle keeps the files and offsets from the build's flasher_args.json so
the operator or build-mcp can flash it without the original build directory.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import shutil
import subprocess
import sys
import time
from pathlib import Path


def sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def git_field(repo: Path, *args: str) -> str | None:
    try:
        return subprocess.check_output(
            ["git", "-C", str(repo), *args], text=True, stderr=subprocess.DEVNULL
        ).strip()
    except (OSError, subprocess.CalledProcessError):
        return None


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build-dir", required=True, type=Path)
    parser.add_argument("--board", required=True)
    parser.add_argument("--target", required=True)
    parser.add_argument("--repo-root", type=Path, default=Path(__file__).resolve().parents[2])
    parser.add_argument(
        "--artifact-dir",
        type=Path,
        default=Path.home() / "build" / "artifacts" / "weather",
    )
    args = parser.parse_args()

    build_dir = args.build_dir.resolve()
    flasher_path = build_dir / "flasher_args.json"
    if not flasher_path.is_file():
        print(f"error: missing {flasher_path}", file=sys.stderr)
        return 1

    flasher = json.loads(flasher_path.read_text())
    flash_files = flasher.get("flash_files") or {}
    if not flash_files:
        print("error: flasher_args.json has no flash_files", file=sys.stderr)
        return 1

    app_name = next(
        (Path(rel).name for rel in flash_files.values() if "app" in Path(rel).name.lower()),
        None,
    )
    if app_name is None:
        app_name = Path(next(iter(flash_files.values()))).name

    project_description = {}
    project_path = build_dir / "project_description.json"
    if project_path.is_file():
        project_description = json.loads(project_path.read_text())

    commit = git_field(args.repo_root, "rev-parse", "--short=12", "HEAD") or "unknown"
    branch = git_field(args.repo_root, "rev-parse", "--abbrev-ref", "HEAD") or "unknown"
    dirty = bool(git_field(args.repo_root, "status", "--porcelain", "--", "firmware"))
    version = os.environ.get("WEATHER_VERSION", "")
    test_build = os.environ.get("WEATHER_TEST_BUILD") == "1"

    idf_path = project_description.get("idf_path")
    idf_version = project_description.get("idf_ver")
    if not idf_version and idf_path:
        idf_version = git_field(Path(idf_path), "describe", "--tags", "--always")
    idf_version = idf_version or "unknown"

    stamp = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime())
    dest = args.artifact_dir / args.board / f"{commit}-{stamp}"
    suffix = 1
    while dest.exists():
        dest = args.artifact_dir / args.board / f"{commit}-{stamp}-{suffix}"
        suffix += 1
    dest.mkdir(parents=True)

    copied: dict[str, str] = {}
    used_names: set[str] = set()
    files = []
    for offset, rel in sorted(flash_files.items(), key=lambda item: int(item[0], 0)):
        source = (build_dir / rel).resolve()
        if not source.is_file():
            print(f"error: missing build file {source}", file=sys.stderr)
            return 1
        name = source.name
        if name in used_names:
            name = f"{offset.replace('0x', '')}-{name}"
        used_names.add(name)
        target = dest / name
        shutil.copy2(source, target)
        copied[offset] = name
        files.append(
            {
                "name": name,
                "offset": offset,
                "size": target.stat().st_size,
                "sha256": sha256(target),
            }
        )

    settings = flasher.get("flash_settings") or {}
    flash_args = []
    for key in ("flash_mode", "flash_size", "flash_freq"):
        if settings.get(key):
            flash_args.append(f"--{key} {settings[key]}")
    for offset, name in copied.items():
        flash_args.append(f"{offset} {name}")
    (dest / "flash_args").write_text("\n".join(flash_args) + "\n")

    shutil.copy2(flasher_path, dest / "flasher_args.json")

    manifest = {
        "schema": 1,
        "board": args.board,
        "target": args.target,
        "app": app_name,
        "idf": idf_version,
        "idf_path": idf_path,
        "commit": commit,
        "branch": branch,
        "version": version,
        "test_build": test_build,
        "dirty": dirty,
        "built_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "files": files,
        "flash_args": "flash_args",
    }
    (dest / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")

    # The ESP32-P4 boards drop into download mode on the USB (RTS) reset, so
    # reset them with the watchdog instead (as scripts/flash.sh does).
    after = "watchdog-reset" if args.target == "esp32p4" else "hard_reset"
    flash_sh = dest / "flash.sh"
    flash_sh.write_text(
        "#!/usr/bin/env sh\n"
        "set -eu\n"
        'PORT="${1:?usage: flash.sh /dev/cu.xxx}"\n'
        'DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)\n'
        f'exec esptool.py --chip {args.target} -p "$PORT" -b 460800 '
        f'--before default_reset --after {after} write_flash "@$DIR/flash_args"\n'
    )
    flash_sh.chmod(0o755)

    print(dest)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
