// SPDX-License-Identifier: AGPL-3.0-only
import { createElement, onDestroy } from "../../lib/skeleton/index.js";
import { fromHref, toHref } from "../../lib/skeleton/router.js";
import { CSS } from "../../helpers/loader.js";
import AdminHOC from "./decorator.js";
import transition from "./animate.js";

const ru = [navigator.language, document.documentElement.lang].some(lang => /^ru(?:[-_]|$)/i.test(lang));
const tr = (en, russian) => ru ? russian : en;

const smartModules = [
    ["exif", tr("Capture time and camera", "Дата съёмки и камера"), "EXIF"],
    ["places", tr("GPS and nearest town", "GPS и ближайший город"), "GeoNames"],
    ["similar", tr("Similar photos", "Похожие фотографии"), "pHash"],
    ["faces", tr("People", "Группировка лиц"), "Buffalo L · 191 MB"],
    ["description", tr("Search by description", "Поиск по описанию"), "SigLIP 2 Base · 382 MB"],
];
const smartPermissions = [
    ["faces", tr("People and face groups", "Люди и группы лиц")],
    ["locations", tr("EXIF, places and precise GPS coordinates", "EXIF, места и точные GPS-координаты")],
    ["semantic", tr("Search by description and find similar photos", "Поиск по описанию и похожие фотографии")],
];
const checkbox = (key, title) => `<label class="permission"><span class="component_checkbox"><input name="${key}" type="checkbox" autocomplete="off"><span></span></span>${title}</label>`;
const smartForm = `
    <details data-analysis>
        <summary>${tr("Photo indexing", "Анализ фотографий")} <small data-queue></small></summary>
        <small role="status" data-smart-status></small>
        <form autocomplete="off" data-smart>
            <fieldset disabled>
                <legend>${tr("Local analysis", "Локальный анализ")}</legend>
                <small>${tr("Models use cached thumbnails by default. The Windows preview worker collects EXIF while generating new previews.", "По умолчанию модели используют миниатюры из кэша. Filestash для Windows получает EXIF при создании миниатюр.")}</small>
                <small>${tr("People and coordinates are visible to users with access to the photos.", "Люди и координаты видны пользователям с доступом к фотографиям.")}</small>
                <small>${tr("Download models separately. The first one also installs ONNX Runtime.", "Модели скачиваются отдельно. Вместе с первой устанавливается ONNX Runtime.")}</small>
                <small>${tr("Enter a description in the search bar. Select a person in photo details to see other photos of them.", "Введите описание в общей строке поиска. Выбор человека в сведениях о снимке покажет фотографии с ним.")}</small>
                <small>${tr("The pretrained Buffalo L weights require non-commercial research use or a separate license.", "Веса Buffalo L предназначены только для некоммерческих исследований или использования по отдельной лицензии.")} <a href="https://github.com/deepinsight/insightface/blob/master/model_zoo/README.md" target="_blank" rel="noopener noreferrer">InsightFace</a></small>
                <small hidden data-cache-warning>${tr("To analyze thumbnails, start the indexer with", "Для анализа миниатюр запустите индексатор с")} <code>--smart-cache</code> ${tr("or", "или")} <code>--mcp-cache</code>.</small>
                <small hidden data-inference-warning>${tr("Face grouping and search by description require a Windows x64 indexer.", "Для группировки лиц и поиска по описанию нужен индексатор Windows x64.")}</small>
                ${smartModules.map(([key, title, model]) => `
                    <div class="operation">
                        <div>${checkbox(key, title)}<small>${model}</small></div>
                        ${["exif","similar"].includes(key) ? "" : `<button class="light" type="button" data-install="${key}"></button>`}
                    </div>`).join("")}
                <small>${tr("Nearest town based on", "Ближайшие города по данным")} <a href="https://www.geonames.org/" target="_blank" rel="noopener noreferrer">GeoNames</a> (<a href="https://creativecommons.org/licenses/by/4.0/" target="_blank" rel="noopener noreferrer">CC BY 4.0</a>)</small>
                <div class="fields">
                    <label>${tr("Interval, ms", "Интервал, мс")}
                        <input name="interval_ms" type="number" class="component_input" min="250" max="60000" required>
                    </label>
                    <label>${tr("Unload after idle time, min", "Выгрузить при простое, мин")}
                        <input name="idle_minutes" type="number" class="component_input" min="1" max="60" required>
                    </label>
                </div>
                <small>${tr("One CPU thread", "Один поток CPU")}</small>
                ${checkbox("pause_busy", tr("Pause when busy", "Пауза при нагрузке"))}
                ${checkbox("manual_only", tr("Queue photos manually only", "Добавлять фото в очередь только вручную"))}
                ${checkbox("paused", tr("Pause photo analysis and archive reads", "Приостановить анализ и чтение архива"))}
                <div class="operation" data-frame-option hidden>
                    <div>
                        ${checkbox("high_resolution", tr("Use larger frames for people and search by description", "Использовать крупные кадры для лиц и поиска по описанию"))}
                        <small>${tr("Filestash for Windows uses the same read for a new preview and a frame up to 1600 px. Manual mode skips automatic analysis. Existing photos require a separate request.", "Filestash для Windows читает оригинал нового или изменённого снимка и готовит кадр до 1600 пикселей даже при наличии миниатюры. В ручном режиме автоматический анализ выключен. Чтение архива запускается отдельно.")}</small>
                    </div>
                </div>
                <button class="emphasis" type="submit">${tr("Save", "Сохранить")}</button>
            </fieldset>
        </form>
        <fieldset data-tasks disabled>
            <legend>${tr("Queue", "Очередь")}</legend>
            <small data-smart-error></small>
            <small data-awaiting></small>
            <small>${tr("With original frames enabled, cached tasks only calculate pHash. Retry can read originals.", "В режиме крупных кадров обработка кэша доступна только для pHash. Повтор ошибок может снова прочитать оригиналы.")}</small>
            <button class="light" data-job="sample">${tr("Sample up to 500 photos", "Проба на 500 фото")}</button>
            <button class="light" data-job="backfill">${tr("Analyze cached thumbnails", "Обработать кэш")}</button>
            <button class="light" data-job="retry">${tr("Retry missing and failed items", "Повторить пропуски и ошибки")}</button>
            <button class="light" data-job="refresh">${tr("Refresh status", "Обновить состояние")}</button>
        </fieldset>
        <fieldset data-originals hidden disabled>
            <legend>${tr("Archive originals", "Оригиналы из архива")}</legend>
            <small>${tr("These actions read unprocessed photos from disk even in manual mode. Frames go into the analysis queue above. Failed originals can be retried. People and descriptions never fall back to thumbnails in this mode.", "Эти действия читают необработанные фотографии с диска даже в ручном режиме. Полученные кадры попадают в очередь анализа выше. При ошибке оригинала анализ можно повторить. Для лиц и описаний миниатюры с SSD в этом режиме не используются.")}</small>
            <small data-originals-counts aria-live="polite"></small>
            <small data-originals-hint></small>
            <button class="light" data-job="sample_originals">${tr("Sample up to 500 originals", "Проба до 500 оригиналов")}</button>
            <button class="light" data-job="backfill_originals">${tr("Read remaining originals", "Прочитать оставшиеся оригиналы")}</button>
            <button class="light" data-job="cancel_originals">${tr("Cancel pending reads", "Отменить ожидающие чтения")}</button>
        </fieldset>
        <fieldset>
            <legend>${tr("People and places", "Люди и места")}</legend>
            <small>${tr("Check the photos for a group in the feed before making changes.", "Перед изменениями проверьте снимки нужной группы в ленте.")}</small>
            <button data-load-people class="light">${tr("Load groups", "Показать группы")}</button>
            <button data-load-places class="light" hidden aria-expanded="false" aria-controls="indexed-places">${tr("Show places", "Показать места")}</button>
            <div id="indexed-places" hidden></div>
            <form data-people autocomplete="off" hidden>
                <small data-truncated hidden>${tr("Only the most common and named groups are shown.", "Здесь показаны только подписанные и самые частые группы.")}</small>
                <label hidden>${tr("Find a group by name or number", "Найти группу по имени или номеру")}<input class="component_input" name="findGroup" maxlength="64"></label>
                <label>${tr("Group", "Группа")}<select name="person" class="component_input" required></select></label>
                <a data-view-person target="_blank" rel="noopener noreferrer">${tr("Show in feed", "Показать в ленте")}</a>
                <label>${tr("Action", "Действие")}
                    <select name="operation" class="component_input">
                        <option value="rename">${tr("Rename", "Дать имя")}</option>
                        <option value="merge">${tr("Merge into another group", "Объединить с другой группой")}</option>
                        <option value="split">${tr("Separate a photo", "Выделить фото в новую группу")}</option>
                        <option value="ignore">${tr("Ignore group", "Скрыть группу")}</option>
                    </select>
                </label>
                <label>${tr("Name", "Имя")}<input class="component_input" name="label" maxlength="64" required></label>
                <label hidden>${tr("Find a target by name or number", "Найти целевую группу по имени или номеру")}<input class="component_input" name="toGroup" maxlength="64"></label>
                <label>${tr("Target group", "Целевая группа")}<select name="destination" class="component_input" required></select></label>
                <label>${tr("Relative file path", "Путь внутри библиотеки")}<input class="component_input" name="photo" maxlength="4096" placeholder="Photos/IMG_0001.jpg" required spellcheck="false"></label>
                <button type="submit" class="emphasis">${tr("Apply", "Применить")}</button>
            </form>
        </fieldset>
    </details>`;

