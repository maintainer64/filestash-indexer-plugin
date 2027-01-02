// SPDX-License-Identifier: AGPL-3.0-only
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
const locale = navigator.language || "en";
const ru = /^ru(-|$)/i.test(locale);
const tr = (en, russian) => ru ? russian : en;
const fmt = n => n.toLocaleString(locale);
const dateFmt = new Intl.DateTimeFormat(locale, { dateStyle: "short", timeStyle: "short" });
const monthFmt = new Intl.DateTimeFormat(locale, { month: "long", year: "numeric" });
const units = [tr("B", "Б"), tr("KiB", "КиБ"), tr("MiB", "МиБ"), tr("GiB", "ГиБ"), tr("TiB", "ТиБ")];
function size(n) {
    let i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    return n.toLocaleString(locale, { maximumFractionDigits: 2 }) + " " + units[i];
}
const pathURL = p => p.split("/").map(encodeURIComponent).join("/");
const folderURL = p => toHref(p ? "/files/" + pathURL(p) + "/" : "/files/");
const kinds = { all: tr("All", "Все"), photo: tr("Photos", "Фото"), people: tr("People", "Люди"), video: tr("Videos", "Видео"), document: tr("Documents", "Документы"), other: tr("Other", "Прочее") };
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
    return { directory, breadcrumb: directory + (copies ? tr("Duplicates", "Дубликаты") : tr("File feed", "Лента файлов")) };
}

export async function addShortcuts(page) {
    if (new URLSearchParams(location.search).has("share")) return;
    const request = new AbortController();
    onDestroy(() => request.abort());
    try {
        const status = await api({mode:"available"}, request.signal);
        if (!status.enabled || request.signal.aborted) return;
    } catch {
        return; // Regular folders stay usable without the indexer plugin.
    }
    const menu = page.querySelector(".component_submenu");
    const folder = cleanFolder(currentPath());
    const links = createElement(`
        <div class="action left library-shortcuts no-select">
            <button data-feed>${tr("Feed", "Лента")}</button>
            <button data-copies>${tr("Duplicates", "Дубликаты")}</button>
        </div>
    `);
    const feed = links.querySelector("[data-feed]");
    feed.title = folder ? tr("This folder’s feed", "Лента этой папки") : tr("File feed", "Лента файлов");
    feed.onclick = () => navigate(toLibrary(folder, false));
    links.querySelector("[data-copies]").onclick = () => navigate(toLibrary(folder, true));
    menu?.querySelector(".action.right")?.before(links);
}

