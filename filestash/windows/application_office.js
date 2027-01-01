// Local, read-only previews. The download button always uses the unmodified source URL.
import { createElement, onDestroy } from "../../lib/skeleton/index.js";
import { qs, safe } from "../../lib/dom.js";
import { renderMenubar, buttonDownload } from "./component_menubar.js";

const assets = new URL("./office/", import.meta.url);
const limit = 40 * 1024 * 1024;

export default async function(render, { getDownloadUrl, getFilename }) {
    const filename = getFilename();
    const page = createElement(`
        <div class="component_office">
            <component-menubar filename="${safe(filename)}"></component-menubar>
            <div class="scroll-y" style="flex:1; text-align:center; overflow:auto; padding:12px">
                <p role="status">Открываем документ…</p>
            </div>
        </div>
    `);
    render(page);
    renderMenubar(qs(page, "component-menubar"), buttonDownload(getDownloadUrl()));
    const area = qs(page, ".scroll-y");
    const status = qs(area, "[role=status]");
    const controller = new AbortController();
    const { signal } = controller;
    onDestroy(() => controller.abort());
    const timer = setTimeout(() => controller.abort(), 120000);
    try {
        const headers = { "X-Requested-With": "XmlHttpRequest" };
        if (window.BEARER_TOKEN) headers.Authorization = "Bearer " + window.BEARER_TOKEN;
        const response = await fetch(getDownloadUrl(false), { headers, signal });
        if (!response.ok) throw new Error("download");
        if (Number(response.headers.get("Content-Length")) > limit) {
            controller.abort();
            status.textContent = "Для просмотра файлов больше 40 МиБ скачайте оригинал.";
            return;
        }
        const bytes = await response.arrayBuffer();
        if (bytes.byteLength > limit) throw new Error("size");
        if (/\.docx$/i.test(filename)) {
            await renderDocx(area, bytes, signal);
        } else {
            if (!window.crossOriginIsolated) throw new Error("isolation");
            status.textContent = "Загружаем LibreOffice с домашнего сервера…";
            const { WorkerBrowserConverter, createWasmPaths } = await import("./office/browser.js");
            const converter = new WorkerBrowserConverter({
                ...createWasmPaths(assets.href),
                browserWorkerJs: assets.href + "browser.worker.global.js",
            });
            // The bundled Emscripten runtime aborts on the library's PThread shutdown
            // message. End this single-use worker and its children directly.
            const stop = () => converter.worker?.terminate();
            signal.addEventListener("abort", stop, { once: true });
            let pdf;
            try {
                await converter.initialize();
                signal.throwIfAborted();
                status.textContent = "Готовим страницы…";
                const ext = filename.split(".").pop().toLowerCase();
                pdf = (await converter.convert(bytes, { outputFormat: "pdf" }, "preview." + ext)).data;
            } finally {
                signal.removeEventListener("abort", stop);
                stop();
            }
            await renderPDF(area, pdf, signal);
        }
        status.remove();
    } catch {
        status.textContent = "Не удалось открыть предпросмотр. Оригинал можно скачать кнопкой сверху.";
    } finally {
        clearTimeout(timer);
    }
}

// Opaque sandbox blocks embedded HTML from reaching the session or loading linked resources.
async function renderDocx(area, bytes, signal) {
    const libs = await Promise.all(["jszip.min.js", "docx-preview.min.js"].map(async (name) => {
        const r = await fetch(assets.href + name, { signal });
        if (!r.ok) throw new Error(name);
        return (await r.text()).replace(/<\/script/gi, "<\\/script");
    }));
    const frame = document.createElement("iframe");
    frame.title = "DOCX";
    frame.style.cssText = "display:block;width:100%;height:100%;border:0";
    frame.sandbox = "allow-scripts";
    frame.srcdoc = `<!doctype html><meta charset="utf-8">
    <meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data: blob:; base-uri 'none'; form-action 'none'">
    <style>body{margin:0} a{pointer-events:none}</style><main></main>
    <script>${libs.join("\n")}\n</script>
    <script>
    addEventListener("message", async e => {
        if (e.source !== parent) return;
        try {
            await docx.renderAsync(e.data, document.querySelector("main"), null, {renderAltChunks:false, useBase64URL:true});
            parent.postMessage("ready", "*");
        } catch { parent.postMessage("error", "*"); }
    });
    parent.postMessage("viewer-init", "*");
    </script>`;
    await new Promise((resolve, reject) => {
        const receive = e => {
            if (e.source !== frame.contentWindow) return;
            if (e.data === "viewer-init") {
                frame.contentWindow.postMessage(bytes, "*", [bytes]);
                return;
            }
            window.removeEventListener("message", receive);
            if (e.data === "ready") resolve();
            else reject(new Error("DOCX"));
        };
        window.addEventListener("message", receive, { signal });
        signal.addEventListener("abort", reject, { once: true });
        area.appendChild(frame);
    });
}

async function renderPDF(area, data, signal) {
    const lib = await import("../../lib/vendor/pdfjs/pdf.js");
    lib.GlobalWorkerOptions.workerSrc = new URL("../../lib/vendor/pdfjs/pdf.worker.js", import.meta.url).href;
    const task = lib.getDocument({ data, isEvalSupported: false });
    signal.addEventListener("abort", () => task.destroy(), { once: true });
    const doc = await task.promise;
    // Keep a single page in memory, even for very large spreadsheets.
    const bar = createElement('<div><button>Назад</button> <span></span> <button>Вперёд</button></div>');
    const [prev, next] = bar.querySelectorAll("button");
    const canvas = document.createElement("canvas");
    canvas.style.cssText = "margin-top:12px;max-width:100%;height:auto";
    area.append(bar, canvas);
    let index = 1;
    async function show(n) {
        prev.disabled = next.disabled = true;
        const page = await doc.getPage(n);
        const { width, height } = page.getViewport({ scale: 1 });
        const scale = Math.min(2, 2400 / Math.max(width, height));
        const viewport = page.getViewport({ scale });
        canvas.width = Math.ceil(viewport.width);
        canvas.height = Math.ceil(viewport.height);
        await page.render({ canvasContext: canvas.getContext("2d"), viewport }).promise;
        page.cleanup();
        index = n;
        bar.querySelector("span").textContent = n + " / " + doc.numPages;
        prev.disabled = n === 1;
        next.disabled = n === doc.numPages;
        area.scrollTop = 0;
    }
    prev.onclick = () => show(index - 1);
    next.onclick = () => show(index + 1);
    await show(1);
}
