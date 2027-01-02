// Filestash administrator console. AGPL-3.0.
import { createElement, onDestroy } from "../../lib/skeleton/index.js";
import { fromHref, toHref } from "../../lib/skeleton/router.js";
import { CSS } from "../../helpers/loader.js";
import AdminHOC from "./decorator.js";
import transition from "./animate.js";

const smartModules = [
    ["exif", "Дата съёмки и камера", "EXIF"],
    ["places", "GPS и ближайший город", "GeoNames"],
    ["similar", "Похожие фотографии", "pHash"],
    ["faces", "Группировка лиц", "Buffalo L · 191 MB"],
    ["description", "Поиск по описанию", "SigLIP 2 Base · 382 MB"],
];
const smartPermissions = [
    ["faces", "Люди и группы лиц"],
    ["locations", "EXIF, места и точные GPS-координаты"],
    ["semantic", "Поиск по описанию и похожие фотографии"],
];
const checkbox = (key, title) => `<label class="permission"><span class="component_checkbox"><input name="${key}" type="checkbox" autocomplete="off"><span></span></span>${title}</label>`;
const smartForm = `
    <details data-analysis>
        <summary>Анализ фотографий <small data-queue></small></summary>
        <small role="status" data-smart-status></small>
        <form autocomplete="off" data-smart>
            <fieldset disabled>
                <legend>Локальный анализ</legend>
                <small>По умолчанию модели используют миниатюры из кэша. Filestash для Windows получает EXIF при создании миниатюр.</small>
                <small>Люди и координаты видны пользователям с доступом к фотографиям.</small>
                <small>Модели скачиваются отдельно. Вместе с первой устанавливается ONNX Runtime.</small>
                <small>Введите описание в общей строке поиска. Выбор человека в сведениях о снимке покажет фотографии с ним.</small>
                <small>Веса Buffalo L предназначены только для некоммерческих исследований или использования по отдельной лицензии. <a href="https://github.com/deepinsight/insightface/blob/master/model_zoo/README.md" target="_blank" rel="noopener noreferrer">InsightFace</a></small>
                <small hidden data-cache-warning>Для анализа миниатюр запустите индексатор с <code>--smart-cache</code> или <code>--mcp-cache</code>.</small>
                <small hidden data-inference-warning>Для группировки лиц и поиска по описанию нужен индексатор Windows x64.</small>
                ${smartModules.map(([key, title, model]) => `
                    <div class="operation">
                        <div>${checkbox(key, title)}<small>${model}</small></div>
                        ${["exif","similar"].includes(key) ? "" : `<button class="light" type="button" data-install="${key}"></button>`}
                    </div>`).join("")}
                <small>Ближайшие города по данным <a href="https://www.geonames.org/" target="_blank" rel="noopener noreferrer">GeoNames</a> (<a href="https://creativecommons.org/licenses/by/4.0/" target="_blank" rel="noopener noreferrer">CC BY 4.0</a>)</small>
                <div class="fields">
                    <label>Интервал, мс
                        <input name="interval_ms" type="number" class="component_input" min="250" max="60000" required>
                    </label>
                    <label>Выгрузить при простое, мин
                        <input name="idle_minutes" type="number" class="component_input" min="1" max="60" required>
                    </label>
                </div>
                <small>Один поток CPU</small>
                ${checkbox("pause_busy", "Пауза при нагрузке")}
                ${checkbox("manual_only", "Добавлять фото в очередь только вручную")}
                ${checkbox("paused", "Приостановить анализ и чтение архива")}
                <div class="operation" data-frame-option hidden>
                    <div>
                        ${checkbox("high_resolution", "Использовать крупные кадры для лиц и поиска по описанию")}
                        <small>Filestash для Windows читает оригинал нового или изменённого снимка и готовит кадр до 1600 пикселей даже при наличии миниатюры. В ручном режиме автоматический анализ выключен. Чтение архива запускается отдельно.</small>
                    </div>
                </div>
                <button class="emphasis" type="submit">Сохранить</button>
            </fieldset>
        </form>
        <fieldset data-tasks disabled>
            <legend>Очередь</legend>
            <small data-smart-error></small>
            <small data-awaiting></small>
            <small>В режиме крупных кадров обработка кэша доступна только для pHash. Повтор ошибок может снова прочитать оригиналы.</small>
            <button class="light" data-job="sample">Проба на 500 фото</button>
            <button class="light" data-job="backfill">Обработать кэш</button>
            <button class="light" data-job="retry">Повторить пропуски и ошибки</button>
            <button class="light" data-job="refresh">Обновить состояние</button>
        </fieldset>
        <fieldset data-originals hidden disabled>
            <legend>Оригиналы из архива</legend>
            <small>Эти действия читают необработанные фотографии с диска даже в ручном режиме. Полученные кадры попадают в очередь анализа выше. При ошибке оригинала анализ можно повторить. Для лиц и описаний миниатюры с SSD в этом режиме не используются.</small>
            <small data-originals-counts aria-live="polite"></small>
            <small data-originals-hint></small>
            <button class="light" data-job="sample_originals">Проба до 500 оригиналов</button>
            <button class="light" data-job="backfill_originals">Прочитать оставшиеся оригиналы</button>
            <button class="light" data-job="cancel_originals">Отменить ожидающие чтения</button>
        </fieldset>
        <fieldset>
            <legend>Люди и места</legend>
            <small>Перед изменениями проверьте снимки нужной группы в ленте.</small>
            <button data-load-people class="light">Показать группы</button>
            <button data-load-places class="light" hidden aria-expanded="false" aria-controls="indexed-places">Показать места</button>
            <div id="indexed-places" hidden></div>
            <form data-people autocomplete="off" hidden>
                <small data-truncated hidden>Здесь показаны только подписанные и самые частые группы.</small>
                <label hidden>Найти группу по имени или номеру<input class="component_input" name="findGroup" maxlength="64"></label>
                <label>Группа<select name="person" class="component_input" required></select></label>
                <a data-view-person target="_blank" rel="noopener noreferrer">Показать в ленте</a>
                <label>Действие
                    <select name="operation" class="component_input">
                        <option value="rename">Дать имя</option>
                        <option value="merge">Объединить с другой группой</option>
                        <option value="split">Выделить фото в новую группу</option>
                        <option value="ignore">Скрыть группу</option>
                    </select>
                </label>
                <label>Имя<input class="component_input" name="label" maxlength="64" required></label>
                <label hidden>Найти целевую группу по имени или номеру<input class="component_input" name="toGroup" maxlength="64"></label>
                <label>Целевая группа<select name="destination" class="component_input" required></select></label>
                <label>Путь внутри библиотеки<input class="component_input" name="photo" maxlength="4096" placeholder="Photos/IMG_0001.jpg" required spellcheck="false"></label>
                <button type="submit" class="emphasis">Применить</button>
            </form>
        </fieldset>
    </details>`;

