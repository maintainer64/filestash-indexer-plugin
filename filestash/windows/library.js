// Filestash library inside the Filestash file manager. AGPL-3.0.
import { createElement, onDestroy } from "../../lib/skeleton/index.js";
import { navigate, fromHref, toHref } from "../../lib/skeleton/router.js";
import { settingsGet, settingsSave } from "../../lib/store.js";
import { get as config } from "../../model/config.js";
import { loadCSS } from "../../helpers/loader.js";
import { currentPath } from "./helper.js";
import { livePhotos } from "./live_photo.js";
import { createThing } from "./thing.js";
import { createLink, gridSize } from "./ctrl_filesystem.js";
import { toolbarIcons } from "./ctrl_submenu.js";
import { setState } from "./state_config.js";

export const init = () => Promise.all([
    loadCSS(import.meta.url, "./library.css"),
    loadCSS(import.meta.url, "./live_photo.css"),
]);
const icons = toolbarIcons();
const icon = key => '<img class="component_icon" alt="" draggable="false" src="data:image/svg+xml;base64,' + icons[key] + '"/>';
const el = (tag, text) => {
    const node = document.createElement(tag);
    if (text !== undefined) node.textContent = text;
    return node;
};
const fmt = n => n.toLocaleString("ru-RU");
const dateFmt = new Intl.DateTimeFormat("ru-RU", { dateStyle: "short", timeStyle: "short" });
const monthFmt = new Intl.DateTimeFormat("ru-RU", { month: "long", year: "numeric" });
const units = ["Б", "КиБ", "МиБ", "ГиБ", "ТиБ"];
function size(n) {
    let i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    return n.toLocaleString("ru-RU", { maximumFractionDigits: 2 }) + " " + units[i];
}
const pathURL = p => p.split("/").map(encodeURIComponent).join("/");
const folderURL = p => toHref(p ? "/files/" + pathURL(p) + "/" : "/files/");
const kinds = { all: "Все", photo: "Фото", video: "Видео", document: "Документы", other: "Прочее" };
// URL fragments keep both inclusive calendar dates as the user picked them.
// The catalog expects an exclusive upper bound. Step by one calendar day
// before resolving local midnight, including on 23/25-hour days.
function dateBounds({from, until, time_field}) {
    if (!from && !until) return {};
    const boundary = (day, next) => {
        if (next) {
            const date = new Date(day + "T00:00:00Z");
            date.setUTCDate(date.getUTCDate() + 1);
            day = date.toISOString().slice(0, 10);
        }
        return time_field === "filename" ? day : new Date(day + "T00:00:00").toISOString();
    };
    const result = { time_field };
    if (from) result.from = boundary(from, false);
    if (until) result.until = boundary(until, true);
    return result;
}

async function api(params, signal) {
    const res = await fetch(toHref("/api/files/library?") + new URLSearchParams(params), {
        headers: { "X-Requested-With": "XmlHttpRequest" },
        credentials: "same-origin", cache: "no-store", signal
    });
    if (!res.ok) throw new Error(String(res.status));
    const data = await res.json();
    if (data?.status === "error") throw new Error("401");
    return data;
}

const params = () => new URLSearchParams(location.hash.slice(1));
const cleanFolder = path => (path || "").split("/").filter(s => s && s !== "." && s !== "..").join("/");
const toLibrary = (folder, copies) => {
    const q = new URLSearchParams();
    if (copies) q.set("mode", "duplicates");
    if (folder) q.set("folder", folder);
    return toHref("/library") + (q.size ? "#" + q : "");
};

export function describeLibrary() {
    if (fromHref(location.pathname) !== "/library") return null;
    const copies = params().get("mode") === "duplicates";
    const folder = cleanFolder(params().get("folder"));
    const directory = !copies && folder ? "/" + folder + "/" : "/";
    return { directory, breadcrumb: directory + (copies ? "Дубликаты" : "Лента файлов") };
}

export function addShortcuts(page) {
    if (new URLSearchParams(location.search).has("share")) return;
    const menu = page.querySelector(".component_submenu");
    const folder = cleanFolder(currentPath());
    const links = createElement(`
        <div class="action left library-shortcuts no-select">
            <button data-feed>Лента</button>
            <button data-copies>Дубликаты</button>
        </div>
    `);
    const feed = links.querySelector("[data-feed]");
    feed.title = folder ? "Лента этой папки" : "Лента файлов";
    feed.onclick = () => navigate(toLibrary(folder, false));
    links.querySelector("[data-copies]").onclick = () => navigate(toLibrary(folder, true));
    menu.querySelector(".action.right").before(links);
}

