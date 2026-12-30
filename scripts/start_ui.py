#!/usr/bin/env python3
"""Start a build_ui.py binary against an initialized local catalogue."""
import argparse
import json
import os
from pathlib import Path
import sqlite3
import subprocess


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True, help="build_ui.py output directory")
    parser.add_argument("--state", type=Path, required=True, help="private directory created by init")
    parser.add_argument("--admin", action="store_true", help="connect admin.token to the local console")
    parser.add_argument("--indexer-port", default=8335, type=int)
    args = parser.parse_args()
    if not 0 < args.indexer_port <= 65535:
        raise SystemExit("Invalid indexer port")
    exe = args.build.resolve() / ("filestash.exe" if os.name == "nt" else "filestash")
    if not exe.is_file():
        raise SystemExit("Run scripts/build_ui.py first and pass its output directory")
    state = args.state.resolve(strict=True)
    db = state / "catalog.sqlite"
    required = [db, state / "api.token"]
    if args.admin:
        required.append(state / "admin.token")
    if any(not p.is_file() or p.resolve() != p for p in required):
        raise SystemExit("Check --state and its credentials. Use init --admin for admin.token.")
    with sqlite3.connect(db.as_uri() + "?mode=ro", uri=True) as conn:
        row = conn.execute("SELECT root FROM library WHERE id=1").fetchone()
    conn.close()
    root = Path(row[0]).resolve(strict=True)
    if not root.is_dir() or root == root.parent or root.is_relative_to(state) or state.is_relative_to(root):
        raise SystemExit("Use a dedicated library and a separate private state directory")
    profile = state / "filestash"
    for path in [profile, profile / "state", profile / "cache"] + [
        profile / "state" / name for name in ("config", "db", "plugins", "log")
    ]:
        if path.resolve() != path:
            raise SystemExit("Unexpected link in the private profile")
        path.mkdir(exist_ok=True, mode=0o700)
    config = profile / "state/config/config.json"
    if config.resolve() != config:
        raise SystemExit("Unexpected config link")
    if not config.exists():
        with config.open("x", encoding="utf-8") as dest:
            json.dump({"connections": [{"type": "local", "label": "Local"}]}, dest)
    env = dict(os.environ)
    for name in ("ADMIN_PASSWORD", "APPLICATION_URL", "FILESTASH_BASE", "DEBUG",
                 "FILESTASH_INDEXER_ADMIN_TOKEN_FILE", "CONFIG_SECRET", "LOCAL_BACKEND_SECRET"):
        env.pop(name, None)
    env.update(FILESTASH_PATH=str(profile), FILESTASH_INDEXER_ROOT=str(root),
               FILESTASH_INDEXER_PORT=str(args.indexer_port), FILESTASH_PORT="8334",
               FILESTASH_INDEXER_TOKEN_FILE=str(state / "api.token"))
    if args.admin:
        env["FILESTASH_INDEXER_ADMIN_TOKEN_FILE"] = str(state / "admin.token")
    print("Open http://127.0.0.1:8334/admin/ on first use. Press Ctrl+C to stop.", flush=True)
    try:
        raise SystemExit(subprocess.call([str(exe)], cwd=profile, env=env))
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