const indexForm = `
    <form autocomplete="off">
        <fieldset disabled>
            <legend>${tr("Library", "Библиотека")}</legend>
            <label>${tr("Folders in the library", "Папки внутри библиотеки")}
                <textarea name="folders" class="component_textarea" rows="4" required spellcheck="false" placeholder="${tr("Photos/Trips&#10;Documents", "Фото/Поездки&#10;Документы")}"></textarea>
            </label>
            <small>${tr("Enter one folder per line. Subfolders are included. A single dot selects the whole library.", "По одной папке в строке, включая её вложенные папки. Точка означает всю библиотеку.")}</small>
            <label>${tr("MCP thumbnail limit in GiB", "Лимит миниатюр MCP в ГиБ")}
                <input name="cache" type="number" min="1" max="20" required class="component_input">
            </label>
            <small>${tr("Choose 1 to 20 GiB. The next previews run uses this limit and keeps existing files.", "От 1 до 20 ГиБ. Применяется при следующем запуске previews. Существующие файлы сохранятся.")}</small>
            <button class="emphasis">${tr("Save", "Сохранить")}</button>
        </fieldset>
    </form>
    ${smartForm}
    <fieldset data-maintenance disabled>
        <legend>${tr("Maintenance", "Обслуживание")}</legend>
        <div class="operation">
            <div>${tr("Check folders for changes", "Сверить папки")}<small>${tr("Update the index and reuse hashes for unchanged files.", "Проверить изменения, сохранив хеши неизменённых файлов.")}</small></div>
            <button class="light" data-op="reconcile">${tr("Check", "Сверить")}</button>
        </div>
        <div class="operation">
            <div>${tr("Rebuild the index", "Пересобрать индекс")}<small>${tr("Check duplicates again. This may keep the drive busy for a while. Tokens and thumbnails are preserved.", "Заново проверить совпадения. Может надолго занять HDD. Токены и миниатюры сохранятся.")}</small></div>
            <button class="light" data-op="rebuild">${tr("Rebuild", "Пересобрать")}</button>
        </div>
    </fieldset>`;

