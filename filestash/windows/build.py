"""Build Filestash for Windows amd64 in a clean temporary Git checkout.

The OpenID plugin by Mickael Kerjean is CC BY-NC 4.0. Commercial use
requires a separate license. The plugin is fetched and verified at build time.
"""
import argparse
import hashlib
import os
from pathlib import Path
import shutil
import subprocess as sp
import tempfile
import urllib.request
import zipfile

import office

PIN = "086af95ca498141a3bfebfdbef694a2bd53b541b"
UPSTREAM = "https://github.com/mickael-kerjean/filestash.git"
HERE = Path(__file__).resolve().parent


def plugin(src, archive):
    if not archive:
        archive = src / 'plugin.zip'
        urllib.request.urlretrieve("https://downloads.filestash.app/latest/plugins/plg_authenticate_openid.zip", archive)
    # The vendor regularly repacks the same sources with new ZIP timestamps.
    # Pin the three installed files individually and ignore all other entries.
    pinned = {
        "index.go": "1a2cfc51f0eb7c36922a939f2e1a97243b88c644e28222ff549e890a89a66dda",
        "utils.go": "e7c2b8ecafc6a9bd9a45be02484ed06283d1091ccfaaa2a4891964ad00c2186f",
        "LICENSE": "41003d4a74749c0220e33dd415042164b5a1093ed401f36277234f772d22d3d0",
    }
    folder = src / "server/plugin/plg_authenticate_openid"
    folder.mkdir(exist_ok=True)
    with zipfile.ZipFile(archive) as z:
        for name, digest in pinned.items():
            with z.open("plg_authenticate_openid/" + name) as entry:
                data = entry.read((1 << 20) + 1)
            if hashlib.sha256(data).hexdigest() != digest:
                raise ValueError("Verify OIDC source update first: " + name)
            (folder / name).write_bytes(data)
    return [f"server/plugin/plg_authenticate_openid/{name}" for name in pinned]


FFMPEG = "ffmpeg-9.1-essentials_build"
FFMPEG_URL = f"https://github.com/GyanD/codexffmpeg/releases/download/9.1/{FFMPEG}.zip"
FFMPEG_SHA = "b9bbbb3acece000cbeec994f856649354e52c773807841e78908374b24d658fd"


def package(src, out, archive):
    if not archive:
        archive = src / (FFMPEG + ".zip")
        urllib.request.urlretrieve(FFMPEG_URL, archive)
    with archive.open("rb") as f:
        if hashlib.file_digest(f, "sha256").hexdigest() != FFMPEG_SHA:
            raise ValueError("unexpected FFmpeg archive")
    with zipfile.ZipFile(archive) as bundle:
        ffmpeg = bundle.read(FFMPEG + "/bin/ffmpeg.exe")
        license = bundle.read(FFMPEG + "/LICENSE")
    binary = src / "filestash.exe"
    sp.run(["go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -X "
            + "github.com/mickael-kerjean/filestash/server/plugin/plg_preview.ffmpegSHA="
            + hashlib.sha256(ffmpeg).hexdigest(), "-o", str(binary), "./cmd"],
           check=True, cwd=src, env=dict(os.environ, GOOS="windows", GOARCH="amd64"))
    with zipfile.ZipFile(out, "w") as z:
        for name, data in [("filestash.exe", binary.read_bytes()), ("ffmpeg.exe", ffmpeg),
                           ("FFmpeg-LICENSE.txt", license), ("FFmpeg-source.txt", (FFMPEG_URL + "\n"
                            "https://github.com/GyanD/codexffmpeg/releases/tag/9.1\n"
                            "https://ffmpeg.org/releases/ffmpeg-9.1.tar.xz\n").encode())]:
            z.writestr(zipfile.ZipInfo(name), data, compress_type=zipfile.ZIP_DEFLATED)
    with out.open("rb") as f:
        print(out.name, hashlib.file_digest(f, "sha256").hexdigest())


# Keep the rebuild and installation manifests explicit. The working directory
# can contain local.env, keys or state belonging to a live installation.
OVERLAY = {
    "cmd": ("service.go", "service_test.go"),
    "server/pkg/deployment": ("deployment.go",),
    "server/pkg/admin": ("catalog_admin.go", "catalog_admin_test.go"),
    "server/pkg/session": ("device.go", "device.html", "device_test.go"),
    "server/pkg/files": (
        "library.go", "library_snapshot.go", "library_test.go",
        "library_cleanup.go", "library_cleanup_test.go", "library_remove.go",
        "library_remove_other.go", "library_remove_windows.go",
        "library_remove_test.go", "library_remove_windows_test.go",
    ),
    "server/plugin/plg_backend_local": ("backend_test.go",),
    "server/plugin/plg_preview": (
        "preview.go", "preview_test.go", "video.go", "video_test.go",
        "metrics.go", "metrics_test.go", "thumb_store.go", "thumb_id_windows.go",
        "thumb_id_other.go", "thumb_warm.go", "thumb_test.go",
    ),
    "public/assets/pages/filespage": ("library.css", "library.js"),
    "public/assets/pages/adminpage": ("ctrl_catalog.js", "ctrl_catalog.css"),
    "public/assets/pages/viewerpage": ("application_movie.js", "application_office.js"),
}
PATCHES = ("windows.patch", "admin.patch")
FILES = {
    name + (".in" if name.endswith(".go") else ""): f"{folder}/{name}"
    for folder, names in OVERLAY.items() for name in names
}
SOURCES = ("build.py", "office.py", *PATCHES, *FILES)
TEST_PACKAGES = ["./" + path for path in OVERLAY if not path.startswith("public/")]