const indexForm = `
    <form autocomplete="off">
        <fieldset disabled>
            <legend>Библиотека</legend>
            <label>Папки внутри <code>Files</code>
                <textarea name="folders" class="component_textarea" rows="4" required spellcheck="false" placeholder="Фото/Поездки&#10;Документы"></textarea>
            </label>
            <small>По одной папке в строке, включая её вложенные папки. Точка означает всю библиотеку.</small>
            <label>Лимит кэша миниатюр в ГиБ
                <input name="cache" type="number" min="1" max="20" required class="component_input">
            </label>
            <small>От 1 до 20 ГиБ. При снижении лимита старые миниатюры могут быть вытеснены.</small>
            <small data-usage></small>
            <button class="emphasis">Сохранить</button>
        </fieldset>
    </form>
    ${smartForm}
    <fieldset data-maintenance disabled>
        <legend>Обслуживание</legend>
        <div class="operation">
            <div>Сверить папки<small>Проверить изменения, сохранив хеши неизменённых файлов.</small></div>
            <button class="light" data-op="reconcile">Сверить</button>
        </div>
        <div class="operation">
            <div>Пересобрать индекс<small>Заново проверить совпадения. Может надолго занять HDD. Токены и миниатюры сохранятся.</small></div>
            <button class="light" data-op="rebuild">Пересобрать</button>
        </div>
        <div class="operation">
            <div>Очистить миниатюры<small>Убрать готовые копии из кэша и сбросить очередь прогрева. Оригиналы останутся на месте.</small></div>
            <button class="light" data-op="cache">Очистить кэш</button>
        </div>
    </fieldset>`;