function shell(copies) {
    return createElement(`
    <div class="component_page_filespage scroll-y library">
        <div is="component_submenu">
            <div class="component_submenu container" role="toolbar">
                <div class="action left no-select">
                    <button data-files>Файлы</button>
                    <button data-feed aria-pressed="${!copies}">Лента</button>
                    <button data-copies aria-pressed="${copies}">Дубликаты</button>
                </div>
                <div class="action right no-select">
                    <button data-search ${copies ? "hidden" : ""} title="Поиск" aria-label="Поиск">${icon("MAGNIFYING_GLASS")}</button>
                    <button data-layout title="Вид" aria-label="Вид"></button>
                    <button data-sort-button ${copies ? "hidden" : ""} title="Сортировка" aria-label="Сортировка" aria-expanded="false">${icon("SORT")}</button>
                    <div class="component_dropdown view sort">
                        <div class="dropdown_container"><ul data-sort-list></ul></div>
                    </div>
                </div>
            </div>
            <div class="component_submenu container filters" ${copies ? "hidden" : ""}>
                <div class="action left" data-kinds></div>
                <div class="action right">
                    <button data-photos aria-expanded="false" aria-controls="photo-filters" hidden>На снимке</button>
                    <button data-period aria-expanded="false" aria-controls="library-dates">Период</button>
                    <button data-direction></button>
                    <button data-deep title="Включая подпапки">С подпапками</button>
                </div>
            </div>
            <form id="photo-filters" class="component_submenu container dates" data-photo-filters hidden autocomplete="off">
                <label>Сюжет или метка
                    <input name="smart" type="text" maxlength="120" placeholder="пляж">
                </label>
                <label>Город или страна
                    <input name="place" type="text" maxlength="64" placeholder="Стамбул">
                </label>
                <label>Имя или номер
                    <input name="person" type="text" maxlength="64" placeholder="#12">
                </label>
                <div class="action right">
                    <button type="submit">Применить</button>
                    <button type="button" data-clear-photos>Сбросить</button>
                </div>
                <small>Нажмите на имя, место или метку в сведениях под снимком для поиска по всей ленте.</small>
                <small>Ближайшие города по данным <a target="_blank" rel="noopener noreferrer" href="https://www.geonames.org/">GeoNames</a> (<a target="_blank" rel="noopener noreferrer" href="https://creativecommons.org/licenses/by/4.0/">CC BY 4.0</a>)</small>
            </form>
            <form id="library-dates" class="component_submenu container dates" data-dates hidden>
                <select data-time-field name="time_field" aria-label="По какой дате отбирать файлы">
                    <option value="created">Дата создания</option>
                    <option value="modified">Дата изменения</option>
                    <option value="filename" title="Имена, начинающиеся с ГГГГ-ММ-ДД">Дата в имени</option>
                </select>
                <label>С <input data-from name="start" type="date" min="0001-01-01" max="9999-12-30"></label>
                <label>По <input data-until name="until" type="date" min="0001-01-01" max="9999-12-30" aria-label="По дату включительно"></label>
                <div class="action right">
                    <button type="submit">Применить</button>
                    <button type="button" data-clear-period>Без дат</button>
                </div>
                <small data-date-hint></small>
            </form>
            <div class="component_submenu container summary">
                <div class="action left">
                    <button data-all hidden>Все папки</button>
                    <span data-period-label hidden></span>
                    <div data-photo-labels></div>
                    <span data-report aria-live="polite"></span>
                </div>
                <div class="action right">
                    <button data-clear-filters hidden>Сбросить фильтры</button>
                    <button data-refresh>Обновить</button>
                </div>
            </div>
            <div class="component_submenu container selection" data-selection hidden>
                <span data-estimate aria-live="polite"></span>
                <div class="action right">
                    <button data-reset>Снять выделение</button>
                    <button data-cleanup hidden aria-haspopup="dialog">Удалить отмеченные…</button>
                </div>
            </div>
            <div class="component_submenu container selection" data-cleanup-panel hidden>
                <span data-cleanup-status role="status"></span>
                <div class="action right"><button data-cancel hidden>Остановить</button></div>
                <progress data-progress aria-label="Обработано файлов" hidden></progress>
                <span data-cleanup-error role="alert" hidden></span>
            </div>
        </div>
        <div is="component_filesystem">
            <div class="component_filesystem container">
                <details data-skipped hidden>
                    <summary>Пропущенные файлы</summary>
                    <ol class="cleanup-paths"></ol>
                </details>
                <p data-caption hidden></p>
                <div data-items></div>
                <div data-message role="status"></div>
            </div>
        </div>
        <dialog data-confirm-dialog aria-labelledby="cleanup-title" aria-describedby="cleanup-warning">
            <h2 id="cleanup-title">Удалить отмеченные копии?</h2>
            <p id="cleanup-warning">Файлы будут удалены навсегда, без корзины. Отменить удаление нельзя.</p>
            <strong data-confirm-total></strong>
            <ol data-confirm-paths class="cleanup-paths" tabindex="0" aria-label="Пути от корня файлов"></ol>
            <div class="cleanup-actions">
                <button data-dismiss autofocus>Отмена</button>
                <button data-confirm>Удалить навсегда</button>
            </div>
        </dialog>
    </div>`);
}

// Paths are relative to one Windows root. Highlight the first directory at
// which the members of a group diverge, even if the last several names match.
function divergence(paths) {
    const split = paths.map(p => p.split("/"));
    return split[0].findIndex((part, i) => split.some(row => row[i] !== part));
}
function entry(path, bytes, date, view, differing = null) {
    const copies = differing !== null;
    const parts = path.split("/");
    const name = parts.pop();
    const file = { type: "file", name, path: "/" + path, size: bytes, time: date };
    const item = el("div");
    item.className = copies ? "library-entry copy" : "library-entry";
    const list = el("div");
    list.className = "list";
    list.dataset.type = view;
    const thing = createThing({ ...file, ...createLink(file, "/"), view, readOnly: true });
    thing.title = name + " · " + size(bytes) + (date ? " · " + dateFmt.format(date) : "");
    list.append(thing);
    const up = el("a");
    up.className = "library-path";
    up.setAttribute("data-link", "");
    up.href = folderURL(parts.join("/"));
    up.title = "Открыть папку " + (parts.length ? "/" + parts.join("/") : "/");
    if (copies) {
        up.append("Files\\");
        parts.forEach((part, i) => {
            up.append(i === differing ? el("strong", part) : document.createTextNode(part), "\\");
        });
        const filename = el("a", name);
        filename.href = thing.href;
        filename.target = thing.target;
        filename.rel = thing.rel;
        if (differing === parts.length) filename.className = "different";
        const full = el("div");
        full.className = "library-full-path";
        full.append(up, filename);
        const label = createElement('<label class="component_checkbox"><input type="checkbox"><span class="indicator"></span></label>');
        const box = label.querySelector("input");
        box.dataset.path = path;
        box.setAttribute("aria-label", "Отметить " + path);
        item.append(label, list, full);
    } else {
        up.textContent = parts.length ? "/" + parts.join("/") + "/" : "Корневая папка";
        item.append(list, up);
    }
    return item;
}

