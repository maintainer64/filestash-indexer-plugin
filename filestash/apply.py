#!/usr/bin/env python3
"""Install the native indexer integration into a clean Filestash checkout."""
import argparse
import os
from pathlib import Path
import shutil
import subprocess
import sys

HERE = Path(__file__).resolve().parent
PIN = "086af95ca498141a3bfebfdbef694a2bd53b541b"


def local_profile(root: Path) -> None:
    # Fresh, loopback-only setup. Keep the upstream Local credentials and
    # the standard HTTP and security plugins, with pure Go image previews.
    plugins = root / "server/plugin"
    keep = ("backend_local", "editor_codemirror", "image_golang", "indexer", "license",
            "metadata_sqlite", "search_stateless", "security_scanner", "security_svg", "starter_http")
    imports = ['\t_ "github.com/mickael-kerjean/filestash/server/plugin/plg_' + name + '"' for name in keep]
    (plugins / "index.go").write_text("package plugin\n\nimport (\n" + "\n".join(imports) + "\n)\n", encoding="utf-8")
    shutil.copyfile(HERE / "local/index.go.in", plugins / "plg_backend_local/index.go")
    shutil.copyfile(HERE / "local/index_test.go.in", plugins / "plg_backend_local/index_test.go")
    shutil.copyfile(HERE / "local/state.go.in", root / "server/pkg/env/local_state.go")
    # A read-only viewer must never recursively clear a directory supplied by the user.
    config = root / "server/pkg/config/init.go"
    config.write_text(config.read_text(encoding="utf-8").replace(
        "\tos.RemoveAll(GetAbsolutePath(env.TMP_PATH))\n", ""), encoding="utf-8")
    paths = root / "server/pkg/utils/path.go"
    paths.write_text(paths.read_text(encoding="utf-8").replace(
        'if strings.HasPrefix(base, "/") == false {', 'if !filepath.IsAbs(base) {'), encoding="utf-8")
    starter = plugins / "plg_starter_http/index.go"
    body = starter.read_text(encoding="utf-8")
    if body.count('fmt.Sprintf(":%d", port)') != 1:
        raise SystemExit("Unexpected HTTP starter")
    starter.write_text(body.replace('":%d"', '"127.0.0.1:%d"').replace("listening on :%d", "listening on 127.0.0.1:%d"), encoding="utf-8")


def install(root: Path, local_only: bool = False) -> None:
    def git(*args):
        return subprocess.check_output(["git", "-C", str(root), *args], text=True).strip()

    if Path(git("rev-parse", "--show-toplevel")).resolve() != root or git("rev-parse", "HEAD") != PIN:
        raise SystemExit(f"Expected the Filestash checkout at {PIN}")
    if git("status", "--porcelain", "--untracked-files=normal"):
        raise SystemExit("Use a fresh Filestash checkout to avoid mixing local changes.")

    plugin = root / "server/plugin/plg_indexer"
    pages = root / "public/assets/pages/filespage"
    copies = [(src, plugin / src.stem) for src in sorted((HERE / "plugin").glob("*.go.in"))]
    copies.append((HERE / "workflow.go.in", root / "server/pkg/workflow/trigger/indexer.go"))
    copies += [(HERE / name, pages / name) for name in ("library.js", "library.css")]
    # Shared feed player. Only the Windows profile can also transcode a clip.
    copies += [(HERE / "windows" / name, pages / name) for name in ("live_photo.js", "live_photo.css")]
    if plugin.exists() or len(copies) < 7:
        raise SystemExit("Missing integration files or plugin directory already exists.")
    for src, dest in copies:
        if not src.is_file() or os.path.lexists(dest) or not dest.resolve().is_relative_to(root):
            raise SystemExit(f"Cannot install {src.name}")

    patch = str(HERE / "feed.patch")
    git("apply", "--check", patch)
    git("apply", patch)
    plugin.mkdir()
    for src, dest in copies:
        shutil.copyfile(src, dest)

    if local_only:
        local_profile(root)

    if (HERE / "admin_overlay.py").is_file():
        sys.dont_write_bytecode = True
        from admin_overlay import install_admin
        install_admin(root)
    print(f"Installed Filestash indexer integration in {root}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("checkout", type=Path, help="Path to the pinned Filestash checkout")
    parser.add_argument("--local-only", action="store_true", help="Use the isolated Local profile on loopback")
    args = parser.parse_args()
    install(args.checkout.resolve(strict=True), args.local_only)
