"""Add two authenticated admin pages to the pinned Filestash tree."""
import os
from pathlib import Path
import shutil
import subprocess

CONSOLE = Path(__file__).resolve().parent / "console"


def install_admin(root: Path) -> None:
    api = root / "server/pkg/admin"
    pages = root / "public/assets/pages/adminpage"
    files = [(CONSOLE / f"{name}.in", api / name)
             for name in ("catalog_admin.go", "catalog_admin_test.go")]
    files += [(CONSOLE / name, pages / name)
              for name in ("ctrl_catalog.js", "ctrl_catalog.css")]
    for src, dst in files:
        if not src.is_file() or os.path.lexists(dst) or not dst.resolve().is_relative_to(root):
            raise SystemExit(f"Cannot install {src.name}")
    for options in (["--check"], []):
        subprocess.run(["git", "-C", str(root), "apply", *options,
                        str(CONSOLE / "admin.patch")], check=True)
    for src, dst in files:
        shutil.copyfile(src, dst)