// Marks and tickets belong to this view. Virtualized rows may unmount, but
// navigation, a new snapshot or a submitted job always discards the marks.
function duplicateCleanup(find, items, snapshot, reload) {
    const marked = new Map(), sections = new WeakMap();
    const dialog = find("confirm-dialog"), review = find("cleanup"), confirm = find("confirm");
    const status = find("cleanup-status"), error = find("cleanup-error"), cancel = find("cancel");
    const progress = find("progress"), skipped = find("skipped"), refresh = find("refresh");
    let job, request, timer, sending = false, stale = false;
    const active = () => job?.state === "running" || job?.state === "canceling";
    const locked = () => sending || active() || stale;

    function updateTotal() {
        let bytes = 0, countOnly = 0;
        for (const group of marked.values()) {
            bytes += group.bytes_each;
            if (!group.ticket) countOnly++;
        }
        find("selection").hidden = !marked.size;
        find("estimate").textContent = "Отмечено — " + fmt(marked.size) + " · " + size(bytes) +
            (countOnly ? " · только для подсчёта — " + fmt(countOnly) + ". Снимите эти отметки перед удалением." : "");
        review.hidden = !job || !snapshot() || countOnly > 0 || !marked.size || locked();
    }
    function updateGroup(section) {
        const group = sections.get(section);
        const last = group.paths.filter(path => !marked.has(path)).length <= 1;
        for (const box of section.querySelectorAll("input[data-path]")) {
            box.checked = marked.has(box.dataset.path);
            box.disabled = locked() || (!box.checked && last);
            box.closest(".copy").classList.toggle("chosen", box.checked);
            box.parentElement.title = last && !box.checked ? "В группе должна остаться хотя бы одна копия" :
                group.ticket ? "Отметить для удаления" : "Отметить для подсчёта размера";
        }
    }
    function update() {
        updateTotal();
        for (const section of items.querySelectorAll("section")) updateGroup(section);
    }
    function clear() {
        if (dialog.open) dialog.close();
        marked.clear();
        update();
    }
    function warn(text) {
        error.textContent = text;
        error.hidden = !text;
        find("cleanup-panel").hidden = !text && !status.textContent;
    }
    find("reset").onclick = clear;
    items.onchange = event => {
        const box = event.target;
        if (!box.matches("input[data-path]")) return;
        const section = box.closest("section"), group = sections.get(section);
        const path = box.dataset.path;
        if (!locked() && !dialog.open && !box.disabled) {
            if (!box.checked) marked.delete(path);
            else if (marked.size >= 5000) warn("За раз можно отметить до 5 000 файлов.");
            else if (group.paths.includes(path) && group.paths.some(p => p !== path && !marked.has(p)))
                marked.set(path, group);
        }
        updateGroup(section);
        updateTotal();
    };

    function showJob(next) {
        const finishing = active() || sending;
        job = next;
        const running = active(), processed = next.deleted + next.skipped;
        const label = {running:"Удаление", canceling:"Останавливаем", done:"Завершено", canceled:"Остановлено"};
        status.textContent = next.state === "idle" ? "" : label[next.state] + " · " +
            fmt(processed) + " из " + fmt(next.total) + " · удалено " + fmt(next.deleted) +
            " (" + size(next.bytes) + ") · пропущено " + fmt(next.skipped);
        progress.hidden = !running;
        progress.max = next.total || 1;
        progress.value = processed;
        cancel.hidden = next.state !== "running";
        skipped.hidden = !next.skipped_paths?.length;
        skipped.querySelector("summary").textContent = next.skipped > next.skipped_paths?.length ?
            "Пропущенные файлы · показаны первые " + fmt(next.skipped_paths.length) : "Пропущенные файлы";
        skipped.querySelector("ol").replaceChildren(...(next.skipped_paths || []).map(p => el("li", p)));
        warn("");
        if (running) {
            timer = setTimeout(() => check(), 1500);
        } else if (finishing) {
            // The indexer consumes deletion events asynchronously. Keep stale
            // rows locked until the replacement list starts loading.
            stale = true;
            timer = setTimeout(refreshList, 5000);
        }
    }
    async function check(body) {
        if (sending) return;
        clearTimeout(timer);
        request?.abort();
        request = new AbortController();
        const { signal } = request;
        const headers = { "X-Requested-With":"XmlHttpRequest" };
        if (body) {
            headers["Content-Type"] = "application/json";
            sending = true;
            refresh.disabled = cancel.disabled = true;
            clear();
            warn("Отправляем запрос…");
        }
        try {
            const res = await fetch(toHref("/api/files/library/cleanup"), {
                method:body ? "POST" : "GET", body, headers, signal,
                credentials:"same-origin", cache:"no-store", redirect:"error"
            });
            if (!res.ok) throw new Error(String(res.status));
            const next = await res.json();
            if (signal.aborted) return;
            if (!["idle","running","canceling","done","canceled"].includes(next?.state)) throw new Error("invalid job");
            showJob(next);
            if (active() && marked.size) clear();
        } catch (e) {
            if (signal.aborted) return;
            // A dropped POST response is ambiguous. Only request status on
            // refresh, never retry a destructive operation automatically.
            stale = Boolean(body || active());
            showUnavailable();
            if (e.message === "409") warn("Список изменился или уже идёт удаление. Нажмите «Обновить».");
            else if (["401","403"].includes(e.message)) {
                if (body) warn("Нет доступа к удалению. Проверьте права и обновите список.");
            } else warn(body ? "Результат запроса неизвестен. Нажмите «Обновить», чтобы проверить состояние." :
                "Не удалось проверить состояние удаления. Нажмите «Обновить».");
        } finally {
            if (!signal.aborted) {
                sending = refresh.disabled = cancel.disabled = false;
                update();
            }
        }
    }
    function showUnavailable() {
        job = null;
        cancel.hidden = progress.hidden = skipped.hidden = true;
        skipped.querySelector("ol").replaceChildren();
        status.textContent = "";
        warn("");
    }
    function refreshList() {
        if (sending) return;
        stale = false;
        reload();
        check();
    }
    refresh.onclick = refreshList;
    cancel.onclick = () => {
        if (job?.state === "running" && job.id) check(JSON.stringify({action:"cancel", id:job.id}));
    };
    find("dismiss").onclick = () => dialog.close();
    dialog.onclose = () => {
        confirm.onclick = null;
        find("confirm-paths").replaceChildren();
    };
    review.onclick = () => {
        if (locked() || dialog.open || review.hidden || !marked.size) return;
        const groups = new Map();
        for (const [path, group] of marked) {
            if (!group.ticket) return;
            if (!groups.has(group.ticket)) groups.set(group.ticket, {ticket:group.ticket, paths:[]});
            groups.get(group.ticket).paths.push(path);
        }
        // Send exactly what the user reviewed, even across layout changes.
        const body = JSON.stringify({action:"start", confirm:true, snapshot:snapshot(), groups:[...groups.values()]});
        if (new Blob([body]).size > 4 * 1024 * 1024) return warn("Список слишком большой. Отметьте меньше файлов.");
        find("confirm-total").textContent = find("estimate").textContent + " · Files";
        find("confirm-paths").replaceChildren(...[...marked.keys()].map(path => el("li", path)));
        confirm.onclick = () => {
            if (dialog.open && !locked()) check(body);
        };
        dialog.showModal();
        find("dismiss").focus();
    };
    window.addEventListener("pagehide", clear);
    onDestroy(() => {
        clearTimeout(timer);
        request?.abort();
        window.removeEventListener("pagehide", clear);
    });
    check();
    return {
        clear,
        bind(section, group) {
            sections.set(section, group);
            updateGroup(section);
        }
    };
}