def checkout(src, source):
    if Path(source).is_dir():
        source = str(Path(source).resolve())
    for cmd in (["init", "-q"], ["fetch", "-q", "--depth=1", "--", source, PIN],
                ["checkout", "-q", "--detach", PIN]):
        sp.run(["git", "-c", "core.autocrlf=false", *cmd], check=True, cwd=src)


def prepare(src, archive):
    for name in SOURCES:
        if (HERE / name).is_symlink() or not (HERE / name).is_file():
            raise ValueError("Missing or linked source: " + name)
    installed = plugin(src, archive)
    for name in PATCHES:
        sp.run(["git", "apply", str(HERE / name)], check=True, cwd=src)
    for name, dest in FILES.items():
        (src / dest).parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(HERE / name, src / dest)
        installed.append(dest)
    sp.run(["go", "generate", "./server/pkg/env", "./server/pkg/mime"], cwd=src, check=True)
    # Stabilize the generated map and timestamps for reproducible builds.
    mime = "server/pkg/mime/mime_generated.go"
    lines = (src / mime).read_text(encoding="utf-8").splitlines()
    if lines[2] != "func init() {" or lines[-1] != "}":
        raise ValueError("Unexpected MIME generator output")
    (src / mime).write_text("\n".join(lines[:3] + sorted(lines[3:-1]) + ["}", ""]),
                            encoding="utf-8", newline="\n")
    constants = "server/pkg/env/constants_generated.go"
    ref = hashlib.sha256(b"".join((HERE / name).read_bytes() for name in SOURCES)).hexdigest()[:40]
    (src / constants).write_text(f'package env\nvar BUILD_REF = "{ref}"\nvar BUILD_DATE = "20270101"\n',
                                 encoding="utf-8", newline="\n")
    return [*installed, mime, constants]


def test(src):
    # The entry point embeds this file. Replace it with the corresponding
    # source only for release builds, after all tests have passed.
    with zipfile.ZipFile(src / "cmd/source.zip", "w"):
        pass
    sp.run(["go", "test", "-count=1", *TEST_PACKAGES], check=True, cwd=src)
    if os.name != "nt":
        target = src / "windows-tests"
        target.mkdir()
        sp.run(["go", "test", "-c", "-o", str(target), *TEST_PACKAGES], check=True, cwd=src,
               env=dict(os.environ, GOOS="windows", GOARCH="amd64"))


def source_bundle(src, installed):
    # The checkout was fetched at PIN into an empty directory. Use only paths
    # tracked at that revision plus reviewed additions. No recursive archiving.
    tracked = sp.check_output(["git", "ls-files", "-z"], cwd=src).decode().split("\0")[:-1]
    with zipfile.ZipFile(src / "cmd/source.zip", "w") as z:
        def add(name, data):
            z.writestr(zipfile.ZipInfo(name), data, compress_type=zipfile.ZIP_DEFLATED)

        for name in sorted(set(tracked + installed)):
            path = src / name
            if path.is_symlink() or not path.resolve().is_relative_to(src.resolve()):
                raise ValueError("Linked source: " + name)
            add(name, path.read_bytes())
        for name in SOURCES:
            add("windows/" + name, (HERE / name).read_bytes())
        for module in ("github.com/gen2brain/h265", "github.com/disintegration/imaging"):
            folder = sp.check_output(["go", "list", "-m", "-f", "{{.Dir}}", module], cwd=src).decode().strip()
            if not folder:
                raise ValueError("Missing module: " + module)
            add("windows/licenses/" + module + "/LICENSE", (Path(folder) / "LICENSE").read_bytes())
        add("windows/viewers.txt", b"See office.py for exact versions and digests.\n"
            b"LibreOffice WASM MPL 2.0 https://github.com/matbeedotcom/libreoffice-document-converter\n"
            b"LibreOffice sources https://www.libreoffice.org/download/download-libreoffice/\n"
            b"docx-preview https://github.com/VolodymyrBaydalka/docxjs and https://github.com/Stuk/jszip\n")
        add("windows/README.txt", b"Filestash for Windows, modified January 2027. See LICENSE.\n"
            b"OpenID plugin by Mickael Kerjean, CC BY-NC 4.0. See server/plugin/plg_authenticate_openid/LICENSE.\n"
            b"To rebuild using Git, Go 1.27 and Python 3.11+, run python windows/build.py.\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plugin", type=Path, help="local OpenID plugin ZIP")
    parser.add_argument("--packages", type=Path, help="directory of pinned npm pack archives")
    parser.add_argument("--source", default=UPSTREAM, help="upstream repository or local clone")
    parser.add_argument("--ffmpeg", type=Path, help="verified FFmpeg essentials ZIP for Windows")
    parser.add_argument("--output", type=Path, default=Path("filestash.zip"))
    parser.add_argument("--test-only", action="store_true", help="run tests without bundling Office or FFmpeg")
    args = parser.parse_args()
    # Never point Filestash test processes at live data or configuration.
    for name in list(os.environ):
        if name in ("CONFIG_ENCRYPT", "CONFIG_SECRET", "DEBUG", "GOOS", "GOARCH") or (
            name.startswith("FILESTASH_") and name != "FILESTASH_TEST_FFMPEG"
        ):
            del os.environ[name]
    os.environ.update(CGO_ENABLED="0", GOWORK="off")
    with tempfile.TemporaryDirectory() as tmp:
        src = Path(tmp)
        checkout(src, args.source)
        installed = prepare(src, args.plugin)
        test(src)
        if not args.test_only:
            office.install(src, args.packages)
            source_bundle(src, installed)
            package(src, args.output.resolve(), args.ffmpeg)


if __name__ == "__main__":
    main()