const mcpForm = `
    <form autocomplete="off">
        <fieldset disabled>
            <legend>${tr("New token", "Новый токен")}</legend>
            <div class="fields">
                <label>${tr("Client name", "Имя клиента")}
                    <input name="client" class="component_input" required maxlength="64" pattern="[a-z0-9][a-z0-9_\\-]{0,63}" placeholder="reader" title="${tr("Lowercase letters a–z, digits, hyphens and underscores", "Строчные латинские буквы, цифры, дефис и подчёркивание")}">
                </label>
                <label>${tr("Lifetime in days", "Срок в днях")}
                    <input name="days" type="number" min="1" max="365" value="30" class="component_input" required>
                </label>
            </div>
            <label>${tr("Folder in the library", "Папка внутри библиотеки")}
                <input name="folder" class="component_input" placeholder="${tr("Photos/Trips", "Фото/Поездки")}" required spellcheck="false">
            </label>
            <small>${tr("A single dot grants access to the entire index, including future folders. Enter an exact path to restrict access.", "Точка открывает весь индекс, включая будущие папки. Укажите точный путь для ограничения доступа.")}</small>
            <label class="permission"><span class="component_checkbox"><input type="checkbox" checked disabled><span></span></span>${tr("Index and duplicates", "Индекс и дубликаты")}</label>
            <label class="permission"><span class="component_checkbox"><input name="previews" type="checkbox"><span></span></span>${tr("Cached thumbnails", "Готовые миниатюры")}</label>
            <small data-previews></small>
            ${smartPermissions.map(([key, title]) => checkbox(key, title)).join("")}
            <label class="permission"><span class="component_checkbox"><input name="originals" type="checkbox" autocomplete="off"><span></span></span>${tr("Read original files from disk", "Чтение оригиналов с диска")}</label>
            <small>${tr("Allows full file downloads. All MCP tools are read-only.", "Позволяет скачать файл целиком. Все права MCP ограничены чтением.")}</small>
            <button class="emphasis">${tr("Issue token", "Выпустить токен")}</button>
        </fieldset>
    </form>
    <fieldset data-secret hidden>
        <legend>${tr("Save your token now", "Сохраните токен сейчас")}</legend>
        <small>${tr("You cannot view this token again after you hide it.", "После закрытия его нельзя будет посмотреть повторно.")}</small>
        <input aria-label="${tr("New token", "Новый токен")}" class="component_input" readonly spellcheck="false" autocomplete="off">
        <button class="emphasis" data-copy>${tr("Copy", "Скопировать")}</button>
        <button class="light" data-close>${tr("Hide", "Скрыть")}</button>
    </fieldset>
    <fieldset><legend>${tr("Clients", "Клиенты")}</legend><div data-clients></div></fieldset>`;