// Keep a single return position in memory. The history entry only contains
// an opaque ID, never paths or the responses from the authenticated API.
let resume = null;

export function renderLibrary(render) {
    const initial = params();
    const copies = initial.get("mode") === "duplicates";
    const folder = cleanFolder(initial.get("folder"));
    const page = shell(copies);
    render(page);
    const live = livePhotos({ russian: true, clips: true });
    const find = key => page.querySelector("[data-" + key + "]");
    const items = find("items"), message = find("message"), caption = find("caption");
    const sortKeys = {created:"Дата создания", modified:"Дата изменения", size:"Размер", path:"Путь"};
    let sort = Object.hasOwn(sortKeys, initial.get("sort")) ? initial.get("sort") : "created";
    let kind = Object.hasOwn(kinds, initial.get("kind")) ? initial.get("kind") : "all";
    let asc = initial.get("order") === "asc", deep = initial.get("recursive") !== "false";
    let snapshot = "";
    const saved = resume && history.state?.libraryVisit === resume.id && resume.url === location.href ? resume : null;
    resume = null;
    let view = copies ? settingsGet({view:"list"}, "duplicates").view : settingsGet({view:config("default_view","grid")}, "filespage").view;
    let request, debounce, poll, report, data;
    const term = el("input");
    term.type = "search";
    term.name = "q";
    term.placeholder = "Поиск по имени или пути";
    term.setAttribute("aria-label", term.placeholder);
    term.maxLength = 120;
    term.value = (initial.get("q") || "").slice(0, 120);
    term.hidden = copies || !term.value;
    page.querySelector(".filters").before(term);
    // The Filestash bundle loader treats from followed by a double quote as a module import.
    const dates = find("dates"), from = find('from'), until = find("until"), field = find("time-field");
    const periodButton = find("period");
    const defaultPeriod = {from:"", until:"", time_field:"created"};
    let period = defaultPeriod;
    const readPeriod = () => ({from:from.value, until:until.value, time_field:field.value});
    if (!copies) {
        from.value = initial.get('from') || "";
        until.value = initial.get("until") || "";
        field.value = initial.get("time_field") || "created";
        if (!field.value) field.value = "created";
        if (from.validity.valid && until.validity.valid && (!until.value || from.value <= until.value)) period = readPeriod();
    }
    const photoForm = find("photo-filters"), photoButton = find("photos");
    const photoFields = photoForm.elements;
    let filters = {};
    if (!copies) {
        for (const [key, max] of [["smart",120],["place",64],["person",16],["person_name",64],["similar",4096]]) {
            const value = initial.get(key);
            if (!value || value.length > max || /[\x00\r\n]/.test(value)) continue;
            if (key === "person" && (!/^\d+$/.test(value) || !Number.isSafeInteger(+value) || +value < 1)) continue;
            if (key === "smart" && value.trim().split(/\s+/).length > 8) continue;
            filters[key] = value;
        }
    }
    function showPhotos(show) {
        photoButton.setAttribute("aria-expanded", String(show));
        photoForm.hidden = !show;
        if (!show) return;
        showDates(false);
        for (const key of ["smart","place"]) photoFields[key].value = filters[key] || "";
        photoFields.person.value = filters.person ? "#" + filters.person : filters.person_name || "";
        photoFields.person.setCustomValidity("");
        photoFields.smart.setCustomValidity("");
        photoForm.querySelector("input:enabled")?.focus();
    }
    function filterPhotos(next) {
        filters = next;
        showPhotos(false);
        photoButton.focus();
        load();
    }
    photoButton.onclick = () => showPhotos(photoForm.hidden);
    photoFields.person.oninput = () => photoFields.person.setCustomValidity("");
    photoFields.smart.oninput = () => photoFields.smart.setCustomValidity("");
    photoForm.onsubmit = e => {
        e.preventDefault();
        if (photoFields.smart.value.trim().split(/\s+/).length > 8) {
            photoFields.smart.setCustomValidity("Введите не более восьми слов.");
            photoFields.smart.reportValidity();
            return;
        }
        const next = filters.similar ? {similar:filters.similar} : {};
        for (const key of ["smart","place"]) {
            if (!photoFields[key].disabled && photoFields[key].value.trim()) next[key] = photoFields[key].value.trim();
        }
        const person = photoFields.person.value.trim();
        if (!photoFields.person.disabled && person) {
            if (/^#?\d+$/.test(person)) {
                const id = Number(person.replace(/^#/, ""));
                if (!Number.isSafeInteger(id) || id < 1) {
                    photoFields.person.setCustomValidity("Проверьте номер группы.");
                    photoFields.person.reportValidity();
                    return;
                }
                next.person = String(id);
            } else next.person_name = person;
        }
        filterPhotos(next);
    };
    find("clear-photos").onclick = () => filterPhotos({});
    function syncPhotos(q) {
        const chips = find("photo-labels");
        chips.replaceChildren();
        photoButton.setAttribute("aria-pressed", String(Boolean(Object.keys(filters).length)));
        for (const [key, value] of Object.entries(filters)) {
            q.set(key, value);
            const label = key === "similar" ? "Похожие на " + value.split("/").pop() :
                key === "person" ? "#" + value : value;
            const clear = el("button", label + " ×");
            clear.title = "Снять фильтр " + label;
            clear.setAttribute("aria-label", clear.title);
            clear.onclick = () => {
                const next = {...filters};
                delete next[key];
                filterPhotos(next);
            };
            chips.append(clear);
        }
    }
    function addMetadata(item, file) {
        const data = file.smart;
        if (!data) return;
        const details = el("details");
        details.className = "library-info";
        const cover = [data.city, data.country].filter(Boolean).join(", ") || data.tags?.[0] || "О снимке";
        details.append(el("summary", cover));
        const info = el("div");
        if (data.taken || data.camera) info.append(el("span", [data.taken, data.camera].filter(Boolean).join(" · ")));
        if (Number.isFinite(data.lat) && Number.isFinite(data.lon)) {
            info.append(el("span", data.lat.toFixed(6) + ", " + data.lon.toFixed(6) +
                (Number.isFinite(data.altitude) ? " · " + Math.round(data.altitude) + " м" : "")));
        }
        function addChip(key, value, title = value) {
            if (!value) return;
            const button = el("button", title);
            button.type = "button";
            button.onclick = () => {
                const next = {...filters, [key]:value};
                if (key === "person") delete next.person_name;
                filterPhotos(next);
            };
            info.append(button);
        }
        for (const {id,name} of data.people || []) addChip("person", String(id), [name, "#" + id].filter(Boolean).join(" "));
        for (const place of [data.city, data.country]) addChip("place", place);
        for (const tag of data.tags || []) addChip("smart", tag);
        if (data.similar) addChip("similar", file.path, "Похожие");
        if (info.childElementCount) {
            details.append(info);
            item.append(details);
        }
    }
    function dateHint() {
        find("date-hint").textContent = field.value === "filename" ?
            "Даты включительно. Имя файла должно начинаться с ГГГГ-ММ-ДД." :
            "Обе даты включительно, по местному времени.";
    }
    function showDates(show) {
        dates.hidden = !show;
        periodButton.setAttribute("aria-expanded", String(show));
        if (show) {
            showPhotos(false);
            from.value = period.from;
            until.value = period.until;
            field.value = period.time_field;
            until.setCustomValidity("");
            dateHint();
            from.focus();
        }
    }
    periodButton.onclick = () => showDates(dates.hidden);
    dates.oninput = () => {
        until.setCustomValidity("");
        dateHint();
    };
    dates.onsubmit = event => {
        event.preventDefault();
        if (until.value && from.value > until.value) {
            until.setCustomValidity("Конечная дата должна быть не раньше начальной.");
            until.reportValidity();
            return;
        }
        const next = readPeriod();
        showDates(false);
        periodButton.focus();
        if (next.from === period.from && next.until === period.until &&
            (next.time_field === period.time_field || (!next.from && !next.until))) return;
        period = next;
        load();
    };
    find("clear-period").onclick = () => {
        showDates(false);
        periodButton.focus();
        if (!period.from && !period.until) return;
        period = defaultPeriod;
        load();
    };
    find("clear-filters").onclick = () => {
        filters = {};
        showPhotos(false);
        showDates(false);
        period = defaultPeriod;
        kind = "all";
        deep = true;
        term.value = "";
        term.hidden = true;
        load();
    };
    const drop = page.querySelector(".component_dropdown");
    function dropdown(show) {
        drop.classList.toggle("active", show);
        find("sort-button").setAttribute("aria-expanded", String(show));
    }
    const away = event => { if (!event.target.closest("[data-sort-button]")) dropdown(false); };
    document.addEventListener("click", away);
    const resize = () => {
        const cols = gridSize(items.clientWidth, document.body.clientWidth);
        items.style.setProperty("--library-cols", String(cols));
    };
    resize();
    window.addEventListener("resize", resize);
    window.addEventListener("resize", wake);
    page.onscroll = () => {
        page.classList.toggle("scrolling", page.scrollTop > 0);
        wake();
    };
    onDestroy(() => {
        live.stop();
        request?.abort();
        clearTimeout(debounce);
        clearTimeout(poll);
        observer.disconnect();
        cancelAnimationFrame(frame);
        window.removeEventListener("resize", wake);
        window.removeEventListener("resize", resize);
        document.removeEventListener("click", away);
    });
    function sync() {
        find("all").hidden = copies || !folder;
        find("layout").innerHTML = icon(view === "grid" ? "LIST_VIEW" : "GRID_VIEW");
        find("deep").setAttribute("aria-pressed", String(deep));
        find("direction").textContent = sortKeys[sort] + (asc ? " ↑" : " ↓");
        for (const b of find("kinds").children) b.setAttribute("aria-pressed", String(b.dataset.kind === kind));
        for (const li of find("sort-list").children) li.lastElementChild.hidden = li.dataset.key !== sort;
        const q = new URLSearchParams();
        if (copies) q.set("mode", "duplicates");
        if (folder) q.set("folder", folder);
        if (kind !== "all") q.set("kind", kind);
        if (asc) q.set("order", "asc");
        if (sort !== "created") q.set("sort", sort);
        if (term.value) q.set("q", term.value);
        syncPhotos(q);
        if (!deep) q.set("recursive", "false");
        const filtered = Boolean(period.from || period.until);
        periodButton.setAttribute("aria-pressed", String(filtered));
        find("period-label").hidden = !filtered;
        find("clear-filters").hidden = copies || !(filtered || Object.keys(filters).length || term.value || kind !== "all" || !deep);
        if (filtered) {
            const labels = {created:"Дата создания", modified:"Дата изменения", filename:"Дата в имени"};
            const day = value => value.split("-").reverse().join(".");
            const text = period.from === period.until ? day(period.from) :
                [period.from && "с " + day(period.from), period.until && "по " + day(period.until)].filter(Boolean).join(" ");
            find("period-label").textContent = labels[period.time_field] + " · " + text;
            q.set("time_field", period.time_field);
            if (period.from) q.set('from', period.from);
            if (period.until) q.set("until", period.until);
        }
        history.replaceState({ ...history.state, libraryVisit: null }, "", toHref("/library") + (q.size ? "#" + q : ""));
    }

    // A slice owns its space even when its tiles are off screen. Keep only
    // visible rows and a buffer mounted, including when scrolling back up.
    const slices = new Map();
    const nearby = new Set();
    const limit = copies ? 20 : 60;
    let nextOffset = 0, more = true, busy = false, paused = false, frame;
    let previousMonth = "", hasItems = false;
    const observer = new IntersectionObserver(entries => {
        for (const event of entries) {
            const slice = slices.get(event.target);
            if (!slice) continue;
            if (event.isIntersecting) {
                nearby.add(slice);
                if (slice.rows && !slice.node.childElementCount) draw(slice);
            } else {
                nearby.delete(slice);
                collapse(slice);
            }
        }
        wake();
    }, { root: page, rootMargin: "1000px 0px" });

    function collapse({node}) {
        live.stop(node);
        if (!node.childElementCount || node.contains(document.activeElement)) return;
        node.style.height = node.getBoundingClientRect().height + "px";
        node.replaceChildren();
    }
    items.addEventListener("focusout", event => {
        const slice = slices.get(event.target.closest(".library-slice"));
        if (slice && !nearby.has(slice) && !slice.node.contains(event.relatedTarget)) collapse(slice);
    });
    function addSlice(offset, month, height) {
        const node = el("div");
        node.className = "library-slice";
        node.dataset.offset = offset;
        if (height) node.style.height = height + "px";
        const slice = { node, offset, month };
        slices.set(node, slice);
        items.append(node);
        observer.observe(node);
        return slice;
    }
    function clearResults() {
        live.stop();
        observer.disconnect();
        nearby.clear();
        slices.clear();
        items.replaceChildren();
        cleanup?.clear();
        data = null;
        hasItems = false;
        previousMonth = "";
        nextOffset = 0;
        more = true;
        caption.hidden = true;
    }
    function monthOf(file) {
        if (sort === "created") return monthFmt.format(file.created_ms);
        if (sort === "modified") return monthFmt.format(file.modified_ms);
        return "";
    }
    function draw(slice) {
        const fragment = document.createDocumentFragment();
        if (copies) {
            for (const group of slice.rows) {
                const section = el("section"), diff = divergence(group.paths);
                section.append(el("h2", fmt(group.paths.length) + " × " + size(group.bytes_each) +
                    " · лишние копии " + size(group.bytes_each * (group.paths.length - 1))));
                if (!group.ticket) section.append(el("p", "Только подсчёт размера. Для этой группы безопасное удаление недоступно."));
                for (const p of group.paths) section.append(entry(p, group.bytes_each, 0, view, diff));
                cleanup.bind(section, group);
                fragment.append(section);
            }
        } else {
            let prev = slice.month, section;
            for (const file of slice.rows) {
                const month = monthOf(file);
                if (!section || prev !== month) {
                    section = el("section");
                    if (month && month !== prev) section.append(el("h2", month.charAt(0).toUpperCase() + month.slice(1)));
                    fragment.append(section);
                    prev = month;
                }
                const date = sort === "modified" ? file.modified_ms : file.created_ms;
                const item = entry(file.path, file.bytes, date, view);
                if (file.live_video) live.attach(item, file);
                addMetadata(item, file);
                section.append(item);
            }
        }
        const node = slice.node;
        const old = node.style.height && node.getBoundingClientRect();
        node.style.height = "";
        node.replaceChildren(fragment);
        // A resize may have changed the height of an unloaded slice above us.
        if (old && old.bottom <= page.getBoundingClientRect().top)
            page.scrollTop += node.getBoundingClientRect().height - old.height;
    }

    function stats(s) {
        report = s;
        const visible = ["smart", "place", "person"].filter(key => s?.smart_filters?.[key] ?? s?.smart);
        for (const key of ["smart", "place", "person"]) {
            photoFields[key].disabled = photoFields[key].parentElement.hidden = !visible.includes(key);
        }
        photoButton.hidden = copies || !visible.length;
        if (photoButton.hidden) showPhotos(false);
        const checking = s && !s.completed_ms;
        const progress = checking ? "Сверка " + fmt(s.checked) + " из " + fmt(s.candidates) : "";
        find("report").textContent = !s ? "Идёт обход папок…" :
            (copies && data ? "Групп — " + fmt(data.groups) + " · лишние копии " + size(data.extra_logical_bytes) :
                (period.from || period.until ? "Всего в библиотеке — " : "Файлов — ") + fmt(s.files)) + " · " +
            (progress || "Проверено " + dateFmt.format(s.completed_ms)) +
            (s.skipped ? " · Пропущено — " + fmt(s.skipped) : "");
        find("refresh").textContent = copies && data && s?.groups > data.groups ?
            "Обновить (+" + fmt(s.groups-data.groups) + ")" : "Обновить";
    }
    function failed(error) {
        if (error.name === "AbortError") return;
        paused = true;
        clearTimeout(poll);
        const denied = ["401","403"].includes(error.message);
        if (denied) {
            clearResults();
            resume = null;
            find("report").textContent = "";
            const login = el("a", "Войти в Filestash");
            login.href = toHref("/login");
            message.replaceChildren("Для просмотра библиотеки нужен вход. ", login);
            return;
        }
        if (error.message === "409") {
            // A changed folder selection can invalidate every previous row.
            clearResults();
            resume = null;
            find("report").textContent = "";
        }
        const retry = el("button", error.message === "409" ? "Обновить" : "Повторить");
        const restart = error.message === "409" || !report || (!data && !slices.size);
        retry.onclick = () => {
            if (restart) return load();
            paused = false;
            message.replaceChildren();
            schedule(request.signal);
            wake();
        };
        message.replaceChildren(error.message === "409" ? "Список обновился. " : "Не удалось загрузить данные. ", retry);
    }
    function schedule(signal) {
        clearTimeout(poll);
        if (report?.completed_ms || signal.aborted || paused) return;
        poll = setTimeout(async () => {
            try {
                const s = await api({mode:"status"}, signal);
                if (signal.aborted || paused) return;
                if ((!report && s) || (copies && data && !data.groups && s?.groups)) return load();
                stats(s);
            } catch (e) {
                if (signal.aborted) return;
                if (["401","403"].includes(e.message)) {
                    request.abort();
                    return failed(e);
                }
            }
            schedule(signal);
        }, 25000);
    }
    function wake() {
        if (frame || paused || busy || !report || request?.signal.aborted) return;
        frame = requestAnimationFrame(() => {
            frame = 0;
            if (paused || busy || !report || request.signal.aborted) return;
            // Returning from the viewer only needs the slices at the old position.
            for (const slice of nearby) {
                if (!slice.rows) return fetchBatch(slice);
            }
            if (slices.size && !nearby.size && !data) return;
            if (more && page.scrollHeight - page.clientHeight - page.scrollTop < 1000) fetchBatch();
        });
    }
    async function fetchBatch(placeholder) {
        busy = true;
        const signal = request.signal;
        const offset = placeholder?.offset ?? nextOffset;
        const payload = copies ? {mode:"duplicates", limit, offset, snapshot} :
            {mode:"files", live:1, limit, offset, folder, kind, q:term.value.trim(), order:asc?"asc":"desc", sort, recursive:deep,
                ...dateBounds(period), ...filters};
        message.replaceChildren(createElement('<component-icon name="loading"></component-icon>'));
        try {
            const batch = await api(payload, signal);
            if (signal.aborted) return;
            if (!Array.isArray(batch.items) || (batch.more && !(batch.next_offset > offset))) throw new Error("invalid batch");
            if (copies) {
                if (snapshot && batch.snapshot !== snapshot) throw new Error("409");
                snapshot = batch.snapshot;
                caption.textContent = batch.items.some(group => group.ticket) ?
                    "Отметьте лишние копии. В каждой группе останется хотя бы один файл. Перед удалением вы сможете проверить список." :
                    "Точные копии во всех папках. Отметки только подсчитывают размер, файлы остаются на месте.";
                caption.hidden = false;
            }
            data = batch;
            stats(report);
            if (batch.items.length || placeholder) {
                const slice = placeholder || addSlice(offset, previousMonth);
                slice.rows = batch.items;
                if (!placeholder || nearby.has(slice)) draw(slice);
                if (batch.items.length) hasItems = true;
                if (!placeholder && !copies) previousMonth = monthOf(batch.items[batch.items.length - 1]);
            }
            if (!placeholder) {
                nextOffset = batch.next_offset;
                more = batch.more;
            }
            message.textContent = hasItems || more ? "" :
                copies ? (report.completed_ms ? "Дубликатов не обнаружено." : "Идёт сверка содержимого файлов.") :
                "Ничего не найдено. Попробуйте изменить фильтры.";
        } catch (e) {
            if (!signal.aborted) failed(e);
        } finally {
            if (!signal.aborted) { busy = false; wake(); }
        }
    }
    async function load(saved) {
        clearTimeout(debounce);
        clearTimeout(poll);
        request?.abort();
        request = new AbortController();
        const { signal } = request;
        busy = true;
        paused = false;
        report = null;
        find("report").textContent = "";
        snapshot = "";
        clearResults();
        sync();
        items.classList.toggle("tiles", view === "grid");
        resize();
        page.scrollTop = 0;
        message.replaceChildren(createElement('<component-icon name="loading"></component-icon>'));
        try {
            const s = await api({mode:"status"}, signal);
            if (signal.aborted) return;
            stats(s);
            if (s?.smart_filters && Object.keys(filters).some(key => !s.smart_filters[key === "person_name" ? "person" : key])) {
                paused = true;
                message.textContent = "Один из фильтров отключён. Сбросьте фильтры для продолжения.";
                return;
            }
            schedule(signal);
            if (!s) {message.textContent = "Список появится автоматически.";return;}
            busy = false;
            if (saved && saved.indexed === s.indexed_ms && saved.blocks.length) {
                snapshot = saved.snapshot;
                previousMonth = saved.month;
                nextOffset = saved.offset;
                more = saved.more;
                caption.hidden = !copies;
                for (const block of saved.blocks) addSlice(block.offset, block.month, block.height);
                page.scrollTop = saved.top;
                // IntersectionObserver requests the visible data after authorization.
            } else await fetchBatch();
        } catch (e) {
            if (!signal.aborted) failed(e);
        }
    }

    for (const [key, title] of Object.entries(kinds)) {
        const b = el("button", title);
        b.dataset.kind = key;
        b.onclick = () => {if (kind !== key) {kind = key; load();}};
        find("kinds").append(b);
    }
    for (const [key, title] of Object.entries(sortKeys)) {
        const li = el("li", title);
        li.dataset.key = key;
        li.tabIndex = 0;
        li.append(createElement(icon("CHECK")));
        li.onclick = () => {
            asc = sort === key ? !asc : key === "path";
            sort = key;
            dropdown(false);
            load();
        };
        li.onkeydown = e => {if (e.key === "Enter" || e.key === " ") li.click();};
        find("sort-list").append(li);
    }
    find("sort-button").onclick = () => dropdown(!drop.classList.contains("active"));
    find("layout").onclick = () => {
        live.stop();
        view = view === "list" ? "grid" : "list";
        if (copies) settingsSave({view}, "duplicates");
        else setState("view",view);
        sync();
        const top = page.querySelector('[is="component_submenu"]').getBoundingClientRect().bottom;
        const anchor = [...items.querySelectorAll(".library-entry")].find(n => n.getBoundingClientRect().bottom > top);
        const block = anchor?.closest(".library-slice");
        const pos = block && [...block.querySelectorAll(".library-entry")].indexOf(anchor);
        items.classList.toggle("tiles", view === "grid");
        for (const slice of slices.values()) {
            if (slice.rows && slice.node.childElementCount) draw(slice);
        }
        if (block && page.scrollTop > 0) {
            const current = block.querySelectorAll(".library-entry")[pos];
            page.scrollTop += current.getBoundingClientRect().top - top;
        }
        wake();
    };
    find("search").onclick = () => {
        term.hidden = !term.hidden;
        if (!term.hidden) term.focus();
        else if (term.value) {term.value = "";load();}
    };
    page.onkeydown = e => {
        if (e.key !== "Escape" || live.stop()) return;
        if (!photoForm.hidden) {
            showPhotos(false);
            photoButton.focus();
            return;
        }
        if (!dates.hidden) {
            showDates(false);
            periodButton.focus();
            return;
        }
        dropdown(false);
        if (!term.hidden) find("search").click();
    };
    find("files").onclick = () => navigate(folderURL(folder));
    find("feed").onclick = () => {if (copies) navigate(toLibrary(folder, false));};
    find("copies").onclick = () => {if (!copies) navigate(toLibrary(folder, true));};
    const cleanup = copies ? duplicateCleanup(find, items, () => snapshot, load) : null;
    if (!copies) find("refresh").onclick = () => load();
    find("all").onclick = () => navigate(toLibrary("", false));
    find("direction").onclick = () => {asc = !asc; load();};
    find("deep").onclick = () => {deep = !deep; load();};
    items.addEventListener("click", e => {
        if (!e.target.closest("a[data-link]") || e.ctrlKey || e.metaKey || !data) return;
        const id = crypto.randomUUID();
        resume = {
            id, url:location.href, indexed:report.indexed_ms, snapshot,
            offset:nextOffset, more, month:previousMonth, top:page.scrollTop,
            blocks:[...slices.values()].map(s => ({
                offset:s.offset, month:s.month, height:s.node.getBoundingClientRect().height
            })),
        };
        history.replaceState({ ...history.state, libraryVisit:id }, "");
    });
    term.oninput = () => {
        clearTimeout(debounce);
        request?.abort();
        debounce = setTimeout(() => load(), 300);
    };
    load(saved);
}