function shell(copies) {
    return createElement(`
    <div class="component_page_filespage scroll-y library">
        <div is="component_submenu">
            <div class="component_submenu container" role="toolbar">
                <div class="action left no-select">
                    <button data-files>${tr("Files", "Файлы")}</button>
                    <button data-feed aria-pressed="${!copies}">${tr("Feed", "Лента")}</button>
                    <button data-copies aria-pressed="${copies}">${tr("Duplicates", "Дубликаты")}</button>
                </div>
                <div class="action right no-select">
                    <button data-search aria-controls="library-search" ${copies ? "hidden" : ""} title="${tr("Search", "Поиск")}" aria-label="${tr("Search", "Поиск")}">${icon("MAGNIFYING_GLASS")}</button>
                    <button data-layout title="${tr("Layout", "Вид")}" aria-label="${tr("Layout", "Вид")}"></button>
                    <button data-sort-button ${copies ? "hidden" : ""} title="${tr("Sort", "Сортировка")}" aria-label="${tr("Sort", "Сортировка")}" aria-expanded="false">${icon("SORT")}</button>
                    <div class="component_dropdown view sort">
                        <div class="dropdown_container"><ul data-sort-list></ul></div>
                    </div>
                </div>
            </div>
            <div class="component_submenu container filters" ${copies ? "hidden" : ""}>
                <div class="action left" data-kinds></div>
                <div class="action right">
                    <button data-period aria-expanded="false" aria-controls="library-dates">${tr("Dates", "Период")}</button>
                    <button data-direction></button>
                    <button data-deep title="${tr("Include subfolders", "Включая подпапки")}">${tr("Subfolders", "С подпапками")}</button>
                </div>
            </div>
            <form id="library-dates" class="component_submenu container dates" data-dates hidden>
                <select data-time-field name="time_field" aria-label="${tr("Date field", "По какой дате отбирать файлы")}">
                    <option value="created">${tr("Created", "Дата создания")}</option>
                    <option value="modified">${tr("Modified", "Дата изменения")}</option>
                    <option value="filename" title="${tr("Names starting with YYYY-MM-DD", "Имена, начинающиеся с ГГГГ-ММ-ДД")}">${tr("Filename date", "Дата в имени")}</option>
                </select>
                <label>${tr("From", "С")} <input data-from name="start" type="date" min="0001-01-01" max="9999-12-30"></label>
                <label>${tr("To", "По")} <input data-until name="until" type="date" min="0001-01-01" max="9999-12-30" aria-label="${tr("Through this day", "По дату включительно")}"></label>
                <div class="action right">
                    <button type="submit">${tr("Apply", "Применить")}</button>
                    <button type="button" data-clear-period>${tr("Clear dates", "Без дат")}</button>
                </div>
                <small data-date-hint></small>
            </form>
            <div class="component_submenu container summary">
                <div class="action left">
                    <button data-all hidden>${tr("All folders", "Все папки")}</button>
                    <span data-period-label hidden></span>
                    <div data-photo-labels></div>
                    <span data-report aria-live="polite"></span>
                    <small data-geo-credit hidden>${tr("Nearest towns based on", "Ближайшие города по данным")} <a target="_blank" rel="noopener noreferrer" href="https://www.geonames.org/">GeoNames</a> (<a target="_blank" rel="noopener noreferrer" href="https://creativecommons.org/licenses/by/4.0/">CC BY 4.0</a>)</small>
                </div>
                <div class="action right">
                    <button data-clear-filters hidden>${tr("Reset filters", "Сбросить фильтры")}</button>
                    <button data-refresh>${tr("Refresh", "Обновить")}</button>
                </div>
            </div>
            <div class="component_submenu container selection" hidden>
                <span data-estimate></span>
                <div class="action right"><button data-reset>${tr("Deselect all", "Снять выделение")}</button></div>
            </div>
        </div>
        <div is="component_filesystem">
            <div class="component_filesystem container">
                <p data-caption hidden>${tr("Exact duplicates across the library. Select copies to estimate their size. Files stay in place.", "Точные копии во всех папках. Отметки только подсчитывают размер, файлы остаются на месте.")}</p>
                <div data-items></div>
                <div data-message role="status"></div>
            </div>
        </div>
    </div>`);
}

