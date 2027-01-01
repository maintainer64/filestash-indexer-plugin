// SPDX-License-Identifier: AGPL-3.0-only
import { toHref } from "../../lib/skeleton/router.js";

// One player per feed. The only element created for an idle photo is a button
// alongside the photo link. Never give the browser a movie URL until a click.
export function livePhotos({ russian, clips }) {
    const play = russian ? "Воспроизвести Live Photo" : "Play Live Photo";
    const cancel = russian ? "Остановить Live Photo" : "Stop Live Photo";
    let active;

    function stop(container) {
        if (!active || (container && !container.contains(active.button))) return false;
        const { button, video, request, preview } = active;
        active = null;
        button.setAttribute("aria-pressed", "false");
        button.removeAttribute("aria-busy");
        button.title = play;
        request?.abort();
        video.onplaying = video.onended = video.onerror = null;
        video.pause();
        video.removeAttribute("src");
        video.load();
        video.remove();
        if (preview) URL.revokeObjectURL(preview);
        return true;
    }

    function attach(item, file) {
        const list = item.firstElementChild;
        list.classList.add("live-photo");
        const button = document.createElement("button");
        button.type = "button";
        button.dataset.live = "";
        button.textContent = "LIVE";
        button.title = play;
        button.setAttribute("aria-label", play + " · " + file.path.split("/").pop());
        button.setAttribute("aria-pressed", "false");
        list.append(button);

        button.onclick = () => {
            const same = active?.button === button;
            stop();
            if (same) return;
            item.querySelector("[data-live-open]")?.remove();
            const path = "/" + file.live_video.path;
            const original = toHref("/api/files/cat?path=") + encodeURIComponent(path);
            const video = document.createElement("video");
            video.dataset.livePreview = "";
            video.muted = true;
            video.playsInline = true;
            video.setAttribute("aria-hidden", "true");
            (list.dataset.type === "grid" ? list : item).append(video);
            const current = active = { button, video };
            button.setAttribute("aria-pressed", "true");
            button.setAttribute("aria-busy", "true");
            button.title = cancel;
            video.onended = () => stop();

            function failed() {
                if (active !== current) return;
                stop();
                const link = document.createElement("a");
                link.dataset.liveOpen = "";
                link.textContent = russian ? "Открыть видео ↗" : "Open video ↗";
                link.title = russian ? "Предпросмотр недоступен. Открыть видео" : "Preview unavailable. Open video";
                link.target = "_blank";
                link.rel = "noopener";
                link.href = clips ? toHref("/view" + path.split("/").map(encodeURIComponent).join("/")) : original;
                item.append(link);
            }
            // Some browsers play only the audio track of an HEVC movie. Retry
            // once through the same bounded H.264 converter as the movie viewer.
            async function unsupported() {
                if (active !== current || current.request) return;
                if (!clips) return failed();
                current.request = new AbortController();
                video.onerror = video.onplaying = null;
                video.pause();
                video.removeAttribute("src");
                video.load();
                button.setAttribute("aria-busy", "true");
                try {
                    const headers = { "X-Requested-With": "XmlHttpRequest" };
                    if (window.BEARER_TOKEN) headers.Authorization = "Bearer " + window.BEARER_TOKEN;
                    const res = await fetch(original + "&preview=clip", { headers, signal: current.request.signal });
                    if (!res.ok || res.headers.get("Content-Type") !== "video/mp4") return failed();
                    const data = await res.blob();
                    if (active !== current) return;
                    current.preview = URL.createObjectURL(data);
                    start(current.preview, failed);
                } catch {
                    failed();
                }
            }
            function start(src, error) {
                video.onerror = error;
                video.onplaying = () => {
                    if (!video.videoWidth) return error();
                    button.removeAttribute("aria-busy");
                    video.classList.add("playing");
                };
                video.src = src;
                video.play().catch(error);
            }
            start(original, unsupported);
        };
    }
    return { attach, stop };
}
