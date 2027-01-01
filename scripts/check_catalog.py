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


def live_jpeg(identifier):
    # Big-endian TIFF with one entry per IFD. Apple MakerNote offsets
    # start at its own header, with tag 17 pointing to the content ID.
    def ifd(tag, kind, count, offset):
        return struct.pack(">HHHIII", 1, tag, kind, count, offset, 0)

    note = (b"Apple iOS\x00\x00\x01MM" + ifd(17, 2, len(identifier) + 1, 32)
            + identifier + b"\x00")
    exif = (b"Exif\x00\x00MM" + struct.pack(">HI", 42, 8) + ifd(0x8769, 4, 1, 26)
            + ifd(0x927C, 7, len(note), 44) + note)

    # One gray pixel, with a single Huffman code for each of DC zero and AC end.
    def segment(marker, data):
        return struct.pack(">BBH", 0xFF, marker, 2 + len(data)) + data

    table = b"\x01" + bytes(16)
    return (b"\xff\xd8" + segment(0xE1, exif) + segment(0xDB, b"\x00" + b"\x01" * 64)
            + segment(0xC0, bytes([8, 0, 1, 0, 1, 1, 1, 0x11, 0]))
            + segment(0xC4, b"\x00" + table + b"\x10" + table)
            + segment(0xDA, bytes([1, 1, 0, 0, 63, 0])) + b"\x3f\xff\xd9")


def live_mov(identifier):
    def box(tag, data):
        return struct.pack(">I4s", 8 + len(data), tag) + data

    key = box(b"mdta", b"com.apple.quicktime.content.identifier")
    keys = box(b"keys", struct.pack(">II", 0, 1) + key)
    data = box(b"data", struct.pack(">II", 1, 0) + identifier)
    items = box(b"ilst", box(struct.pack(">I", 1), data))
    handler = box(b"hdlr", bytes(8) + b"mdta")
    return box(b"moov", box(b"meta", handler + keys + items))


def check(indexer, gateway):
    with tempfile.TemporaryDirectory() as tmp:
        home = Path(tmp).resolve()
        root, state, cache = (home / name for name in ("library", "state", "thumbnails"))
        root.mkdir()
        png = (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 2, 2, 8, 0, 0, 0, 0))
               + chunk(b"IDAT", zlib.compress(b"\x00\x00\xff" * 2)) + chunk(b"IEND", b""))
        (root / "image.png").write_bytes(png)
        (root / "video.mov").write_bytes(b"metadata fixture")
        # The pair has different names and the same ID in two letter cases.
        identifier = b"09DCD9AD-1234-4BAC-A037-B32BCE92E089"
        (root / "still.jpg").write_bytes(live_jpeg(identifier))
        (root / "motion.MOV").write_bytes(live_mov(identifier.lower()))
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
                    if result.returncode == 0 and result.stdout.strip() == "photos=2 videos=1 cached=2/3 livePhotos=1":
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