const mcpForm = `
    <form autocomplete="off">
        <fieldset disabled>
            <legend>Новый токен</legend>
            <div class="fields">
                <label>Имя клиента
                    <input name="client" class="component_input" required maxlength="64" pattern="[a-z0-9][a-z0-9_\\-]{0,63}" placeholder="mac" title="Строчные латинские буквы, цифры, дефис и подчёркивание">
                </label>
                <label>Срок в днях
                    <input name="days" type="number" min="1" max="365" value="30" class="component_input" required>
                </label>
            </div>
            <label>Папка внутри <code>Files</code>
                <input name="folder" class="component_input" placeholder="Фото/Поездки" required spellcheck="false">
            </label>
            <small>Точка открывает весь индекс, включая будущие папки. Укажите точный путь для ограничения доступа.</small>
            <label class="permission"><span class="component_checkbox"><input type="checkbox" checked disabled><span></span></span>Индекс и дубликаты</label>
            <label class="permission"><span class="component_checkbox"><input name="previews" type="checkbox"><span></span></span>Готовые миниатюры</label>
            <small data-previews></small>
            ${smartPermissions.map(([key, title]) => checkbox(key, title)).join("")}
            <label class="permission"><span class="component_checkbox"><input name="originals" type="checkbox" autocomplete="off"><span></span></span>Чтение оригиналов с HDD</label>
            <small>Позволяет скачать файл целиком. Все права MCP ограничены чтением.</small>
            <button class="emphasis">Выпустить токен</button>
        </fieldset>
    </form>
    <fieldset data-secret hidden>
        <legend>Сохраните токен сейчас</legend>
        <small>После закрытия его нельзя будет посмотреть повторно.</small>
        <input aria-label="Новый токен" class="component_input" readonly spellcheck="false" autocomplete="off">
        <button class="emphasis" data-copy>Скопировать</button>
        <button class="light" data-close>Скрыть</button>
    </fieldset>
    <fieldset><legend>Клиенты</legend><div data-clients></div></fieldset>`;

const immichForm = `
    <form autocomplete="off">
        <fieldset disabled>
            <legend>Доступ через Immich</legend>
            <label>Режим
                <select name="mode" class="component_input">
                    <option value="off">Выключено</option>
                    <option value="view">Только просмотр</option>
                    <option value="upload">Просмотр и загрузка</option>
                </select>
            </label>
            <small>После входа через Authelia все пользователи видят общую библиотеку фото и видео.</small>
            <small data-backup>Для ручной и автоматической загрузки Immich использует один адрес API. Чтобы отправлять только выбранные файлы, выключите автозагрузку на iPhone.</small>
            <label>Подпапка в <code>Files\\Immich</code>
                <input name="folder" class="component_input" spellcheck="false" placeholder="Необязательно" aria-describedby="immich-folder">
            </label>
            <small id="immich-folder">Одно имя до 48 символов. Оставьте пустым, чтобы создавать папки пользователей прямо в Immich.</small>
            <label>Группировка по дате съёмки
                <select name="layout" class="component_input">
                    <option value="quarter">По кварталам</option>
                    <option value="month">По месяцам</option>
                </select>
            </label>
            <small class="folder-example">Пример для сентября 2026 года<br><code data-example></code></small>
            <small>Изменения касаются новых загрузок. Существующие файлы останутся на месте.</small>
            <button class="emphasis">Сохранить</button>
        </fieldset>
    </form>`;

