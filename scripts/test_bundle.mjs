// Exercise Filestash's real import rewriting, including code inside string literals.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { runInNewContext } from "node:vm";
import { execFileSync } from "node:child_process";
import assert from "node:assert/strict";

const dir = join(process.argv[2], "public/assets");
const read = name => readFileSync(join(dir, name), "utf8");
const window = {};
const origin = "http://127.0.0.1:8334";
runInNewContext(read("boot/bundler_init.js").replaceAll("import.meta.url", JSON.stringify(origin)), { window, URL });
for (const name of ["pages/filespage/library.js", "pages/filespage/live_photo.js", "pages/adminpage/ctrl_catalog.js"]) {
    const path = "/assets/" + name;
    const code = read(name);
    window.bundler.register(path, code);
    const decoded = decodeURIComponent(window.bundler.esModules[origin + path].split(",")[1]);
    execFileSync(process.execPath, ["--input-type=module", "--check"], {input: decoded});
    for (const line of decoded.split("\n")) {
        if (line.includes(origin)) assert.match(line, /^import |\.js["']/, "Unexpected rewrite in " + name);
    }
}
