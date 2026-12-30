#!/usr/bin/env python3
"""Package the standalone indexer, source, Filestash overlay and instructions."""
import hashlib
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
OUT = ROOT / "dist"
TARGETS = [(system, arch) for system in ("linux", "darwin", "windows")
           for arch in ("amd64", "arm64")]


def entry(z, name, data, executable=False):
    info = zipfile.ZipInfo(name)
    info.create_system = 3
    info.external_attr = (0o100755 if executable else 0o100644) << 16
    z.writestr(info, data, compress_type=zipfile.ZIP_DEFLATED, compresslevel=6)


def main(version):
    if not re.fullmatch(r"v\d+\.\d+\.\d+", version):
        raise SystemExit("Pass a tag such as v0.2.0")
    os.chdir(ROOT)
    OUT.mkdir(exist_ok=True)
    env = dict(os.environ, GOWORK="off", CGO_ENABLED="0")
    tracked = subprocess.check_output(["git", "ls-files", "-z"]).decode().split("\0")
    source = {}
    for path in sorted(filter(None, tracked)):
        if path.startswith(("docs/", "filestash/", "scripts/")) or path.endswith(".go") or path in {
            "README.md", "LICENSE", "THIRD_PARTY_NOTICES.txt", "go.mod", "go.sum",
        }:
            if Path(path).is_symlink() or not path.endswith(
                (".go", ".py", ".go.in", ".js", ".mjs", ".css", ".patch", ".md", ".txt", ".mod", ".sum", "LICENSE")
            ):
                raise SystemExit("Unexpected file " + path)
            source[path] = Path(path).read_bytes()
    for required in ("README.md", "LICENSE", "THIRD_PARTY_NOTICES.txt", "main.go", "filestash/apply.py"):
        if required not in source:
            raise SystemExit("Missing " + required)
    if subprocess.check_output([sys.executable, "scripts/notices.py"], env=env) != source["THIRD_PARTY_NOTICES.txt"]:
        raise SystemExit("Review and refresh THIRD_PARTY_NOTICES.txt with this toolchain")
    sums = []
    with tempfile.TemporaryDirectory() as tmp:
        for system, arch in TARGETS:
            basename = f"filestash-indexer-{system}-{arch}"
            name = basename + (".exe" if system == "windows" else "")
            binary = Path(tmp) / name
            print("Building", name, flush=True)
            subprocess.run(["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
                            "-ldflags", f"-s -w -X main.version={version}", "-o", str(binary), "."],
                           check=True, env=dict(env, GOOS=system, GOARCH=arch))
            archive = OUT / (basename + ".zip")
            with zipfile.ZipFile(archive, "w") as z:
                entry(z, name, binary.read_bytes(), True)
                entry(z, "VERSION", (version + "\n").encode())
                for path, data in source.items():
                    entry(z, path, data)
            sums.append(f"{hashlib.sha256(archive.read_bytes()).hexdigest()}  {archive.name}\n")
    (OUT / "SHA256SUMS").write_bytes("".join(sums).encode())


if __name__ == "__main__":
    if len(sys.argv) != 2:
        raise SystemExit("usage: python3 scripts/release.py vX.Y.Z")
    main(sys.argv[1])
