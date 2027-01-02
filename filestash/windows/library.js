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
const kinds = { all: "Все", photo: "Фото", people: "Люди", video: "Видео", document: "Документы", other: "Прочее" };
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
                    <button data-search aria-controls="library-search" ${copies ? "hidden" : ""} title="Поиск" aria-label="Поиск">${icon("MAGNIFYING_GLASS")}</button>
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
                    <button data-period aria-expanded="false" aria-controls="library-dates">Период</button>
                    <button data-direction></button>
                    <button data-deep title="Включая подпапки">С подпапками</button>
                </div>
            </div>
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
                    <small data-geo-credit hidden>Ближайшие города по данным <a target="_blank" rel="noopener noreferrer" href="https://www.geonames.org/">GeoNames</a> (<a target="_blank" rel="noopener noreferrer" href="https://creativecommons.org/licenses/by/4.0/">CC BY 4.0</a>)</small>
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
                <section data-people-shelf class="people-panel" hidden aria-label="Люди"></section>
                <p data-caption hidden></p>
                <div data-items></div>
                <div data-message role="status"></div>
            </div>
        </div>
        <dialog data-people-dialog class="people-panel" aria-labelledby="people-title"></dialog>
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
function validBox(box) {
    if (!Array.isArray(box) || box.length !== 4 || !box.every(Number.isFinite)) return false;
    const [x, y, w, h] = box;
    return x >= 0 && y >= 0 && w > 0 && h > 0 && x + w <= 1.00001 && y + h <= 1.00001;
}
// These coordinates refer to the decoded thumbnail, not its CSS crop.
// Reuse the loaded image. List mode and missing thumbnails stay text-only.
function facePortrait(image, box, edge = 64) {
    if (!image?.naturalWidth || !image.naturalHeight || !validBox(box)) return null;
    const [x, y, w, h] = box;
    const width = image.naturalWidth, height = image.naturalHeight;
    if (w * width < 1 || h * height < 1) return null;
    const side = Math.min(width, height, Math.max(w * width, h * height) * 1.35);
    const left = Math.max(0, Math.min(width - side, (x + w / 2) * width - side / 2));
    const top = Math.max(0, Math.min(height - side, (y + h / 2) * height - side / 2));
    const canvas = el("canvas");
    canvas.width = canvas.height = edge;
    canvas.setAttribute("aria-hidden", "true");
    const context = canvas.getContext("2d");
    if (!context) return null;
    try {
        context.drawImage(image, left, top, side, side, 0, 0, edge, edge);
        return canvas;
    } catch {
        return null;
    }
}