export default AdminHOC(async function(render) {
    const mcp = fromHref(location.pathname) === "/admin/mcp";
    const page = createElement(`
        <div class="catalog-admin formbuilder">
            <style>${await CSS(import.meta.url, "ctrl_catalog.css")}</style>
            <h2>${mcp ? tr("MCP tokens", "Токены MCP") : tr("Indexer", "Индексатор")}</h2>
            <div class="catalog-content">
                <div class="summary"><span data-state>${tr("Loading…", "Загрузка…")}</span><button data-refresh>${tr("Refresh", "Обновить")}</button></div>
                <div role="status" aria-live="polite"></div>
                ${mcp ? mcpForm : indexForm}
            </div>
        </div>`);
    render(transition(page));
    const get = selector => page.querySelector(selector);
    const form = get("form");
    const fields = form.elements;
    const box = get("form fieldset");
    const status = get("[role=status]");
    const abort = new AbortController();
    const secret = get("[data-secret] input");
    let busy = false;
    let last, checkTimer;
    function hideSecret() {
        if (!secret) return;
        secret.value = "";
        get("[data-secret]").hidden = true;
        get("[data-copy]").textContent = tr("Copy", "Скопировать");
    }
    window.addEventListener("pagehide", hideSecret, { signal: abort.signal });
    onDestroy(() => { clearTimeout(checkTimer); abort.abort(); hideSecret(); });

    async function api(resource, input) {
        const res = await fetch(toHref("/admin/api/catalog/" + resource), {
            method: input ? "POST" : "GET", credentials: "same-origin", mode: "same-origin",
            cache: "no-store", redirect: "error", signal: abort.signal,
            headers: { "X-Requested-With": "XmlHttpRequest", "Content-Type": "application/json", "Accept": "application/json" },
            body: input ? JSON.stringify(input) : undefined
        });
        if (!res.ok) {
            if ([401,403].includes(res.status)) throw new Error(tr("Open the local admin console and sign in again.", "Откройте локальную консоль и войдите заново."));
            if (resource === "people" && [400,409,422].includes(res.status))
                throw new Error(tr("Check the selected groups and photo. Two people on the same photo cannot be merged. A split needs at least two photos.", "Проверьте группы и путь. Нельзя объединить людей с одного снимка. Для разделения нужно хотя бы два снимка."));
            if (res.status === 409) throw new Error(resource === "mcp" ? tr("That name is already in use. Choose another.", "Имя занято. Выберите другое.") : tr("An operation is already running.", "Операция уже выполняется."));
            if (res.status === 400) throw new Error(tr("Check the folder names, capitalization and field values.", "Проверьте имена папок, их регистр и значения полей."));
            throw new Error(tr("The indexer is unavailable. Check the service and its separate admin token.", "Индексатор недоступен. Проверьте службу и отдельный ключ админки."));
        }
        const data = await res.json();
        if (data.status === "error") throw new Error(tr("Sign in to the console again.", "Войдите в консоль заново."));
        if (resource === "mcp" && !input) {
            data.port = Number(res.headers.get("X-MCP-Port"));
            data.cache = res.headers.get("X-MCP-Previews") === "true";
        }
        return data;
    }
    async function run(action) {
        if (busy || abort.signal.aborted) return;
        busy = true;
        page.setAttribute("aria-busy", "true");
        status.textContent = "";
        status.classList.remove("error");
        try {
            status.textContent = await action() || "";
        } catch (err) {
            status.classList.add("error");
            status.textContent = err.message || tr("The request could not be completed.", "Не удалось завершить запрос.");
        } finally {
            busy = false;
            page.removeAttribute("aria-busy");
        }
    }
    const analysis = get("[data-smart]");
    const people = get("[data-people]");
    const boolKeys = [...smartModules.map(([key]) => key), "pause_busy", "manual_only", "paused"];
    let smartTimer, savedConfig;
    onDestroy(() => clearTimeout(smartTimer));
    function smartNotice(message, error = false) {
        const line = get("[data-smart-status]");
        line.classList.toggle("error", error);
        line.textContent = message;
    }
    function smartRun(action) {
        return run(async () => {
            smartNotice("");
            try {
                smartNotice(await action() || "");
            } catch (err) {
                smartNotice(err.message, true);
            }
        });
    }
    function readSmart() {
        const f = analysis.elements;
        return { ...Object.fromEntries(boolKeys.map(key => [key, f[key].checked])),
            ...(!f.high_resolution.disabled && {high_resolution:f.high_resolution.checked}),
            interval_ms:f.interval_ms.valueAsNumber, idle_minutes:f.idle_minutes.valueAsNumber };
    }
    function showOriginals({ config, ready, cache, inference, originals }) {
        const box = get("[data-originals]");
        box.disabled = box.hidden = !originals || (!config.high_resolution && !originals.waiting && !originals.total);
        if (box.hidden) return;
        const enabled = ["faces","description"].filter(key => config[key]);
        const available = inference && cache && config.high_resolution && enabled.length && enabled.every(key => ready[key]);
        get("[data-originals-counts]").textContent = [
            tr("Total ", "Всего ") + originals.total,
            tr("Awaiting frames ", "Ожидают кадра ") + originals.waiting,
            tr("Received ", "Получено кадров ") + originals.received,
            tr("Original unavailable ", "Нет кадра из оригинала ") + originals.fallback,
        ].join(" · ");
        get("[data-originals-hint]").textContent = config.paused ? tr("Resume analysis to read originals.", "Для чтения оригиналов возобновите анализ.") :
            !available ? tr("Enable larger frames and install the selected people or description models. Save settings first.", "Включите крупные кадры и установите выбранные модели лиц или поиска по описанию. Сохраните настройки.") : "";
        for (const button of box.querySelectorAll("[data-job]")) {
            button.disabled = button.dataset.job === "cancel_originals" ?
                !originals.waiting : Boolean(!available || config.paused || (button.dataset.job === "sample_originals" && originals.waiting));
        }
    }
    function hidePlaces() {
        get("#indexed-places").hidden = true;
        get("#indexed-places").replaceChildren();
        get("[data-load-places]").setAttribute("aria-expanded", "false");
        get("[data-load-places]").textContent = tr("Show places", "Показать места");
    }
    function showSmart(data, fill = false) {
        const { config, ready, installing } = data;
        if (!config || !ready || boolKeys.some(key => typeof config[key] !== "boolean") ||
            !Number.isInteger(config.interval_ms) || !Number.isInteger(config.idle_minutes)) {
            throw new Error(tr("Check the indexer version.", "Проверьте версию индексатора."));
        }
        const f = analysis.elements;
        f.high_resolution.disabled = typeof config.high_resolution !== "boolean";
        get("[data-frame-option]").hidden = f.high_resolution.disabled || !data.inference;
        if (fill) {
            f.high_resolution.checked = config.high_resolution === true;
            for (const key of boolKeys) f[key].checked = config[key];
            for (const key of ["interval_ms","idle_minutes"]) f[key].value = config[key];
            savedConfig = JSON.stringify(readSmart());
        }
        get("[data-smart] fieldset").disabled = get("[data-tasks]").disabled = false;
        get("[data-queue]").textContent = [
            config.paused && tr("Paused", "Пауза"),
            tr("Processed ", "Обработано ") + data.processed,
            tr("Queued ", "В очереди ") + data.pending,
            tr("Missing ", "Без копии ") + data.missing,
            tr("Errors ", "Ошибок ") + data.failed,
        ].filter(Boolean).join(" · ");
        const missing = smartModules.filter(([key]) => config[key] && ready[key] === false).map(([, , model]) => model);
        get("[data-awaiting]").textContent = missing.length ? tr("Awaiting download — ", "Ожидают загрузки — ") + missing.join(", ") : "";
        get("[data-load-places]").hidden = !(config.exif && config.places);
        if (fill || !config.exif || !config.places) hidePlaces();
        get("[data-cache-warning]").hidden = data.cache !== false;
        get("[data-inference-warning]").hidden = data.inference !== false;
        get("[data-smart-error]").textContent = data.error || "";
        get('[data-job="retry"]').disabled = !(data.failed || data.missing || data.originals?.fallback);
        for (const button of page.querySelectorAll('[data-job="sample"],[data-job="backfill"]')) {
            button.disabled = config.high_resolution && !config.similar;
        }
        showOriginals(data);
        for (const button of analysis.querySelectorAll("[data-install]")) {
            const key = button.dataset.install;
            button.textContent = installing === key ? tr("Downloading…", "Загрузка…") :
                ready[key] ? tr("Installed", "Установлено") : tr("Download", "Скачать");
            const unsupported = key !== "places" && data.inference === false;
            button.hidden = unsupported;
            button.disabled = Boolean(unsupported || installing || ready[key]);
            f[key].disabled = unsupported && !config[key];
        }
        clearTimeout(smartTimer);
        if (installing && !abort.signal.aborted) smartTimer = setTimeout(async function checkInstall() {
            if (busy || document.hidden) {
                smartTimer = setTimeout(checkInstall, 5000);
                return;
            }
            try {
                const result = await api("smart");
                if (!busy) showSmart(result);
            } catch {
                if (!abort.signal.aborted) smartNotice(tr("Refresh status to check the download.", "Обновите состояние для проверки загрузки."), true);
            }
        }, 5000);
    }
    async function refreshAnalysis() {
        try {
            showSmart(await api("smart"), true);
            smartNotice("");
        } catch (err) {
            // A previous indexer version must not block library maintenance.
            get("[data-smart] fieldset").disabled = get("[data-tasks]").disabled = get("[data-originals]").disabled = true;
            get("[data-queue]").textContent = tr("Unavailable", "Недоступно");
            hidePlaces();
            get("[data-load-places]").hidden = true;
            smartNotice(err.message, true);
        }
    }
    function bindAnalysis() {
        const f = analysis.elements;
        f.places.onchange = () => { if (f.places.checked) f.exif.checked = true; };
        f.exif.onchange = () => { if (!f.exif.checked) f.places.checked = false; };
        analysis.onsubmit = e => {
            e.preventDefault();
            smartRun(async () => {
                showSmart(await api("smart", {config:readSmart()}), true);
                return tr("Settings saved.", "Настройки сохранены.");
            });
        };
        for (const button of analysis.querySelectorAll("[data-install]")) button.onclick = () => smartRun(async () => {
            const module = button.dataset.install;
            if (!confirm(module === "faces" ? tr("Download Buffalo L for non-commercial research or under a separate license?", "Скачать Buffalo L для некоммерческого исследования или по отдельной лицензии?") : tr("Download the selected component on the server?", "Скачать выбранный компонент на сервер?"))) return;
            showSmart(await api("smart", {action:"install", module}));
        });
        for (const button of page.querySelectorAll("[data-job]")) button.onclick = () => smartRun(async () => {
            const action = button.dataset.job;
            if (action === "refresh") return showSmart(await api("smart"));
            if (action === "cancel_originals") {
                showSmart(await api("smart", {action}));
                return tr("Pending reads cancelled. Received frames will still be processed.", "Ожидающие чтения отменены. Обработка полученных кадров продолжится.");
            }
            if (JSON.stringify(readSmart()) !== savedConfig) throw new Error(tr("Save settings first.", "Сначала сохраните настройки."));
            if (action === "sample_originals" && !confirm(tr("Read up to 500 random unprocessed photos from the original files on disk? This can wake the drive.", "Прочитать с диска до 500 случайных необработанных фотографий? Это может разбудить HDD."))) return;
            if (action === "backfill_originals" && !confirm(tr("Read all remaining unprocessed originals from disk? This can keep the drive busy for a long time.", "Прочитать с диска все оставшиеся необработанные оригиналы? Это может надолго загрузить HDD."))) return;
            if (action === "backfill" && !confirm(tr("Queue all unprocessed cached thumbnails?", "Поставить в очередь все необработанные миниатюры из кэша?"))) return;
            showSmart(await api("smart", {action}));
            return tr("Request accepted.", "Задание принято.");
        });
        const p = people.elements;
        let groups = [];
        function fillGroups(select, term, preferred) {
            const merge = select === p.destination;
            const word = term.toLowerCase().trim().replace(/^#/, "");
            const matches = [];
            let selected;
            for (const group of groups) {
                const id = String(group.id);
                if (merge && p.person.value === id) continue;
                if (id === preferred || id === word) selected = group;
                else if (matches.length < 100 && (id.startsWith(word) || group.name?.toLowerCase().includes(word))) matches.push(group);
                if (matches.length === 100 && (selected || (!preferred && !/^\d+$/.test(word)))) break;
            }
            if (selected) {
                matches.unshift(selected);
                if (matches.length > 100) matches.pop();
            }
            select.replaceChildren();
            if (merge || !matches.length) select.append(new Option(tr("Choose a group", "Выберите группу"), ""));
            for (const {id,name,count} of matches) {
                const option = new Option(["#" + id, name, tr("Photos ", "Фото ") + count].filter(Boolean).join(" · "), String(id));
                option.dataset.name = name || "";
                select.append(option);
            }
        }
        const updateAction = () => {
            const action = p.operation.value;
            for (const [field, op] of [[p.label,"rename"],[p.destination,"merge"],[p.photo,"split"]]) {
                field.disabled = field.parentElement.hidden = action !== op;
            }
            p.toGroup.disabled = p.toGroup.parentElement.hidden = action !== "merge" || groups.length <= 100;
        };
        const updatePerson = () => {
            const link = get("[data-view-person]");
            link.hidden = !p.person.value;
            link.href = toHref("/library") + "#person=" + encodeURIComponent(p.person.value);
            p.label.value = p.person.selectedOptions[0]?.dataset.name || "";
            p.photo.value = p.toGroup.value = "";
            fillGroups(p.destination, "");
            updateAction();
        };
        function showGroups(data, preferred) {
            people.hidden = true;
            groups = (data.people || []).filter(({id}) => Number.isSafeInteger(id) && id > 0);
            if (!groups.length) return tr("No groups yet.", "Групп пока нет.");
            get("[data-truncated]").hidden = !data.truncated;
            p.findGroup.parentElement.hidden = groups.length <= 100;
            p.findGroup.value = "";
            fillGroups(p.person, "", preferred);
            p.operation.value = "rename";
            updatePerson();
            people.hidden = false;
        }
        p.findGroup.oninput = () => {
            fillGroups(p.person, p.findGroup.value);
            updatePerson();
        };
        p.toGroup.oninput = () => fillGroups(p.destination, p.toGroup.value);
        p.person.onchange = updatePerson;
        p.operation.onchange = updateAction;
        get("[data-load-people]").onclick = () => smartRun(async () => showGroups(await api("people"), p.person.value));
        const places = get("#indexed-places"), togglePlaces = get("[data-load-places]");
        togglePlaces.onclick = () => smartRun(async () => {
            if (!places.hidden) return hidePlaces();
            const data = await api("places");
            const list = document.createDocumentFragment();
            for (const {city, country, count} of data.places || []) {
                if (!city || !Number.isSafeInteger(count) || count < 1) continue;
                const link = document.createElement("a");
                link.href = toHref("/library") + "#place=" + encodeURIComponent(city);
                link.target = "_blank";
                link.rel = "noopener noreferrer";
                link.textContent = [city, country].filter(Boolean).join(", ") + " · " + count.toLocaleString();
                list.append(link);
            }
            if (!list.childElementCount) return tr("No indexed towns yet.", "В индексе пока нет городов.");
            if (data.truncated) {
                const hint = document.createElement("small");
                hint.textContent = tr("Only some places are listed.", "Показана часть городов.");
                list.append(hint);
            }
            places.replaceChildren(list);
            places.hidden = false;
            togglePlaces.textContent = tr("Hide places", "Скрыть места");
            togglePlaces.setAttribute("aria-expanded", "true");
        });
        people.onsubmit = e => {
            e.preventDefault();
            smartRun(async () => {
                const action = p.operation.value, id = Number(p.person.value);
                const input = {action, id};
                if (action === "rename") input.name = p.label.value.trim();
                if (action === "merge") input.target = Number(p.destination.value);
                if (action === "split") input.path = p.photo.value.replaceAll("\\", "/");
                if (action !== "rename" && !confirm(p.operation.selectedOptions[0].textContent + " · #" + id + (input.target ? " → #" + input.target : "") + "?")) return;
                showGroups(await api("people", input), String(input.target || id));
                return tr("Group updated.", "Группа обновлена.");
            });
        };
    }
    function showIndex(data, fill = true) {
        const mode = data.watch_active ? tr("Watching Windows events", "События Windows подключены") :
            data.watch ? tr("Waiting for Windows notifications", "Ожидание подключения к Windows") : tr("Manual mode", "Ручной режим");
        const work = data.rebuild_pending ? tr("Rebuild requested", "Пересборка") : data.resync_pending ? tr("Check pending", "Ожидает сверки") :
            data.running ? tr("Processing", "Идёт обработка") : tr("No scheduled scans", "Без плановых обходов");
        get("[data-state]").textContent = mode + " · " + work;
        if (fill) {
            last = data;
            fields.folders.value = data.folders.join("\n");
            fields.cache.value = data.cache_gib;
        }
        box.disabled = false;
        const pending = data.running || data.resync_pending;
        get("[data-maintenance]").disabled = pending;
        clearTimeout(checkTimer);
        // Poll only while the console is open and a job is in flight.
        if (pending && !abort.signal.aborted) checkTimer = setTimeout(async function check() {
            if (document.hidden || busy) {
                checkTimer = setTimeout(check, 8000);
                return;
            }
            try {
                const result = await api("settings");
                if (!busy) showIndex(result, false);
            } catch {
                if (!abort.signal.aborted) get("[data-state]").textContent = tr("Refresh the status manually", "Обновите состояние вручную");
            }
        }, 8000);
    }
    function showClients(data) {
        get("[data-state]").textContent = data.port ? "http://127.0.0.1:" + data.port + "/mcp" : tr("MCP is disabled. Set --mcp-port to enable it.", "MCP выключен. Для запуска нужен --mcp-port.");
        if (!last) fields.previews.checked = false;
        fields.previews.disabled = !data.cache;
        if (!data.cache) fields.previews.checked = false;
        get("[data-previews]").textContent = data.cache ? tr("Only cached JPEGs are available. A missing thumbnail never triggers a read of the original.", "Только готовые JPEG из кэша. Промах не запускает чтение оригинала.") :
            tr("Set --mcp-cache to enable thumbnails.", "Доступны после подключения --mcp-cache.");
        last = data;
        box.disabled = !data.port;
        const list = get("[data-clients]");
        list.replaceChildren();
        if (!data.clients.length) list.textContent = tr("No tokens issued yet.", "Пока нет выданных токенов.");
        for (const client of data.clients) {
            const row = createElement(`<div class="operation"><div><strong></strong><small></small></div><button class="light">${tr("Revoke", "Отозвать")}</button></div>`);
            row.querySelector("strong").textContent = client.name + " · " + client.folder;
            const caps = [tr("index", "индекс"), client.previews && tr("thumbnails", "миниатюры"), client.originals && tr("originals", "оригиналы"),
                ...smartPermissions.map(([key, title]) => client[key] && title)].filter(Boolean);
            const until = new Date(client.expires * 1000);
            row.querySelector("small").textContent = caps.join(", ") + (until <= new Date() ? tr(" · expired ", " · истёк ") : tr(" · expires ", " · до ")) + until.toLocaleString(ru ? "ru-RU" : "en");
            row.querySelector("button").onclick = () => run(async () => {
                if (!confirm(tr("Revoke access for ", "Отозвать доступ для ") + client.name + "?")) return;
                await api("mcp", { action: "revoke", name: client.name });
                hideSecret();
                await refresh();
                return tr("Access revoked.", "Доступ отозван.");
            });
            list.append(row);
        }
    }
    async function refresh() {
        if (mcp) showClients(await api("mcp"));
        else {
            showIndex(await api("settings"));
            await refreshAnalysis();
        }
    }
    get("[data-refresh]").onclick = () => run(refresh);
    if (mcp) {
        get("[data-close]").onclick = hideSecret;
        get("[data-copy]").onclick = async () => {
            try {
                await navigator.clipboard.writeText(secret.value);
                get("[data-copy]").textContent = tr("Copied", "Скопировано");
            } catch {
                secret.select();
                status.textContent = tr("Copy the selected token manually.", "Скопируйте выделенный токен вручную.");
            }
        };
        form.onsubmit = e => {
            e.preventDefault();
            run(async () => {
                const folder = fields.folder.value.trim().replaceAll("\\", "/");
                const originals = fields.originals.checked;
                const rights = smartPermissions.filter(([key]) => fields[key].checked);
                if ((folder === "." || originals || rights.length) && !confirm(tr("Grant access to ", "Выдать доступ к ") +
                    (folder === "." ? tr("the entire library", "всей библиотеке") : folder) + (originals ? tr(", including original files on disk?", ", включая оригиналы на диске?") : "?") +
                    rights.map(([, title]) => "\n" + title).join(""))) return;
                const result = await api("mcp", { action: "issue", name: fields.client.value.trim(), folder,
                    ...Object.fromEntries(rights.map(([key]) => [key,true])),
                    previews: fields.previews.checked, originals, ttl_hours: fields.days.valueAsNumber * 24 });
                if (!page.isConnected || !result.token) return;
                hideSecret();
                secret.value = result.token;
                get("[data-secret]").hidden = false;
                secret.focus();
                secret.select();
                form.reset();
                fields.previews.checked = false;
                fields.originals.checked = false;
                await refresh();
            });
        };
    } else {
        form.onsubmit = e => {
            e.preventDefault();
            run(async () => {
                const folders = fields.folders.value.split("\n").map(s => s.trim().replaceAll("\\", "/")).filter(Boolean);
                const cache_gib = fields.cache.valueAsNumber;
                if (!folders.length) throw new Error(tr("Enter folders or a single dot for the entire library.", "Укажите папки или точку для всей библиотеки."));
                const changed = JSON.stringify(folders) !== JSON.stringify(last.folders);
                if ((changed || cache_gib < last.cache_gib) && !confirm(tr("Apply settings? Excluded paths will disappear from the index.", "Применить настройки? Исключённые пути исчезнут из индекса."))) return;
                showIndex(await api("settings", { folders, cache_gib }));
                return tr("Settings saved.", "Настройки сохранены.");
            });
        };
        const actions = {
            reconcile: tr("Check the selected folders against the index?", "Сверить выбранные папки с индексом?"),
            rebuild: tr("Read potential duplicates from disk and recalculate their hashes?", "Пересчитать хеши кандидатов в дубликаты с чтением данных на диске?"),
        };
        for (const button of page.querySelectorAll("[data-op]")) button.onclick = () => run(async () => {
            const op = button.dataset.op;
            if (!confirm(actions[op])) return;
            const result = await api(op, op === "reconcile" ? {} : { confirm: true });
            showIndex(result, false);
            return tr("Request accepted. Select Refresh to check progress.", "Задание принято. Для проверки состояния нажмите «Обновить».");
        });
    }
    if (analysis) bindAnalysis();
    await run(refresh);
});
