#!/usr/bin/env python3
"""Build an isolated loopback-only Filestash with the indexer extension."""
import argparse
import os
from pathlib import Path
import shutil
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
sys.dont_write_bytecode = True
sys.path.insert(0, str(ROOT / "filestash"))
from apply import PIN, install

UPSTREAM = "https://github.com/mickael-kerjean/filestash.git"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, required=True, help="new build directory outside the library")
    out = parser.parse_args().output.resolve()
    for tool in ("go", "git"):
        if not shutil.which(tool):
            raise SystemExit(f"Missing {tool} in PATH")
    if out.exists():
        raise SystemExit("Specify a new output directory. Your existing build is unchanged.")
    out.mkdir(mode=0o700)
    tree = out / "source"
    exe = out / ("filestash.exe" if os.name == "nt" else "filestash")
    env = dict(os.environ, CGO_ENABLED="0", GOWORK="off")
    for var in ("GOOS", "GOARCH", "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"):
        env.pop(var, None)

    def run(*cmd):
        subprocess.run(cmd, cwd=tree, env=env, check=True)

    tree.mkdir()
    run("git", "init", "--quiet")
    run("git", "config", "core.autocrlf", "false")
    run("git", "fetch", "--depth=1", UPSTREAM, PIN)
    run("git", "checkout", "--quiet", "--detach", PIN)
    install(tree, local_only=True)
    run("go", "generate", "./server/pkg/env", "./server/pkg/mime")
    run("go", "test", "-mod=readonly", "./server/plugin/plg_backend_local",
        "./server/plugin/plg_indexer", "./server/pkg/admin")
    run("go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-tags", "fts5",
        "-o", str(exe), "./cmd")
    print(f"Built {exe}\nKeep {tree} for the corresponding Filestash source.")


if __name__ == "__main__":
    main()
