// SPDX-License-Identifier: AGPL-3.0-only
import { createElement, onDestroy } from "../../lib/skeleton/index.js";
import { fromHref, toHref } from "../../lib/skeleton/router.js";
import { CSS } from "../../helpers/loader.js";
import AdminHOC from "./decorator.js";
import transition from "./animate.js";

const ru = [navigator.language, document.documentElement.lang].some(lang => /^ru(?:[-_]|$)/i.test(lang));
const tr = (en, russian) => ru ? russian : en;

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
            const caps = [tr("index", "индекс"), client.previews && tr("thumbnails", "миниатюры"), client.originals && tr("originals", "оригиналы")].filter(Boolean);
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
        else showIndex(await api("settings"));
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
                if ((folder === "." || originals) && !confirm(tr("Grant access to ", "Выдать доступ к ") +
                    (folder === "." ? tr("the entire library", "всей библиотеке") : folder) + (originals ? tr(", including original files on disk?", ", включая оригиналы на диске?") : "?"))) return;
                const result = await api("mcp", { action: "issue", name: fields.client.value.trim(), folder,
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
    await run(refresh);
});