function validImmichFolder(name) {
    return [...name].length <= 48 && name === name.trim() &&
        !/^\.|\.$|[\\/:"<>|?*\p{Cc}\p{Cs}]/u.test(name) &&
        !/^(con|prn|aux|nul|com[1-9¹²³]|lpt[1-9¹²³]|conin\$|conout\$) *(\.|$)/i.test(name);
}

export default AdminHOC(async function(render) {
    const path = fromHref(location.pathname);
    const mcp = path === "/admin/mcp";
    const immich = path === "/admin/immich";
    const [title, content] = immich ? ["Immich", immichForm] : mcp ? ["MCP tokens", mcpForm] : ["Indexer", indexForm];
    const page = createElement(`
        <div class="catalog-admin formbuilder">
            <style>${await CSS(import.meta.url, "ctrl_catalog.css")}</style>
            <h2>${title}</h2>
            <div class="catalog-content">
                <div class="summary"><span data-state>Загрузка…</span><button data-refresh>Обновить</button></div>
                <div role="status" aria-live="polite"></div>
                ${content}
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
        get("[data-copy]").textContent = "Скопировать";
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
            if ([401,403].includes(res.status)) throw new Error("Откройте локальную консоль и войдите заново.");
            if (resource === "immich") {
                if (res.status === 409 && input) {
                    box.disabled = true;
                    await refresh();
                    throw new Error("Настройки уже изменены. Загружена актуальная версия. Проверьте её перед повторным сохранением.");
                }
                if ([400,422].includes(res.status)) throw new Error("Проверьте имя подпапки и режим загрузки.");
                throw new Error("Настройки Immich недоступны. Проверьте службу и нажмите «Обновить».");
            }
            if (resource === "people" && [400,409,422].includes(res.status))
                throw new Error("Проверьте группы и путь. Нельзя объединить людей с одного снимка. Для разделения нужно хотя бы два снимка.");
            if (res.status === 409) throw new Error(resource === "mcp" ? "Имя занято. Выберите другое." : "Операция уже выполняется.");
            if (res.status === 400) throw new Error("Проверьте имена папок, их регистр и значения полей.");
            if (res.status === 500 && resource === "cache") throw new Error("Очистка не завершилась. Часть миниатюр могла остаться.");
            throw new Error("Индексатор недоступен. Проверьте службу и отдельный ключ админки.");
        }
        const data = await res.json();
        if (data.status === "error") throw new Error("Войдите в консоль заново.");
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
            status.textContent = err.message || "Не удалось завершить запрос.";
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
            "Всего " + originals.total,
            "Ожидают кадра " + originals.waiting,
            "Получено кадров " + originals.received,
            "Нет кадра из оригинала " + originals.fallback,
        ].join(" · ");
        get("[data-originals-hint]").textContent = config.paused ? "Для чтения оригиналов возобновите анализ." :
            !available ? "Включите крупные кадры и установите выбранные модели лиц или поиска по описанию. Сохраните настройки." : "";
        for (const button of box.querySelectorAll("[data-job]")) {
            button.disabled = button.dataset.job === "cancel_originals" ?
                !originals.waiting : Boolean(!available || config.paused || (button.dataset.job === "sample_originals" && originals.waiting));
        }
    }
    function hidePlaces() {
        get("#indexed-places").hidden = true;
        get("#indexed-places").replaceChildren();
        get("[data-load-places]").setAttribute("aria-expanded", "false");
        get("[data-load-places]").textContent = "Показать места";
    }
    function showSmart(data, fill = false) {
        const { config, ready, installing } = data;
        if (!config || !ready || boolKeys.some(key => typeof config[key] !== "boolean") ||
            !Number.isInteger(config.interval_ms) || !Number.isInteger(config.idle_minutes)) {
            throw new Error("Проверьте версию индексатора.");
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
            config.paused && "Пауза",
            "Обработано " + data.processed,
            "В очереди " + data.pending,
            "Без копии " + data.missing,
            "Ошибок " + data.failed,
        ].filter(Boolean).join(" · ");
        const missing = smartModules.filter(([key]) => config[key] && ready[key] === false).map(([, , model]) => model);
        get("[data-awaiting]").textContent = missing.length ? "Ожидают загрузки — " + missing.join(", ") : "";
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
            button.textContent = installing === key ? "Загрузка…" :
                ready[key] ? "Установлено" : "Скачать";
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
                if (!abort.signal.aborted) smartNotice("Обновите состояние для проверки загрузки.", true);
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
            get("[data-queue]").textContent = "Недоступно";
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
                return "Настройки сохранены.";
            });
        };
        for (const button of analysis.querySelectorAll("[data-install]")) button.onclick = () => smartRun(async () => {
            const module = button.dataset.install;
            if (!confirm(module === "faces" ? "Скачать Buffalo L для некоммерческого исследования или по отдельной лицензии?" : "Скачать выбранный компонент на сервер?")) return;
            showSmart(await api("smart", {action:"install", module}));
        });
        for (const button of page.querySelectorAll("[data-job]")) button.onclick = () => smartRun(async () => {
            const action = button.dataset.job;
            if (action === "refresh") return showSmart(await api("smart"));
            if (action === "cancel_originals") {
                showSmart(await api("smart", {action}));
                return "Ожидающие чтения отменены. Обработка полученных кадров продолжится.";
            }
            if (JSON.stringify(readSmart()) !== savedConfig) throw new Error("Сначала сохраните настройки.");
            if (action === "sample_originals" && !confirm("Прочитать с диска до 500 случайных необработанных фотографий? Это может разбудить HDD.")) return;
            if (action === "backfill_originals" && !confirm("Прочитать с диска все оставшиеся необработанные оригиналы? Это может надолго загрузить HDD.")) return;
            if (action === "backfill" && !confirm("Поставить в очередь все необработанные миниатюры из кэша?")) return;
            showSmart(await api("smart", {action}));
            return "Задание принято.";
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
            if (merge || !matches.length) select.append(new Option("Выберите группу", ""));
            for (const {id,name,count} of matches) {
                const option = new Option(["#" + id, name, "Фото " + count].filter(Boolean).join(" · "), String(id));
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
            if (!groups.length) return "Групп пока нет.";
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
            if (!list.childElementCount) return "В индексе пока нет городов.";
            if (data.truncated) {
                const hint = document.createElement("small");
                hint.textContent = "Показана часть городов.";
                list.append(hint);
            }
            places.replaceChildren(list);
            places.hidden = false;
            togglePlaces.textContent = "Скрыть места";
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
                return "Группа обновлена.";
            });
        };
    }
    function showIndex(data, fill = true) {
        const mode = data.watch_active ? "События Windows подключены" :
            data.watch ? "Ожидание подключения к Windows" : "Ручной режим";
        const work = data.rebuild_pending ? "Пересборка" : data.resync_pending ? "Ожидает сверки" :
            data.running ? "Идёт обработка" : "Без плановых обходов";
        get("[data-state]").textContent = mode + " · " + work;
        const disk = data.storage;
        if (disk) {
            const size = n => (n / 1073741824).toLocaleString("ru-RU", { maximumFractionDigits: 2 }) + " ГиБ";
            get("[data-usage]").textContent = !disk.active ? "Кэш на SSD недоступен. Работает только память." :
                "Занято " + size(disk.used) + " · миниатюр " + disk.count.toLocaleString("ru-RU") +
                (disk.limit === data.cache_gib * 1073741824 ? "" : " · ожидается применение лимита");
        }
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
                if (!abort.signal.aborted) get("[data-state]").textContent = "Обновите состояние вручную";
            }
        }, 8000);
    }
    function showClients(data) {
        get("[data-state]").textContent = data.port ? "http://127.0.0.1:" + data.port + "/mcp" : "MCP выключен. Для запуска нужен --mcp-port.";
        if (!last) fields.previews.checked = data.cache;
        fields.previews.disabled = !data.cache;
        if (!data.cache) fields.previews.checked = false;
        get("[data-previews]").textContent = data.cache ? "Только готовые JPEG с SSD. Промах не запускает чтение оригинала." :
            "Доступны после подключения --mcp-cache.";
        last = data;
        box.disabled = !data.port;
        const list = get("[data-clients]");
        list.replaceChildren();
        if (!data.clients.length) list.textContent = "Пока нет выданных токенов.";
        for (const client of data.clients) {
            const row = createElement(`<div class="operation"><div><strong></strong><small></small></div><button class="light">Отозвать</button></div>`);
            row.querySelector("strong").textContent = client.name + " · " + client.folder;
            const caps = ["индекс", client.previews && "миниатюры", client.originals && "оригиналы",
                ...smartPermissions.map(([key, title]) => client[key] && title)].filter(Boolean);
            const until = new Date(client.expires * 1000);
            row.querySelector("small").textContent = caps.join(", ") + (until <= new Date() ? " · истёк " : " · до ") + until.toLocaleString("ru-RU");
            row.querySelector("button").onclick = () => run(async () => {
                if (!confirm("Отозвать доступ для " + client.name + "?")) return;
                await api("mcp", { action: "revoke", name: client.name });
                hideSecret();
                await refresh();
                return "Доступ отозван.";
            });
            list.append(row);
        }
    }
    function previewImmich() {
        const folder = fields.folder.value;
        const valid = validImmichFolder(folder);
        fields.folder.setCustomValidity(valid ? "" : "Введите одно допустимое имя папки Windows до 48 символов без пробелов по краям и точек в начале или конце.");
        get("[data-example]").textContent = valid ?
            ["Files", "Immich", folder, "user-1a2b3c4d", "2026", fields.layout.value === "month" ? "09" : "Q3"].filter(Boolean).join("\\") :
            "Проверьте имя подпапки.";
        get("[data-backup]").hidden = fields.mode.value !== "upload";
    }
    function showImmich(data) {
        const folder = typeof data.folder === "string" ? data.folder.slice("Immich/".length) : "";
        if (typeof data.enabled !== "boolean" || typeof data.uploads !== "boolean" ||
            !Number.isSafeInteger(data.revision) || !["quarter", "month"].includes(data.layout) ||
            data.folder !== (folder ? "Immich/" + folder : "Immich") || !validImmichFolder(folder)) {
            box.disabled = true;
            throw new Error("Получены некорректные настройки Immich. Обновите страницу.");
        }
        last = data;
        fields.mode.value = !data.enabled ? "off" : data.uploads ? "upload" : "view";
        fields.folder.value = folder;
        fields.layout.value = data.layout;
        get("[data-state]").textContent = fields.mode.selectedOptions[0].textContent;
        previewImmich();
        box.disabled = false;
    }
    async function refresh() {
        if (immich) showImmich(await api("immich"));
        else if (mcp) showClients(await api("mcp"));
        else {
            showIndex(await api("settings"));
            await refreshAnalysis();
        }
    }
    get("[data-refresh]").onclick = () => run(refresh);
    if (immich) {
        form.oninput = previewImmich;
        form.onsubmit = e => {
            e.preventDefault();
            run(async () => {
                previewImmich();
                if (!form.reportValidity()) return;
                const folder = fields.folder.value;
                const mode = fields.mode.value;
                showImmich(await api("immich", {
                    enabled: mode !== "off", uploads: mode === "upload",
                    folder: folder ? "Immich/" + folder : "Immich",
                    layout: fields.layout.value, revision: last.revision
                }));
                return "Настройки Immich сохранены.";
            });
        };
    } else if (mcp) {
        get("[data-close]").onclick = hideSecret;
        get("[data-copy]").onclick = async () => {
            try {
                await navigator.clipboard.writeText(secret.value);
                get("[data-copy]").textContent = "Скопировано";
            } catch {
                secret.select();
                status.textContent = "Скопируйте выделенный токен вручную.";
            }
        };
        form.onsubmit = e => {
            e.preventDefault();
            run(async () => {
                const folder = fields.folder.value.trim().replaceAll("\\", "/");
                const originals = fields.originals.checked;
                const rights = smartPermissions.filter(([key]) => fields[key].checked);
                if ((folder === "." || originals || rights.length) && !confirm("Выдать доступ к " +
                    (folder === "." ? "всей библиотеке" : folder) + (originals ? ", включая оригиналы на HDD?" : "?") +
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
                fields.previews.checked = last.cache;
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
                if (!folders.length) throw new Error("Укажите папки или точку для всей библиотеки.");
                const changed = JSON.stringify(folders) !== JSON.stringify(last.folders);
                if ((changed || cache_gib < last.cache_gib) && !confirm("Применить настройки? Исключённые пути исчезнут из индекса. Возможна очистка части миниатюр.")) return;
                showIndex(await api("settings", { folders, cache_gib }));
                return "Настройки сохранены.";
            });
        };
        const actions = {
            reconcile: "Сверить выбранные папки с индексом?",
            rebuild: "Пересчитать хеши кандидатов в дубликаты с чтением данных на HDD?",
            cache: "Очистить локальные миниатюры и остановить их текущую очередь? Новые копии появятся при просмотре или изменении файлов."
        };
        for (const button of page.querySelectorAll("[data-op]")) button.onclick = () => run(async () => {
            const op = button.dataset.op;
            if (!confirm(actions[op])) return;
            const result = await api(op, op === "reconcile" ? {} : { confirm: true });
            if (op === "cache") {
                get("[data-usage]").textContent = "";
                return "Миниатюр удалено " + result.removed + " · освобождено " + (result.freed / 1048576).toFixed(1) + " МиБ.";
            }
            showIndex(result, false);
            return "Задание принято. Для проверки состояния нажмите «Обновить».";
        });
    }
    if (analysis) bindAnalysis();
    await run(refresh);
});
