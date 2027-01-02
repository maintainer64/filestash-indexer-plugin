"""Build the open Windows amd64 Filestash profile in a temporary checkout."""
import argparse
import hashlib
import os
from pathlib import Path
import shutil
import subprocess as sp
import tempfile
import re
import zipfile

import office

PIN = "086af95ca498141a3bfebfdbef694a2bd53b541b"
UPSTREAM = "https://github.com/mickael-kerjean/filestash.git"
HERE = Path(__file__).resolve().parent


def add_entry(z, name, data):
    entry = zipfile.ZipInfo(name)
    entry.create_system = 3
    entry.external_attr = 0o100644 << 16
    z.writestr(entry, data, compress_type=zipfile.ZIP_DEFLATED, compresslevel=6)


def package(src, out):
    binary = src / "filestash.exe"
    sp.run(["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
            "-ldflags=-s -w", "-o", str(binary), "./cmd"],
           check=True, cwd=src, env=dict(os.environ, GOOS="windows", GOARCH="amd64"))
    with zipfile.ZipFile(out, "w") as z:
        for name, path in [("filestash.exe", binary), ("LICENSE", src / "LICENSE"),
                           ("source.zip", src / "cmd/source.zip"),
                           ("install_ffmpeg.py", HERE / "install_ffmpeg.py"),
                           ("README.md", HERE / "README.md"),
                           ("LibreOffice-NOTICE.txt", HERE / "LibreOffice-NOTICE.txt"),
                           ("LibreOffice-LICENSE.html", HERE / "LibreOffice-LICENSE.html")]:
            add_entry(z, name, path.read_bytes())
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
        "library_people.go", "library_people_test.go",
        "live_receipts.go", "live_receipts_test.go",
        "library_cleanup.go", "library_cleanup_test.go", "library_remove.go",
        "library_remove_other.go", "library_remove_windows.go",
        "library_remove_test.go", "library_remove_windows_test.go",
    ),
    "server/plugin/plg_authenticate_openid": ("oidc.go", "oidc_test.go"),
    "server/plugin/plg_backend_local": ("backend_test.go",),
    "server/plugin/plg_preview": (
        "preview.go", "preview_test.go", "video.go", "video_test.go",
        "metrics.go", "metrics_test.go", "thumb_store.go", "thumb_id_windows.go",
        "thumb_id_other.go", "thumb_warm.go", "thumb_test.go",
    ),
    "public/assets/pages/filespage": ("library.css", "library.js", "live_photo.css", "live_photo.js"),
    "public/assets/pages/adminpage": ("ctrl_catalog.js", "ctrl_catalog.css"),
    "public/assets/pages/viewerpage": ("application_movie.js", "application_office.js"),
}
PATCHES = ("windows.patch", "admin.patch", "oidc.patch")
FILES = {
    name + (".in" if name.endswith(".go") else ""): f"{folder}/{name}"
    for folder, names in OVERLAY.items() for name in names
}
SOURCES = ("build.py", "office.py", "install_ffmpeg.py", "README.md",
           "LibreOffice-LICENSE.html", "LibreOffice-NOTICE.txt", *PATCHES, *FILES)
# Keep one byte-bounded JPEG/HEIF/TIFF reader in the repository. In the
# standalone source archive the same reviewed files live beside this script.
SHARED = ("live_metadata.go", "exif_parse.go")
META = HERE / "metadata" if (HERE / "metadata").is_dir() else HERE.parents[1]
TEST_PACKAGES = ["./" + path for path in OVERLAY if not path.startswith("public/")]


def checkout(src, source):
    if Path(source).is_dir():
        source = str(Path(source).resolve())
    for cmd in (["init", "-q"], ["fetch", "-q", "--depth=1", "--", source, PIN],
                ["checkout", "-q", "--detach", PIN]):
        sp.run(["git", "-c", "core.autocrlf=false", *cmd], check=True, cwd=src)


