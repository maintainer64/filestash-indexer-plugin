"""Smoke-test two independent binaries with the real catalog and thumbnail format."""
from pathlib import Path
import socket
import struct
import subprocess
import sys
import tempfile
import time
import zlib


def chunk(tag, body):
    return struct.pack(">I", len(body)) + tag + body + struct.pack(">I", zlib.crc32(tag + body))


def check(indexer, gateway):
    with tempfile.TemporaryDirectory() as tmp:
        home = Path(tmp).resolve()
        root, state, cache = (home / name for name in ("library", "state", "thumbnails"))
        root.mkdir()
        png = (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 2, 2, 8, 0, 0, 0, 0))
               + chunk(b"IDAT", zlib.compress(b"\x00\x00\xff" * 2)) + chunk(b"IEND", b""))
        (root / "image.png").write_bytes(png)
        (root / "video.mov").write_bytes(b"metadata fixture")
        (root / "other.txt").write_text("not media")
        common = ["--root", root, "--state", state]
        for command in (["init"], ["scan"], ["previews", "--cache", cache]):
            subprocess.run([indexer, *command, *common], check=True, timeout=60)
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            port = s.getsockname()[1]
        process = subprocess.Popen([indexer, "serve", *common, "--port", str(port),
                                    "--token-file", state / "api.token"])
        try:
            deadline = time.monotonic() + 45
            while process.poll() is None:
                if (state / "catalog.sqlite-shm").exists():
                    result = subprocess.run([gateway, "check", "--root", root, "--db",
                                             state / "catalog.sqlite", "--thumbnails", cache],
                                            text=True, capture_output=True, timeout=20)
                    if result.returncode == 0 and result.stdout.strip() == "photos=1 videos=1 cached=1/2":
                        print(result.stdout.strip())
                        return
                    if time.monotonic() > deadline:
                        raise SystemExit(result.stdout + result.stderr)
                if time.monotonic() > deadline:
                    raise SystemExit("Indexer did not start")
                time.sleep(0.25)
            raise SystemExit("Indexer exited unexpectedly")
        finally:
            if process.poll() is None:
                process.terminate()
            process.wait(timeout=15)


if __name__ == "__main__":
    if len(sys.argv) != 3:
        raise SystemExit("usage: check_catalog.py PATH_TO_INDEXER PATH_TO_IMMICH_VIEW")
    check(*[Path(arg).resolve(strict=True) for arg in sys.argv[1:]])