// Paths are relative to one local root. Highlight the first directory at
// which the members of a group diverge, even if the last several names match.
function divergence(paths) {
    const split = paths.map(p => p.split("/"));
    return split[0].findIndex((part, i) => split.some(row => row[i] !== part));
}
// These coordinates refer to the decoded thumbnail, not its CSS crop.
// Reuse the loaded image. List mode and missing thumbnails stay text-only.
function facePortrait(image, box) {
    if (!image?.naturalWidth || !image.naturalHeight || !Array.isArray(box) ||
        box.length !== 4 || !box.every(Number.isFinite)) return null;
    const [x, y, w, h] = box;
    if (x < 0 || y < 0 || w <= 0 || h <= 0 || x + w > 1.00001 || y + h > 1.00001) return null;
    const width = image.naturalWidth, height = image.naturalHeight;
    if (w * width < 1 || h * height < 1) return null;
    const side = Math.min(width, height, Math.max(w * width, h * height) * 1.35);
    const left = Math.max(0, Math.min(width - side, (x + w / 2) * width - side / 2));
    const top = Math.max(0, Math.min(height - side, (y + h / 2) * height - side / 2));
    const canvas = el("canvas");
    canvas.width = canvas.height = 64;
    canvas.setAttribute("aria-hidden", "true");
    const context = canvas.getContext("2d");
    if (!context) return null;
    try {
        context.drawImage(image, left, top, side, side, 0, 0, 64, 64);
        return canvas;
    } catch {
        return null;
    }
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
    up.title = tr("Open folder ", "Открыть папку ") + (parts.length ? "/" + parts.join("/") : "/");
    if (copies) {
        up.append("/");
        parts.forEach((part, i) => {
            up.append(i === differing ? el("strong", part) : document.createTextNode(part), "/");
        });
        const filename = el("span", name);
        if (differing === parts.length) filename.className = "different";
        const full = el("div");
        full.className = "library-full-path";
        full.append(up, filename);
        const label = createElement('<label class="component_checkbox"><input type="checkbox"><span class="indicator"></span></label>');
        const box = label.querySelector("input");
        box.dataset.bytes = bytes;
        box.dataset.path = path;
        box.setAttribute("aria-label", tr("Select ", "Отметить ") + path);
        label.title = tr("Select to calculate size", "Отметить для подсчёта размера");
        item.append(label, list, full);
    } else {
        up.textContent = parts.length ? "/" + parts.join("/") + "/" : tr("Root folder", "Корневая папка");
        item.append(list, up);
    }
    return item;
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
    const live = livePhotos({ russian: ru, clips: false });
    const find = key => page.querySelector("[data-" + key + "]");
    const items = find("items"), message = find("message"), caption = find("caption");
    const sortKeys = {created:tr("Created", "Дата создания"), modified:tr("Modified", "Дата изменения"), size:tr("Size", "Размер"), path:tr("Path", "Путь")};
    let sort = Object.hasOwn(sortKeys, initial.get("sort")) ? initial.get("sort") : "created";
    let kind = !copies && Object.hasOwn(kinds, initial.get("kind")) ? initial.get("kind") : "all";
    let asc = initial.get("order") === "asc", deep = initial.get("recursive") !== "false";
    let snapshot = "";
    const saved = resume && history.state?.libraryVisit === resume.id && resume.url === location.href ? resume : null;
    resume = null;
    let view = copies ? settingsGet({view:"list"}, "duplicates").view : settingsGet({view:config("default_view","grid")}, "filespage").view;
    let request, debounce, poll, report, data;
    const searchButton = find("search");
    const term = el("input");
    term.type = "search";
    term.name = "q";
    term.id = "library-search";
    function searchHint(status) {
        const options = status?.smart_filters || {};
        const fields = [tr("File name", "Имя файла")];
        if (options.description) fields.push(tr("photo description", "описание фото"));
        if (options.person) fields.push(tr("person", "человек"));
        if (options.place) fields.push(tr("place", "место"));
        term.placeholder = fields.length > 1 ? fields.join(", ") : tr("Search names and paths", "Поиск по имени или пути");
        term.setAttribute("aria-label", term.placeholder);
        find("kinds").querySelector('[data-kind="people"]').hidden = copies || !options.person;
        find("geo-credit").hidden = copies || !options.place;
    }
    function showSearch(show) {
        term.hidden = !show;
        searchButton.setAttribute("aria-expanded", String(show));
    }
    term.maxLength = 120;
    // Old feed links used a separate keyword field. Use the ordinary search.
    term.value = (initial.get("q") ?? initial.get("smart") ?? "").slice(0, 120);
    showSearch(!copies && Boolean(term.value));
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
    let filters = {};
    if (!copies) {
        for (const [key, max] of [["place",64],["person",16],["person_name",64],["similar",4096]]) {
            const value = initial.get(key);
            if (!value || value.length > max || /[\x00\r\n]/.test(value)) continue;
            if (key === "person" && (!/^\d+$/.test(value) || !Number.isSafeInteger(+value) || +value < 1)) continue;
            filters[key] = value;
        }
    }
    function filterPhotos(next) {
        filters = next;
        searchButton.focus();
        load();
    }
    const unnamedPerson = tr("Person", "Человек");
    let selectedPerson;
    function labelFilter(clear, label, portrait) {
        clear.replaceChildren(label + " ×");
        if (portrait) clear.prepend(portrait);
        clear.title = tr("Remove filter ", "Снять фильтр ") + label;
        clear.setAttribute("aria-label", clear.title);
    }
    function syncPhotos(q) {
        const chips = find("photo-labels");
        chips.replaceChildren();
        if (selectedPerson?.id !== filters.person) selectedPerson = null;
        for (const [key, value] of Object.entries(filters)) {
            q.set(key, value);
            const label = key === "similar" ? tr("Similar to ", "Похожие на ") + value.split("/").pop() :
                key === "person" ? selectedPerson?.label || unnamedPerson : value;
            const clear = el("button");
            if (key === "person") clear.className = "library-person";
            labelFilter(clear, label, key === "person" && selectedPerson?.portrait);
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
        const info = el("div");
        const portraits = kind === "people" ? el("div") : null;
        if (data.taken || data.camera) info.append(el("span", [data.taken, data.camera].filter(Boolean).join(" · ")));
        if (Number.isFinite(data.lat) && Number.isFinite(data.lon)) {
            info.append(el("span", data.lat.toFixed(6) + ", " + data.lon.toFixed(6) +
                (Number.isFinite(data.altitude) ? " · " + Math.round(data.altitude) + tr(" m", " м") : "")));
        }
        function addChip(key, value, title = value) {
            if (!value) return;
            const button = el("button", title);
            button.type = "button";
            button.onclick = () => {
                const next = {...filters, [key]:value};
                if (key === "person") {
                    delete next.person_name;
                    selectedPerson = { id:value, label:title, portrait:button.querySelector("canvas") };
                }
                filterPhotos(next);
            };
            const target = key === "person" && portraits ? portraits : info;
            target.append(button);
            return button;
        }
        const faces = [];
        for (const person of Array.isArray(data.people) ? data.people : []) {
            if (!Number.isSafeInteger(person?.id) || person.id <= 0) continue;
            const id = String(person.id);
            const name = typeof person.name === "string" && person.name.trim() || unnamedPerson;
            const button = addChip("person", id, name);
            button.className = "library-person";
            faces.push({button, box:person.box});
            // A link contains only the group ID. Recover its name from an allowed result.
            if (filters.person === id && !selectedPerson) {
                selectedPerson = { id, label:name };
                const clear = find("photo-labels").querySelector(".library-person");
                if (clear) labelFilter(clear, name);
            }
        }
        if (portraits && faces.length) {
            const strip = el("div");
            strip.className = "library-info";
            strip.append(portraits);
            item.append(strip);
        }
        const image = faces.length && item.querySelector(".component_thing img.thumbnail:not(.placeholder)");
        if (image) {
            const draw = () => {
                if ((!portraits && !details.open) || !image.complete || !image.naturalWidth) return;
                image.removeEventListener("load", draw);
                details.ontoggle = null;
                for (const {button, box} of faces) {
                    const portrait = facePortrait(image, box);
                    if (portrait) button.prepend(portrait);
                }
            };
            image.addEventListener("load", draw, {once:true});
            if (portraits) draw();
            else details.ontoggle = draw;
        }
        for (const place of [data.city, data.country]) addChip("place", place);
        const hasDetails = info.childElementCount > 0;
        if (data.similar) addChip("similar", file.path, tr("Similar photos", "Похожие"));
        if (!info.childElementCount) return;
        if (!hasDetails) {
            info.className = "library-info";
            item.append(info);
            return;
        }
        const cover = [data.city, data.country].filter(Boolean).join(", ") ||
            (!portraits && faces.length ? tr("People in this photo", "Люди на фото") : tr("Photo details", "О снимке"));
        details.append(el("summary", cover), info);
        item.append(details);
    }
    function dateHint() {
        find("date-hint").textContent = field.value === "filename" ?
            tr("Both dates are inclusive. Filenames must begin with YYYY-MM-DD.", "Даты включительно. Имя файла должно начинаться с ГГГГ-ММ-ДД.") :
            tr("Both dates are inclusive, in local time.", "Обе даты включительно, по местному времени.");
    }
    function showDates(show) {
        dates.hidden = !show;
        periodButton.setAttribute("aria-expanded", String(show));
        if (show) {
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
            until.setCustomValidity(tr("The end date must be on or after the start date.", "Конечная дата должна быть не раньше начальной."));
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
        showDates(false);
        period = defaultPeriod;
        kind = "all";
        deep = true;
        term.value = "";
        showSearch(false);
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
            const labels = {created:tr("Created", "Дата создания"), modified:tr("Modified", "Дата изменения"), filename:tr("Filename date", "Дата в имени")};
            const day = value => ru ? value.split("-").reverse().join(".") : value;
            const text = period.from === period.until ? day(period.from) :
                [period.from && tr('from ', "с ") + day(period.from), period.until && tr("through ", "по ") + day(period.until)].filter(Boolean).join(" ");
            find("period-label").textContent = labels[period.time_field] + " · " + text;
            q.set("time_field", period.time_field);
            if (period.from) q.set('from', period.from);
            if (period.until) q.set("until", period.until);
        }
        history.replaceState({ ...history.state, libraryVisit: null }, "", toHref("/library") + (q.size ? "#" + q : ""));
    }

    // A slice owns its space even when its tiles are off screen. Keep only
    // visible rows and a buffer mounted, including when scrolling back up.
    const selected = new Map();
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
        selected.clear();
        updateTotal();
        data = null;
        hasItems = false;
        previousMonth = "";
        nextOffset = 0;
        more = true;
        caption.hidden = true;
    }
    function updateTotal() {
        let bytes = 0;
        for (const value of selected.values()) bytes += value;
        page.querySelector(".selection").hidden = !selected.size;
        find("estimate").textContent = tr("Selected — ", "Отмечено — ") + fmt(selected.size) + " · " + size(bytes);
    }
    function updateGroup(section) {
        const boxes = section.querySelectorAll("input[data-path]");
        let chosen = 0;
        for (const box of boxes) {
            box.checked = selected.has(box.dataset.path);
            box.closest(".copy").classList.toggle("chosen", box.checked);
            if (box.checked) chosen++;
        }
        for (const box of boxes) box.disabled = !box.checked && chosen === boxes.length - 1;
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
                    tr(" · extra copies ", " · лишние копии ") + size(group.bytes_each * (group.paths.length - 1))));
                for (const p of group.paths) section.append(entry(p, group.bytes_each, 0, view, diff));
                updateGroup(section);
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
        searchHint(s);
        const checking = s && !s.completed_ms;
        const progress = checking ? tr("Checking ", "Сверка ") + fmt(s.checked) + tr(" of ", " из ") + fmt(s.candidates) : "";
        find("report").textContent = !s ? tr("Scanning folders…", "Идёт обход папок…") :
            (copies && data ? tr("Groups — ", "Групп — ") + fmt(data.groups) + tr(" · extra copies ", " · лишние копии ") + size(data.extra_logical_bytes) :
                (period.from || period.until ? tr("Library total — ", "Всего в библиотеке — ") : tr("Files — ", "Файлов — ")) + fmt(s.files)) + " · " +
            (progress || tr("Checked ", "Проверено ") + dateFmt.format(s.completed_ms)) +
            (s.skipped ? tr(" · Skipped — ", " · Пропущено — ") + fmt(s.skipped) : "");
        find("refresh").textContent = copies && data && s?.groups > data.groups ?
            tr("Refresh (+", "Обновить (+") + fmt(s.groups-data.groups) + ")" : tr("Refresh", "Обновить");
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
            const login = el("a", tr("Sign in to Filestash", "Войти в Filestash"));
            login.href = toHref("/login");
            message.replaceChildren(tr("Sign in to the local connection for this library. ", "Войдите в локальное хранилище для этой библиотеки. "), login);
            return;
        }
        if (error.message === "409") {
            // A changed folder selection can invalidate every previous row.
            clearResults();
            resume = null;
            find("report").textContent = "";
        }
        const retry = el("button", error.message === "409" ? tr("Refresh", "Обновить") : tr("Retry", "Повторить"));
        const restart = error.message === "409" || !report || (!data && !slices.size);
        retry.onclick = () => {
            if (restart) return load();
            paused = false;
            message.replaceChildren();
            schedule(request.signal);
            wake();
        };
        message.replaceChildren(error.message === "409" ? tr("The list has changed. ", "Список обновился. ") : tr("Could not load the catalog. ", "Не удалось загрузить данные. "), retry);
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
            {mode:"files", live:1, limit, offset, folder, q:term.value.trim(), order:asc?"asc":"desc", sort, recursive:deep,
                ...(kind === "people" ? {kind:"photo", people:1} : {kind}), ...dateBounds(period), ...filters};
        message.replaceChildren(createElement('<component-icon name="loading"></component-icon>'));
        try {
            const batch = await api(payload, signal);
            if (signal.aborted) return;
            if (!Array.isArray(batch.items) || (batch.more && !(batch.next_offset > offset))) throw new Error("invalid batch");
            if (copies) {
                if (snapshot && batch.snapshot !== snapshot) throw new Error("409");
                snapshot = batch.snapshot;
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
                copies ? (report.completed_ms ? tr("No duplicates found.", "Дубликатов не обнаружено.") : tr("Comparing file contents.", "Идёт сверка содержимого файлов.")) :
                tr("No matching files. Try changing the filters.", "Ничего не найдено. Попробуйте изменить фильтры.");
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
            const options = s?.smart_filters;
            if ((kind === "people" && !options?.person) ||
                (options && Object.keys(filters).some(key => !options[key === "person_name" ? "person" : key]))) {
                paused = true;
                message.textContent = tr("This photo filter is disabled. Reset filters to continue.", "Один из фильтров отключён. Сбросьте фильтры для продолжения.");
                return;
            }
            schedule(signal);
            if (!s) {message.textContent = tr("The list will appear automatically.", "Список появится автоматически.");return;}
            busy = false;
            if (saved && saved.indexed === s.indexed_ms && saved.blocks.length) {
                for (const [p,bytes] of saved.selection) selected.set(p,bytes);
                updateTotal();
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
        b.onclick = () => {
            if (kind === key && !filters.person && !filters.person_name) return;
            delete filters.person;
            delete filters.person_name;
            kind = key;
            load();
        };
        find("kinds").append(b);
    }
    searchHint();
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
    searchButton.onclick = () => {
        showSearch(term.hidden);
        if (!term.hidden) term.focus();
        else if (term.value) {term.value = "";load();}
    };
    page.onkeydown = e => {
        if (e.key !== "Escape" || live.stop()) return;
        if (!dates.hidden) {
            showDates(false);
            periodButton.focus();
            return;
        }
        dropdown(false);
        if (!term.hidden) {
            e.preventDefault();
            searchButton.click();
            searchButton.focus();
        }
    };
    find("files").onclick = () => navigate(folderURL(folder));
    find("feed").onclick = () => {if (copies) navigate(toLibrary(folder, false));};
    find("copies").onclick = () => {if (!copies) navigate(toLibrary(folder, true));};
    find("refresh").onclick = () => load();
    find("all").onclick = () => navigate(toLibrary("", false));
    find("direction").onclick = () => {asc = !asc; load();};
    find("deep").onclick = () => {deep = !deep; load();};
    find("reset").onclick = () => {
        selected.clear();
        for (const section of items.querySelectorAll("section")) updateGroup(section);
        updateTotal();
    };
    items.onchange = e => {
        const box = e.target;
        if (!box.matches("input[data-path]")) return;
        if (box.checked) selected.set(box.dataset.path, Number(box.dataset.bytes));
        else selected.delete(box.dataset.path);
        updateGroup(box.closest("section"));
        updateTotal();
    };
    items.addEventListener("click", e => {
        if (!e.target.closest("a[data-link]") || e.ctrlKey || e.metaKey || !data) return;
        const id = crypto.randomUUID();
        resume = {
            id, url:location.href, indexed:report.indexed_ms, snapshot,
            offset:nextOffset, more, month:previousMonth, top:page.scrollTop,
            selection:[...selected],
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