def prepare(src):
    for name in SOURCES:
        if (HERE / name).is_symlink() or not (HERE / name).is_file():
            raise ValueError("Missing or linked source: " + name)
    installed = []
    for name in SHARED:
        source = META / name
        if source.is_symlink() or not source.is_file():
            raise ValueError("Missing or linked parser: " + name)
        data = source.read_bytes()
        if not data.startswith(b"package main"):
            raise ValueError("Unexpected parser package: " + name)
        dest = "server/plugin/plg_preview/" + name
        (src / dest).parent.mkdir(parents=True, exist_ok=True)
        (src / dest).write_bytes(data.replace(b"package main", b"package plg_preview", 1))
        installed.append(dest)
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
    inputs = [HERE / name for name in SOURCES] + [META / name for name in SHARED]
    ref = hashlib.sha256(b"".join(path.read_bytes() for path in inputs)).hexdigest()[:40]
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
            add_entry(z, name, data)

        for name in sorted(set(tracked + installed)):
            path = src / name
            if path.is_symlink() or not path.resolve().is_relative_to(src.resolve()):
                raise ValueError("Linked source: " + name)
            add(name, path.read_bytes())
        for name in SOURCES:
            add("windows/" + name, (HERE / name).read_bytes())
        for name in SHARED:
            add("windows/metadata/" + name, (META / name).read_bytes())
        # Collect notices from the modules linked into this specific binary.
        modules = sp.check_output(
            ["go", "list", "-deps", "-mod=readonly", "-f",
             "{{if and .Module (not .Module.Main)}}{{.Module.Path}}|{{.Module.Dir}}{{end}}", "./cmd"],
            cwd=src, env=dict(os.environ, GOOS="windows", GOARCH="amd64"), encoding="utf-8")
        for line in sorted(set(modules.splitlines()) - {""}):
            module, folder = line.split("|", 1)
            if not folder:
                raise ValueError("Missing module: " + module)
            for file in sorted(Path(folder).iterdir()):
                if file.is_file() and re.fullmatch(r"(licen[cs]e|copying|copyright|notice|patents)([._-].*)?",
                                                   file.name, flags=re.IGNORECASE):
                    add("windows/licenses/" + module + "/" + file.name, file.read_bytes())
        goroot = Path(sp.check_output(["go", "env", "GOROOT"], cwd=src, encoding="utf-8").strip())
        license_file = goroot / "LICENSE"
        if not license_file.exists() and goroot.name == "libexec":
            license_file = goroot.parent / "LICENSE"
        add("windows/licenses/go/LICENSE", license_file.read_bytes())
        office_dir = src / "public/assets/pages/viewerpage/office"
        for name in ("LICENSE", "LICENSE.markdown", "package.json"):
            add("windows/licenses/viewers/" + name, (office_dir / name).read_bytes())
        add("windows/viewers.txt", b"See office.py for exact versions and digests.\n"
            b"LibreOffice WASM MPL 2.0 https://www.mozilla.org/en-US/MPL/2.0/\n"
            b"https://github.com/matbeedotcom/libreoffice-document-converter/tree/b72a3d584bc28c5111afafcf25def7a24fb5fcb0\n"
            b"https://github.com/LibreOffice/core/tree/d1c9e0e4e1ddeb24fe8f93e56860b3765043f8b1\n"
            b"docx-preview https://github.com/VolodymyrBaydalka/docxjs and https://github.com/Stuk/jszip\n")
        add("windows/README.txt", b"Filestash for Windows, modified January 2027. See LICENSE.\n"
            b"To rebuild using Git, Go 1.27 and Python 3.11+, run python windows/build.py.\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--packages", type=Path, help="directory of pinned npm pack archives")
    parser.add_argument("--source", default=UPSTREAM, help="upstream repository or local clone")
    parser.add_argument("--output", type=Path, default=Path("filestash.zip"))
    parser.add_argument("--test-only", action="store_true", help="run tests without bundling Office")
    args = parser.parse_args()
    # Never point Filestash test processes at live data or configuration.
    for name in list(os.environ):
        if name in ("CONFIG_ENCRYPT", "CONFIG_SECRET", "DEBUG", "GOOS", "GOARCH") or (
            name.startswith("FILESTASH_") and name != "FILESTASH_TEST_FFMPEG"
        ):
            del os.environ[name]
    os.environ.update(CGO_ENABLED="0", GOWORK="off", GOAMD64="v1")
    with tempfile.TemporaryDirectory() as tmp:
        src = Path(tmp)
        checkout(src, args.source)
        installed = prepare(src)
        test(src)
        if not args.test_only:
            office.install(src, args.packages)
            source_bundle(src, installed)
            package(src, args.output.resolve())


if __name__ == "__main__":
    main()
