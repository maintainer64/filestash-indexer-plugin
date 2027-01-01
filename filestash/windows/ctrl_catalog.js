// Filestash administrator console. AGPL-3.0.
import { createElement, onDestroy } from "../../lib/skeleton/index.js";
import { fromHref, toHref } from "../../lib/skeleton/router.js";
import { CSS } from "../../helpers/loader.js";
import AdminHOC from "./decorator.js";
import transition from "./animate.js";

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
            const caps = ["индекс", client.previews && "миниатюры", client.originals && "оригиналы"].filter(Boolean);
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
        else showIndex(await api("settings"));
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
                if ((folder === "." || originals) && !confirm("Выдать доступ к " +
                    (folder === "." ? "всей библиотеке" : folder) + (originals ? ", включая оригиналы на HDD?" : "?"))) return;
                const result = await api("mcp", { action: "issue", name: fields.client.value.trim(), folder,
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
    await run(refresh);
});
