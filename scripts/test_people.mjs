// Optional browser smoke test. Run with playwright-core and CHROME_PATH set.
// Uses an isolated context and intercepts all requests. No Filestash login needed.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
const { chromium } = await import(process.env.PLAYWRIGHT_CORE || "playwright-core");
const read = file => readFileSync(new URL("../filestash/windows/" + file, import.meta.url), "utf8");
const js = read("library.js").replace(/^import .*$/gm, "").replace(/^export /gm, "").replaceAll("import.meta.url", "''");
const stubs = `
    const createElement = html => {
        const template = document.createElement("template");
        template.innerHTML = html.trim();
        return template.content.firstElementChild;
    };
    const toolbarIcons = () => ({}), config = (_, fallback) => fallback, settingsGet = x => x;
    const toHref = path => path, gridSize = () => 2, onDestroy = () => {}, setState = () => {};
    const createLink = () => ({}), livePhotos = () => ({stop() {}});
    const createThing = ({view}) => {
        const a = createElement('<a class="component_thing" target="_blank" href="/view"><span class="file-details"><span>file</span></span></a>');
        a.classList.add("view-" + view);
        return a;
    };
`;
const style = `
    body {margin:0;font:16px sans-serif;--color:#222;--bg-color:white;--border:#eee;--light:#666}
    .library {height:100vh;overflow:auto}
    .component_submenu, .component_submenu .action {display:flex;flex-wrap:wrap}
    .component_dropdown {display:none}
    .component_thing {display:block;position:relative;height:60px}
`;
const browser = await chromium.launch({executablePath:process.env.CHROME_PATH});
try {
    const page = await browser.newPage({viewport:{width:375, height:760}});
    page.setDefaultTimeout(4000);
    const errors = [], posts = [], thumbs = [], requests = [];
    page.on("pageerror", e => errors.push(e.message));
    const box = [.1, .1, .2, .3];
    let people = Array.from({length:53}, (_, i) => ({
        id:i+1, count:({0:1,3:3,4:4,5:1})[i] || 2,
        name:({0:"Аня",1:"Лена",2:"Оля",38:"Женя"})[i] || "", cover:"test/a #" + i + ".jpg", box,
    }));
    let disabled = false, gets = 0, reject = false, readOnly = false;
    const similarity = [];
    await page.route("**/*", route => {
        const request = route.request(), url = new URL(request.url()), q = url.searchParams;
        if (url.pathname === "/library") return route.fulfill({contentType:"text/html", body:"<!doctype html><body></body>"});
        if (url.pathname === "/api/files/cat" && q.get("thumbnail") === "true") {
            thumbs.push(q.get("path"));
            return route.fulfill({contentType:"image/svg+xml", body:'<svg width="256" height="192" xmlns="http://www.w3.org/2000/svg"><rect width="256" height="192" fill="teal"/></svg>'});
        }
        if (request.headers()["x-requested-with"] !== "XmlHttpRequest") errors.push("bad header");
        if (q.get("mode") === "status") return route.fulfill({json:{
            files:10, completed_ms:100000, smart_filters:{person:!disabled, description:true},
        }});
        if (q.get("mode") === "people") {
            if (q.has("similar_to")) {
                similarity.push([request.method(), url.pathname, q.get("similar_to")]);
                if (similarity.length === 1) return route.fulfill({status:503, json:{}});
                return route.fulfill({json:{people:[...people].reverse()}});
            }
            gets++;
            if (readOnly) return route.fulfill({status:403, json:{}});
            return route.fulfill({json:{people,truncated:true}});
        }
        if (q.get("mode") === "files") {
            requests.push(Object.fromEntries(q));
            if (q.get("kind") === "video") return route.fulfill({json:{items:[250,125000,3601000,0].map(
                (duration_ms,i) => ({kind:"video",path:i+".mp4",bytes:1,duration_ms})
            )}});
            const face = people.find(group => group.id === Number(q.get("person"))) || people[0];
            return route.fulfill({json:{items:[face.cover,"test/new.jpg"].map(path => ({
                path,bytes:1,kind:"photo",smart:{people:[face]},
            }))}});
        }
        if (url.pathname === "/api/files/library/people" && request.method() === "POST") {
            if (request.headers()["content-type"] !== "application/json") errors.push("bad type");
            const body = request.postDataJSON();
            if (reject) return route.fulfill({status:409, json:{}});
            posts.push(body);
            const source = people.find(group => group.id === body.id);
            if (body.action === "rename") source.name = body.name;
            if (body.action === "cover") source.cover = body.path;
            if (body.action === "merge") people = people.filter(group => group.id !== body.id);
            if (body.action === "merge_many") people = people.filter(group => !body.sources.includes(group.id));
            return route.fulfill({json:{people}});
        }
        errors.push("unexpected request " + url.pathname);
        return route.abort();
    });
    async function mount(suffix) {
        await page.goto("https://filestash.test/library" + suffix);
        await page.addStyleTag({content:style + read("library.css")});
        await page.addScriptTag({content:stubs + js + "\nrenderLibrary(node => document.body.append(node));"});
    }
    await mount("#q=sea");
    const shelf = page.locator("[data-people-shelf]"), modal = page.locator("[data-people-dialog]");
    const button = (scope, name) => scope.getByRole("button",{name, exact:true});
    const click = async (scope, name) => button(scope, name).click();
    await page.waitForSelector(".library-entry");
    assert.equal(gets, 0);
    await page.click('[data-kind="people"]');
    await shelf.locator(".person-card canvas").first().waitFor();
    assert.ok(thumbs.includes("/test/a #0.jpg"));
    assert.ok(thumbs.length < people.length, "offscreen portraits loaded");
    await shelf.getByText("Показана часть", {exact:false}).waitFor();
    const shelfCards = shelf.locator(".person-card");
    const extra = shelf.locator(".people-extra");
    assert.equal(await shelfCards.count(), 6);
    assert.deepEqual(await shelfCards.locator("bdi").allTextContents(), ["Аня","Лена","Оля","Без имени","Без имени","Женя"]);
    assert.deepEqual(await shelfCards.locator("small").allTextContents(), ["1 фото","2 фото","2 фото","3 фото","4 фото","2 фото"]);
    assert.equal(await extra.getAttribute("aria-expanded"), "false");
    assert.match(await extra.textContent(), /47/);
    assert.ok(!thumbs.includes("/test/a #5.jpg"));
    await extra.click();
    assert.equal(await shelfCards.count(), 36);
    assert.equal(await extra.getAttribute("aria-expanded"), "true");
    assert.ok(await shelf.evaluate(node => node.scrollWidth <= node.clientWidth));
    await shelfCards.nth(5).click();
    await button(shelf, "Дать имя").waitFor();
    assert.ok(page.url().includes("person=6"));
    await click(shelf, "Все люди");
    await extra.waitFor();
    assert.equal(await extra.getAttribute("aria-expanded"), "true");
    await extra.click();
    assert.equal(await shelfCards.count(), 6);
    assert.equal(gets, 1);
    await shelf.getByRole("searchbox").fill("АНЯ");
    assert.equal(await extra.isVisible(), false);
    assert.equal(await shelf.locator(".person-card").count(), 1);
    await shelf.locator(".person-card").click();
    await page.waitForSelector(".library-entry");
    assert.equal(requests.at(-1).person, "1");
    assert.equal(requests.at(-1).q, "sea");
    assert.equal(requests.at(-1).people, "1");
    assert.equal(await page.locator(".component_thing").first().getAttribute("target"), "_blank");
    await click(shelf, "Переименовать");
    await modal.getByRole("textbox").fill("🌱".repeat(65));
    await click(modal, "Сохранить");
    assert.match(await modal.getByRole("alert").textContent(), /64 символов/);
    assert.equal(posts.length, 0);
    const name = "<b>Новое имя</b>";
    await modal.getByRole("textbox").fill(name);
    await click(modal, "Сохранить");
    await shelf.getByText(name).waitFor();
    assert.equal(await shelf.locator("b").count(), 0);
    await click(shelf, "Переименовать");
    await modal.getByRole("textbox").fill("");
    await click(modal, "Сохранить");
    await click(shelf, "Дать имя");
    await modal.getByRole("textbox").fill(name);
    await click(modal, "Сохранить");
    await shelf.getByText(name).waitFor();
    await click(page, "На обложку");
    await click(modal, "Сохранить");
    await modal.waitFor({state:"hidden"});
    await click(shelf, "Объединить…");
    await modal.getByRole("searchbox").fill("Лена");
    await modal.locator(".person-card").click();
    assert.deepEqual(await modal.locator("bdi").allTextContents(), [name, "Лена"]);
    await page.keyboard.press("Escape");
    await modal.waitFor({state:"hidden"});
    assert.equal(posts.length, 4);
    await click(shelf, "Объединить…");
    await modal.getByText("Лена").click();
    reject = true;
    await click(modal, "Объединить");
    await modal.getByRole("alert").waitFor();
    assert.equal(posts.length, 4);
    reject = false;
    await click(modal, "Объединить");
    await shelf.getByText("Лена").waitFor();
    assert.deepEqual(posts, [
        {action:"rename",id:1,name}, {action:"rename",id:1,name:""},
        {action:"rename",id:1,name}, {action:"cover",id:1,path:"test/new.jpg"}, {action:"merge",id:1,target:2},
    ]);
    assert.ok(page.url().includes("person=2"));
    assert.equal(gets, 1);
    await click(shelf, "Добавить группы…");
    const options = modal.locator(".people-grid button");
    const chosen = modal.locator('.people-grid [aria-pressed="true"]');
    await modal.getByText("Показан обычный список", {exact:false}).waitFor();
    assert.equal(await options.first().locator("bdi").textContent(), "Оля");
    assert.ok(await button(modal, "Проверить").isDisabled());
    assert.equal(await options.count(), 36);
    assert.equal(await modal.locator(".people-extra").count(), 0);
    assert.equal(await chosen.count(), 0);
    assert.equal(await modal.locator(".people-grid").getByText("Лена").count(), 0);
    await options.evaluateAll(items => items.forEach(item => item.click()));
    await click(modal, "Дальше");
    await options.evaluateAll(items => items.forEach(item => item.click()));
    assert.match(await modal.getByRole("status").textContent(), /50 из 50/);
    assert.ok(await options.last().isDisabled());
    await chosen.first().click();
    assert.ok(await options.last().isEnabled());
    await click(modal, "Отмена");
    await click(shelf, "Добавить группы…");
    const order = button(modal, "Сначала похожие");
    await order.waitFor();
    assert.deepEqual(similarity, Array(2).fill(["GET", "/api/files/library", "2"]));
    assert.equal(await order.getAttribute("aria-pressed"), "true");
    await modal.getByText("Проверьте, что это один человек.", {exact:false}).waitFor();
    assert.equal(await chosen.count(), 0);
    assert.equal(await options.first().locator("bdi").textContent(), "Без имени");
    await modal.getByText("Женя").click();
    await order.click();
    assert.equal(await order.getAttribute("aria-pressed"), "false");
    assert.equal(await options.first().locator("bdi").textContent(), "Оля");
    await order.click();
    assert.equal(await chosen.locator("bdi").textContent(), "Женя");
    await modal.getByText("Женя").click();
    await order.click();
    await modal.getByText("Оля").click();
    await click(modal, "Дальше");
    await modal.getByText("Женя").click();
    await modal.getByRole("searchbox").fill("ОЛЯ");
    assert.equal(await chosen.count(), 1);
    await click(modal, "Проверить");
    assert.deepEqual(await modal.locator("bdi").allTextContents(), ["Лена", "Оля", "Женя"]);
    await modal.locator(".people-destination canvas").waitFor();
    await modal.getByText("Автоматической отмены нет.", {exact:false}).waitFor();
    assert.ok(await modal.evaluate(node => node.scrollWidth <= node.clientWidth));
    await click(modal, "Изменить выбор");
    assert.equal(await order.getAttribute("aria-pressed"), "false");
    assert.equal(similarity.length, 2);
    assert.equal(await chosen.count(), 1);
    await click(modal, "Проверить");
    assert.equal(posts.length, 5);
    reject = true;
    await click(modal, "Объединить");
    await modal.getByRole("alert").waitFor();
    assert.match(await modal.getByRole("alert").textContent(), /Ни одна группа не объединена/);
    reject = false;
    await click(modal, "Объединить");
    await modal.waitFor({state:"hidden"});
    assert.equal(posts.length, 6);
    assert.deepEqual(posts.at(-1), {action:"merge_many",id:2,sources:[3,39]});
    await shelf.getByText("Лена").waitFor();
    assert.ok(page.url().includes("person=2"));
    assert.equal(await page.locator(".library").evaluate(node => node.scrollWidth <= node.clientWidth), true);
    await page.click('[data-kind="video"]');
    await page.waitForSelector(".library-duration");
    assert.deepEqual(await page.locator(".library-duration").allTextContents(), ["0:01", "2:05", "1:00:01"]);
    await page.click("[data-layout]");
    assert.equal(await page.locator(".view-list .library-duration").count(), 3);
    readOnly = true;
    await page.click('[data-kind="people"]');
    await page.waitForSelector(".library-entry .library-person");
    assert.equal(await shelf.isVisible(), false);
    assert.equal(gets, 2);
    disabled = true;
    await page.click("[data-refresh]");
    await page.locator('[data-kind="people"]').waitFor({state:"hidden"});
    disabled = readOnly = false;
    people = people.filter(group => group.id === 6);
    await mount("?direct#kind=people&person=6");
    await button(shelf, "Дать имя").waitFor();
    assert.equal(requests.at(-1).person, "6");
    await click(shelf, "Все люди");
    await shelf.getByText("Пока есть только группы", {exact:false}).waitFor();
    assert.equal(await shelfCards.count(), 0);
    await extra.click();
    assert.equal(await shelfCards.count(), 1);
    people[0].count = 3;
    await page.click("[data-refresh]");
    await shelf.getByText("3 фото").waitFor();
    assert.equal(await extra.count(), 0);
    assert.equal(await shelfCards.count(), 1);
    assert.deepEqual(errors, []);
    console.log("People threshold, direct links, gallery, search, rename, cover, similarity ordering with fallback, pair and bulk merge and duration checks passed.");
} finally {
    await browser.close();
}
