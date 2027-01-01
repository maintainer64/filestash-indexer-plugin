import { createElement, onDestroy } from "../../lib/skeleton/index.js";
import { qs, safe } from "../../lib/dom.js";
import { renderMenubar, buttonDownload, buttonFullscreen, buttonChromecast } from "./component_menubar.js";

export default function(render, { getFilename, getDownloadUrl }) {
    const page = createElement(`
        <div class="component_movie" style="min-height:0;background:#111;color:#fff">
            <component-menubar filename="${safe(getFilename())}"></component-menubar>
            <div style="flex:1;min-height:0;position:relative">
                <video style="position:absolute;width:100%;height:100%;object-fit:contain"
                    controls playsinline preload="metadata" controlslist="nodownload"></video>
            </div>
            <div style="text-align:center;padding:12px;line-height:1.7">
                <span role="status" style="margin:0 10px"></span>
                <button type="button" style="background:#f4f4f4;color:#222;padding:6px 12px;border-radius:6px;cursor:pointer"></button>
            </div>
        </div>
    `);
    render(page);
    const video = qs(page, "video");
    const action = qs(page, "button");
    const status = qs(page, "[role=status]");
    const original = getDownloadUrl(false);
    renderMenubar(qs(page, "component-menubar"),
        buttonDownload(getDownloadUrl()), buttonFullscreen(video), buttonChromecast(video));
    video.poster = original + "&thumbnail=true";

    let request = null;
    let preview = null;
    function reset() {
        request?.abort();
        request = null;
        video.pause();
        video.removeAttribute("src");
        video.load();
        if (preview) URL.revokeObjectURL(preview);
        preview = null;
    }
    onDestroy(reset);

    function loadOriginal() {
        reset();
        status.textContent = "";
        action.textContent = "Посмотреть фрагмент";
        // Let the browser probe the actual tracks, even for video/quicktime.
        video.src = original;
    }

    function unsupported() {
        if (!request) {
            video.pause();
            status.textContent = "Браузер не воспроизводит это видео. Можно открыть фрагмент или скачать оригинал.";
        } else if (preview) {
            status.textContent = "Браузер не воспроизводит фрагмент. Оригинал доступен для скачивания.";
        }
    }
    video.onerror = unsupported;
    video.onloadeddata = () => { if (video.videoWidth === 0) unsupported(); };

    action.onclick = async () => {
        if (request) return loadOriginal();
        reset();
        const controller = new AbortController();
        request = controller;
        status.textContent = "Готовим фрагмент…";
        action.textContent = "К оригиналу";
        try {
            const headers = { "X-Requested-With": "XmlHttpRequest" };
            if (window.BEARER_TOKEN) headers.Authorization = "Bearer " + window.BEARER_TOKEN;
            const response = await fetch(original + "&preview=clip", { headers, signal: controller.signal });
            if (!response.ok || response.headers.get("Content-Type") !== "video/mp4") throw new Error("clip");
            const data = await response.blob();
            if (request !== controller) return;
            preview = URL.createObjectURL(data);
            video.src = preview;
            status.textContent = "Фрагмент до 12 секунд · без звука";
            video.play().catch(() => {}); // Native controls remain available when autoplay is blocked.
        } catch {
            if (request === controller) status.textContent = "Не удалось подготовить фрагмент. Можно скачать оригинал.";
        }
    };
    loadOriginal();
}