// The directory belongs to the entire library. Folder, date and search
// constraints apply to the photos below it, including the cover picker.
function peopleGallery(find, select, denied) {
    const shelf = find("people-shelf"), dialog = find("people-dialog");
    let directory, signal, selected, sending = false, showSmall = false;
    const portraits = new WeakMap();
    const observer = new IntersectionObserver(entries => {
        for (const {isIntersecting, target} of entries) {
            if (!isIntersecting || !target.isConnected) continue;
            observer.unobserve(target);
            const {cover, box} = portraits.get(target);
            const image = new Image();
            image.decoding = "async";
            image.onload = () => {
                if (!target.isConnected) return;
                const canvas = facePortrait(image, box, 160);
                if (canvas) target.replaceChildren(canvas);
            };
            image.src = toHref("/api/files/cat?path=") + encodeURIComponent("/" + cover) + "&thumbnail=true";
        }
    });
    function clear(node) {
        for (const avatar of node.querySelectorAll(".person-avatar")) observer.unobserve(avatar);
        node.replaceChildren();
    }
    function action(text, handler) {
        const button = el("button", text);
        button.type = "button";
        button.onclick = handler;
        return button;
    }
    function card(group, pick) {
        const node = pick ? action("", () => pick(group)) : el("div");
        node.className = "person-card";
        node.title = group.name || "Без имени";
        const avatar = el("span", [...(group.name || "")][0] || "?");
        avatar.className = "person-avatar";
        avatar.setAttribute("aria-hidden", "true");
        if (group.cover && group.cover === cleanFolder(group.cover) && !group.cover.includes("\\") && validBox(group.box)) {
            portraits.set(avatar, group);
            observer.observe(avatar);
        }
        node.append(avatar, el("bdi", node.title));
        if (Number.isSafeInteger(group.count)) node.append(el("small", fmt(group.count) + " фото"));
        return node;
    }
    const maxSources = 50;
    function picker(node, pick, exclude, chosen, ranking) {
        const search = el("input"), grid = el("div"), pages = el("div");
        pages.className = "people-actions";
        search.type = "search";
        search.placeholder = "Найти по имени";
        search.setAttribute("aria-label", search.placeholder);
        grid.className = "people-grid";
        // Only the shelf folds small unnamed groups. Both merge pickers and
        // direct profile links use the full directory, including singletons.
        const primary = node === shelf ? directory.people.filter(group => group.name || group.count >= 3) : directory.people;
        const extra = directory.people.length - primary.length;
        let similarity, hint;
        if (ranking) {
            hint = el("small");
            if (ranking.result) {
                similarity = action("Сначала похожие", () => {
                    ranking.enabled = !ranking.enabled;
                    search.oninput();
                });
                similarity.className = "people-order";
                node.append(similarity);
            } else hint.textContent = "Не удалось сравнить портреты. Показан обычный список.";
            node.append(hint);
        }
        node.append(search);
        let toggle;
        if (extra) {
            toggle = action("", () => {
                showSmall = !showSmall;
                search.oninput();
            });
            toggle.className = "people-extra";
            node.append(toggle);
        }
        const note = el("small", "Показана часть групп. Выберите нужное лицо на фото в ленте «Люди» ниже.");
        search.oninput = () => {
            const query = search.value.trim().toLowerCase();
            const ranked = ranking?.enabled && ranking.result;
            if (similarity) {
                similarity.setAttribute("aria-pressed", String(ranking.enabled));
                hint.textContent = ranked ? "Похожие портреты в начале. Проверьте, что это один человек." :
                    "Обычный порядок. Отметьте портреты этого человека.";
            }
            note.hidden = !(ranked || directory).truncated;
            if (toggle) {
                toggle.hidden = Boolean(query);
                toggle.textContent = showSmall ? "Скрыть безымянные группы с 1–2 фото" : "Показать ещё " + fmt(extra) + " · 1–2 фото";
                toggle.setAttribute("aria-expanded", String(showSmall));
            }
            const people = ranked ? ranked.people : showSmall ? directory.people : primary;
            const matches = people.filter(group =>
                group.id !== exclude && (group.name || "").toLowerCase().includes(query));
            // Bound the number of canvases even on very large libraries.
            const limit = 36;
            function show(offset) {
                clear(grid);
                grid.scrollTop = 0;
                pages.replaceChildren();
                if (!matches.length) grid.append(el("small", extra && !query ?
                    "Пока есть только группы без имени с одной или двумя фотографиями." : "Нет совпадений"));
                const page = matches.slice(offset, offset + limit);
                function mark() {
                    for (const [i, group] of page.entries()) {
                        const active = chosen.has(group.id);
                        grid.children[i].setAttribute("aria-pressed", String(active));
                        grid.children[i].disabled = !active && chosen.size >= maxSources;
                    }
                }
                const choose = chosen ? group => { pick(group); mark(); } : pick;
                for (const group of page) grid.append(card(group, choose));
                if (chosen) mark();
                if (offset) pages.append(action("Назад", () => show(offset - limit)));
                if (offset + limit < matches.length) pages.append(action("Дальше", () => show(offset + limit)));
                pages.hidden = !pages.childElementCount;
            }
            show(0);
        };
        node.append(grid, pages, note);
        search.oninput();
    }
    function modal(title, content, accept, input) {
        clear(dialog);
        const heading = el("h2", title), error = el("p"), controls = el("div"), form = el("form");
        heading.id = "people-title";
        controls.className = "people-actions";
        error.setAttribute("role", "alert");
        const cancel = action("Отмена", () => dialog.close());
        controls.append(cancel);
        if (accept) {
            const save = el("button", accept);
            save.type = "submit";
            controls.append(save);
        }
        form.onsubmit = async event => {
            event.preventDefault();
            if (!input || sending || signal.aborted) return;
            const body = input();
            if (body.action === "rename" && [...body.name].length > 64) {
                error.textContent = "Имя может содержать до 64 символов.";
                return;
            }
            const current = signal;
            sending = true;
            error.textContent = "";
            form.inert = true;
            form.setAttribute("aria-busy", "true");
            try {
                const res = await fetch(toHref("/api/files/library/people"), {
                    method: "POST", body: JSON.stringify(body), signal: current,
                    credentials: "same-origin", cache: "no-store", redirect: "error",
                    headers: { "X-Requested-With":"XmlHttpRequest", "Content-Type":"application/json" },
                });
                if (!res.ok) throw new Error(String(res.status));
                const data = await res.json();
                if (current.aborted) return;
                directory = readPeople(data);
                dialog.close();
                select(directory.people.find(group => group.id === (body.target || body.id)) ||
                    { id:body.target || body.id, name:body.name });
            } catch (e) {
                if (current.aborted) return;
                if (["401","403"].includes(e.message)) return denied(e);
                if (["400","404","409","422"].includes(e.message)) {
                    error.textContent = ["merge", "merge_many"].includes(body.action) ?
                        "Ни одна группа не объединена. Нельзя объединять лица с одного кадра или из разных версий распознавания. Обновите список и проверьте выбор." :
                        "Изменение отклонено. Проверьте выбор и обновите список.";
                } else error.textContent = "Не удалось подтвердить сохранение. Обновите список перед повторной попыткой.";
            } finally {
                form.inert = false;
                form.removeAttribute("aria-busy");
                sending = false;
            }
        };
        form.append(heading, content, error, controls);
        dialog.append(form);
        if (!dialog.open) dialog.showModal();
        (content.querySelector("input") || cancel).focus();
        dialog.scrollTop = 0;
        return controls;
    }
    function rename(group) {
        const content = el("div"), name = el("input");
        name.type = "text";
        name.value = group.name || "";
        name.setAttribute("aria-label", "Имя");
        name.placeholder = "Имя";
        content.append(card(group), name, el("small", "До 64 символов. Чтобы убрать имя, оставьте поле пустым."));
        modal("Имя человека", content, "Сохранить", () => ({action:"rename", id:group.id, name:name.value.trim()}));
        name.select();
    }
    function merge(source) {
        const content = el("div");
        picker(content, target => {
            const review = el("div"), pair = el("div");
            pair.className = "people-pair";
            const origin = card(source), destination = card(target);
            origin.prepend(el("strong", "Из группы"));
            destination.prepend(el("strong", "В группу"));
            pair.append(origin, el("span", "→"), destination);
            review.append(pair, el("p", "Сохранится группа справа. Объединение затронет всех пользователей. Файлы останутся на месте. Автоматической отмены нет."),
                action("Выбрать другую группу", () => merge(source)));
            modal("Объединить группы?", review, "Объединить", () => ({action:"merge", id:source.id, target:target.id}));
        }, source.id);
        modal("В какую группу перенести фотографии?", content);
    }
    async function mergeMany(target) {
        // Order belongs to this dialog only. Never change the shelf or select a candidate.
        const current = signal, ranking = {enabled:false};
        const loading = el("p", "Сравниваем портреты…");
        modal("Выберите портреты этого же человека", loading);
        const active = () => !current.aborted && dialog.open && dialog.contains(loading);
        try {
            const data = await api({mode:"people", similar_to:target.id}, current);
            if (!active()) return;
            const result = readPeople(data);
            if (result.people.some(group => group.id === target.id)) {
                ranking.result = result;
                ranking.enabled = true;
            }
        } catch (e) {
            if (!active()) return;
            if (["401", "403"].includes(e.message)) return denied(e);
        }
        // Selection survives filtering, paging and review, but never closing the dialog.
        const chosen = new Map();
        function destination() {
            const row = card(target);
            row.classList.add("people-destination");
            row.prepend(el("small", "Останется эта группа"));
            return row;
        }
        function choose() {
            const content = el("div"), count = el("small"), next = action("Проверить", review);
            count.setAttribute("role", "status");
            next.className = "people-next";
            function update() {
                count.textContent = "Выбрано групп — " + chosen.size + " из " + maxSources;
                next.disabled = !chosen.size;
            }
            content.append(destination());
            picker(content, group => {
                if (chosen.has(group.id)) chosen.delete(group.id);
                else if (chosen.size < maxSources) chosen.set(group.id, group);
                update();
            }, target.id, chosen, ranking);
            update();
            const controls = modal("Выберите портреты этого же человека", content);
            controls.prepend(count);
            controls.append(next);
        }
        function review() {
            const content = el("div"), grid = el("div");
            grid.className = "people-grid";
            for (const group of chosen.values()) grid.append(card(group));
            content.append(destination(), el("strong", "Добавится групп — " + chosen.size), grid,
                el("p", "Объединение затронет всех пользователей. Файлы останутся на месте. Автоматической отмены нет."),
                action("Изменить выбор", choose));
            modal("Объединить группы?", content, "Объединить",
                () => ({action:"merge_many", id:target.id, sources:[...chosen.keys()]}));
        }
        choose();
    }
    function profile(group) {
        clear(shelf);
        const controls = el("div");
        controls.className = "people-actions";
        controls.append(action("Все люди", () => select(null)), action(group.name ? "Переименовать" : "Дать имя", () => rename(group)));
        if (directory.people.some(other => other.id !== group.id))
            controls.append(action("Объединить…", () => merge(group)), action("Добавить группы…", () => mergeMany(group)));
        shelf.append(card(group), controls, el("small", "Имя и обложка общие для всех пользователей." +
            (validBox(group.box) ? " Для смены обложки выберите «На обложку» под нужным снимком." : "")));
    }
    function readPeople(data) {
        if (!Array.isArray(data?.people)) throw new Error("invalid directory");
        return {people:data.people.filter(group => Number.isSafeInteger(group?.id) && group.id > 0),
            truncated:Boolean(data.truncated)};
    }
    function reset(forget) {
        if (dialog.open) dialog.close();
        clear(dialog);
        clear(shelf);
        shelf.hidden = true;
        selected = null;
        if (forget) {
            directory = null;
            showSmall = false;
        }
    }
    dialog.oncancel = event => { if (sending) event.preventDefault(); };
    dialog.onclose = () => { if (!dialog.open) clear(dialog); };
    onDestroy(() => { observer.disconnect(); reset(true); });
    return {
        reset,
        async show(id, current) {
            signal = current;
            shelf.hidden = false;
            shelf.textContent = "Загрузка групп…";
            try {
                if (!directory) {
                    const data = await api({mode:"people"}, current);
                    if (current.aborted) return;
                    directory = readPeople(data);
                }
                clear(shelf);
                if (id) {
                    selected = directory.people.find(group => group.id === Number(id));
                    if (selected) profile(selected);
                    else shelf.append(action("Все люди", () => select(null)),
                        el("small", "Этой группы нет в галерее. Доступен только просмотр фотографий."));
                } else if (directory.people.length) {
                    shelf.append(el("h2", "Люди во всей библиотеке"));
                    picker(shelf, select);
                } else shelf.textContent = "Групп пока нет.";
            } catch (e) {
                if (current.aborted) return;
                if (e.message === "401") return denied(e);
                // The directory requires edit access. Keep the read-only feed available.
                if (e.message === "403") shelf.hidden = true;
                else shelf.textContent = "Не удалось загрузить группы. Фотографии с людьми доступны ниже.";
            }
        },
        addCover(strip, person, path) {
            if (person.id !== selected?.id || !validBox(person.box)) return;
            const button = action("На обложку", () => {
                if (!directory || signal.aborted) return;
                const content = el("div");
                content.append(card({...person, cover:path}), el("p", path));
                modal("Сменить обложку?", content, "Сохранить", () => ({action:"cover", id:person.id, path}));
            });
            if (selected.cover === path) {
                button.disabled = true;
                button.textContent = "Обложка";
            }
            strip.append(button);
        },
    };
}

