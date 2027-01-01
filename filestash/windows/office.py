"""Pin browser-only viewers. No third-party requests from the web app at runtime."""
import gzip
import hashlib
import shutil
import tarfile
import urllib.request

PACKAGES = [
    ("@matbee/libreoffice-converter", "2.7.2", "14d670936fe220ee49becbfd40bf233ceabb94981fa9987fccde345449ee2c3a",
     ["dist/browser.js", "dist/browser.worker.global.js", "wasm/soffice.js", "wasm/soffice.worker.js",
      "wasm/soffice.data", "wasm/soffice.wasm", "package.json"]),
    ("docx-preview", "0.4.1", "b5c34d9fb04b3d70ba8cde8a71e2d361325993652ea917817654ed9431750432",
     ["dist/docx-preview.min.js", "LICENSE"]),
    ("jszip", "3.10.1", "5117f4a2a645aeb307bf3b829c575ad58135cc97e75291e594532ab5b5b21b23",
     ["dist/jszip.min.js", "LICENSE.markdown"]),
]


def install(src, cache):
    viewer = src / 'public/assets/pages/viewerpage'
    dest = viewer / 'office'
    dest.mkdir(exist_ok=True)
    for name, version, digest, paths in PACKAGES:
        archive = name.split("/")[-1] + "-" + version + ".tgz"
        if cache:
            local = cache / archive.replace("libreoffice-", "matbee-libreoffice-")
        else:
            local = src / archive
            urllib.request.urlretrieve(f"https://registry.npmjs.org/{name}/-/{archive}", local)
        with local.open('rb') as file:
            if hashlib.file_digest(file, "sha256").hexdigest() != digest:
                raise ValueError(f"Unexpected digest for {name}")
        with tarfile.open(local) as package:
            for path in paths:
                item = package.getmember("package/" + path)
                if not item.isfile():
                    raise ValueError(path)
                out = dest / path.split("/")[-1]
                with package.extractfile(item) as data:
                    if path.endswith((".wasm", ".data")):
                        with open(str(out) + ".gz", "wb") as f:
                            with gzip.GzipFile(filename="", mode="wb", fileobj=f, mtime=0, compresslevel=6) as zipped:
                                shutil.copyfileobj(data, zipped)
                    else:
                        out.write_bytes(data.read())
