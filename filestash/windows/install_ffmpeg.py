"""Provision the pinned preview helper locally. Never overwrite an existing EXE."""
import argparse
import hashlib
import os
from pathlib import Path
import shutil
import tempfile
import urllib.request
import zipfile

BUILD = "ffmpeg-9.1-essentials_build"
URL = f"https://github.com/GyanD/codexffmpeg/releases/download/9.1/{BUILD}.zip"
ARCHIVE = "b9bbbb3acece000cbeec994f856649354e52c773807841e78908374b24d658fd"
BINARY = "ed8f66cb877087a96f5bbb40a2944f0e764f2ad8870d5cb647360d912e62bc07"


def verify(path, digest):
    with path.open("rb") as f:
        if hashlib.file_digest(f, "sha256").hexdigest() != digest:
            raise SystemExit("Unexpected SHA-256 for " + str(path))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path, help="existing protected directory outside the library")
    parser.add_argument("--archive", type=Path, help="offline copy of " + URL)
    args = parser.parse_args()
    folder = args.directory.resolve(strict=True)
    dest = folder / "ffmpeg.exe"
    if dest.is_symlink():
        raise SystemExit("Refusing linked executable")
    if not dest.exists():
        with tempfile.TemporaryDirectory(dir=folder) as tmp:
            archive = args.archive or Path(tmp) / "helper.zip"
            if not args.archive:
                urllib.request.urlretrieve(URL, archive)
            verify(archive, ARCHIVE)
            binary = Path(tmp) / "ffmpeg.exe"
            with zipfile.ZipFile(archive) as bundle:
                with bundle.open(BUILD + "/bin/ffmpeg.exe") as src, binary.open("xb") as dst:
                    shutil.copyfileobj(src, dst)
                verify(binary, BINARY)
                for src_name, target in [("LICENSE", "FFmpeg-LICENSE.txt"), ("README.txt", "FFmpeg-README.txt")]:
                    if not (folder / target).exists():
                        with (folder / target).open("xb") as dst:
                            dst.write(bundle.read(BUILD + "/" + src_name))
                # Both paths live on the same NTFS volume. Publish only a complete file.
                os.link(binary, dest)
    verify(dest, BINARY)
    print("Verified", dest)


if __name__ == "__main__":
    main()