function addDuration(item, file) {
    if (file.kind !== "video" || !Number.isFinite(file.duration_ms) || file.duration_ms <= 0) return;
    const total = Math.max(1, Math.round(file.duration_ms / 1000));
    const parts = [Math.floor(total / 60) % 60, total % 60];
    if (total >= 3600) parts.unshift(Math.floor(total / 3600));
    const badge = el("span", parts.map((value, i) => i ? String(value).padStart(2, "0") : value).join(":"));
    badge.className = "library-duration";
    badge.title = "Длительность видео";
    const label = item.querySelector(".view-list .file-details > span");
    if (label) label.prepend(badge);
    else item.querySelector(".component_thing").append(badge);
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
    let kind = !copies && Object.hasOwn(kinds, initial.get("kind")) ? initial.get("kind") : "all";
    let asc = initial.get("order") === "asc", deep = initial.get("recursive") !== "false";
    let snapshot = "";
    const saved = resume && history.state?.libraryVisit === resume.id && resume.url === location.href ? resume : null;
    resume = null;
    let view = copies ? settingsGet({view:"list"}, "duplicates").view : settingsGet({view:config("default_view","grid")}, "filespage").view;
    let request, debounce, poll, report, data, directoryReady;
    const searchButton = find("search");
    const term = el("input");
    term.type = "search";
    term.name = "q";
    term.id = "library-search";
    function searchHint(status) {
        const options = status?.smart_filters || {};
        const fields = ["Имя файла"];
        if (options.description) fields.push("описание фото");
        if (options.person) fields.push("человек");
        if (options.place) fields.push("место");
        term.placeholder = fields.length > 1 ? fields.join(", ") : "Поиск по имени или пути";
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
    const unnamedPerson = "Человек";
    let selectedPerson;
    const gallery = copies ? null : peopleGallery(find, group => {
        const next = {...filters};
        delete next.person_name;
        delete next.person;
        selectedPerson = null;
        if (group) {
            next.person = String(group.id);
            selectedPerson = { id:next.person, label:group.name || unnamedPerson };
        }
        filterPhotos(next);
    }, failed);
    function labelFilter(clear, label, portrait) {
        clear.replaceChildren(label + " ×");
        if (portrait) clear.prepend(portrait);
        clear.title = "Снять фильтр " + label;
        clear.setAttribute("aria-label", clear.title);
    }
    function syncPhotos(q) {
        const chips = find("photo-labels");
        chips.replaceChildren();
        if (selectedPerson?.id !== filters.person) selectedPerson = null;
        for (const [key, value] of Object.entries(filters)) {
            q.set(key, value);
            const label = key === "similar" ? "Похожие на " + value.split("/").pop() :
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
                (Number.isFinite(data.altitude) ? " · " + Math.round(data.altitude) + " м" : "")));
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
            if (portraits && filters.person === id) gallery.addCover(portraits, person, file.path);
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
        if (data.similar) addChip("similar", file.path, "Похожие");
        if (!info.childElementCount) return;
        if (!hasDetails) {
            info.className = "library-info";
            item.append(info);
            return;
        }
        const cover = [data.city, data.country].filter(Boolean).join(", ") ||
            (!portraits && faces.length ? "Люди на фото" : "О снимке");
        details.append(el("summary", cover), info);
        item.append(details);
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
                addDuration(item, file);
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
            request.abort();
            gallery?.reset(true);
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
            request.abort();
            gallery?.reset(true);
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
            {mode:"files", live:1, limit, offset, folder, q:term.value.trim(), order:asc?"asc":"desc", sort, recursive:deep,
                ...(kind === "people" ? {kind:"photo", people:1} : {kind}), ...dateBounds(period), ...filters};
        message.replaceChildren(createElement('<component-icon name="loading"></component-icon>'));
        try {
            const [batch] = await Promise.all([api(payload, signal), directoryReady]);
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
        gallery?.reset(kind !== "people");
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
                message.textContent = "Один из фильтров отключён. Сбросьте фильтры для продолжения.";
                return;
            }
            schedule(signal);
            if (!s) {message.textContent = "Список появится автоматически.";return;}
            // Fetch the directory and the first photo batch concurrently.
            directoryReady = kind === "people" ? gallery.show(filters.person, signal) : null;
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
        if (e.key !== "Escape" || e.target.closest("dialog, .people-panel") || live.stop()) return;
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
    const cleanup = copies ? duplicateCleanup(find, items, () => snapshot, load) : null;
    if (!copies) find("refresh").onclick = () => { gallery.reset(true); load(); };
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
