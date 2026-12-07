// Tests for the admin UI (internal/api/ui/app.js), run with `node --test test/ui`.
// app.js is a classic browser script with no build step, so it runs here in a vm context over a small fake DOM.
// The fake DOM throws on every HTML-parsing sink, which turns the "never innerHTML" rule into a test.
import { test, beforeEach } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const SRC_PATH = new URL("../../internal/api/ui/app.js", import.meta.url);
const SRC = readFileSync(SRC_PATH, "utf8");

class Node {}
class Text extends Node {
  constructor(s) { super(); this.data = String(s); }
  get textContent() { return this.data; }
}
const htmlSink = () => { throw new Error("HTML parsing sink used"); };
class El extends Node {
  constructor(tag) {
    super();
    this.tagName = tag.toUpperCase();
    this.children = [];
    this.attrs = {};
    this.dataset = {};
    this.listeners = {};
    this.style = {};
    this.className = "";
    this.hidden = false;
    this.value = "";
    this.disabled = false;
    const cls = new Set();
    this.classList = { add: (c) => cls.add(c), remove: (c) => cls.delete(c), toggle: () => {}, has: (c) => cls.has(c) };
  }
  set innerHTML(_) { htmlSink(); }
  get innerHTML() { return htmlSink(); }
  set outerHTML(_) { htmlSink(); }
  insertAdjacentHTML() { htmlSink(); }
  get textContent() { return this.children.map((c) => c.textContent).join(""); }
  set textContent(v) { this.children = [new Text(v)]; }
  append(...kids) { for (const k of kids) this.children.push(typeof k === "string" ? new Text(k) : k); }
  replaceChildren(...kids) { this.children = []; this.append(...kids); }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
    if (k === "value") this.value = String(v); // as an untouched input's value follows its attribute
  }
  getAttribute(k) { return this.attrs[k] ?? null; }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  focus() {}
  *walk() { for (const c of this.children) if (c instanceof El) { yield c; yield* c.walk(); } }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || new El("div"); }
  querySelectorAll(sel) {
    if (!sel.startsWith(".")) return [];
    return [...this.walk()].filter((e) => e.className.split(" ").includes(sel.slice(1)));
  }
}

let ctx;
const byId = new Map();
const run = (code) => vm.runInContext(code, ctx);

function load() {
  byId.clear();
  const document = {
    documentElement: new El("html"),
    createElement: (t) => new El(t),
    createElementNS: (_, t) => new El(t),
    createTextNode: (s) => new Text(s),
    querySelector: (sel) => {
      if (!byId.has(sel)) byId.set(sel, new El("div"));
      return byId.get(sel);
    },
    querySelectorAll: () => [],
    write: htmlSink,
  };
  ctx = vm.createContext({
    document, Node, URLSearchParams, setTimeout, clearTimeout, console,
    location: { hash: "", origin: "https://memory.example.com" },
    localStorage: { getItem: () => null, setItem: () => {} },
    addEventListener: () => {},
    getComputedStyle: () => ({ getPropertyValue: () => "" }),
    ResizeObserver: class { observe() {} disconnect() {} },
    requestAnimationFrame: () => 0,
    cancelAnimationFrame: () => {},
    confirm: () => true,
    navigator: {},
    innerWidth: 1280,
    innerHeight: 800,
    // The boot calls /admin/api/session; answer 401 so the script lands on the login screen.
    fetch: async () => response(401, {}),
  });
  vm.runInContext(SRC, ctx, { filename: SRC_PATH.pathname });
}

function response(status, body) {
  return { status, ok: status >= 200 && status < 300, json: async () => body };
}

beforeEach(load);

test("no HTML-parsing sink appears in the code", () => {
  const code = SRC.split("\n").filter((l) => !l.trim().startsWith("//")).join("\n");
  for (const sink of ["innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function"]) {
    assert.ok(!code.includes(sink), `app.js uses ${sink}`);
  }
});

test("the boot without a session shows the login form", async () => {
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(byId.get("#app").hidden, true);
  assert.equal(byId.get("#login").hidden, false);
});

test("errorText words the common codes and falls back to the server's message", () => {
  const cases = [
    [409, { code: "conflict", details: { resource: "org" } }, "That org already exists"],
    [409, { code: "conflict" }, "That name already exists"],
    [404, { code: "not_found", details: { resource: "user" } }, "No such user"],
    [404, { code: "not_found" }, "No such item"],
    [401, { code: "unauthorized" }, "Wrong admin token, or the session has ended"],
    [413, { code: "too_large" }, "That is too large to save"],
    [500, { code: "internal", message: "pq: secret detail" }, "The server failed; its log has the details"],
    [400, { code: "invalid", message: "slug must be lowercase" }, "slug must be lowercase"],
    [403, { code: "forbidden" }, "forbidden"],
    [502, undefined, "HTTP 502"],
    [502, "Bad Gateway", "HTTP 502"],
    [400, { message: "no code" }, "HTTP 400"],
  ];
  for (const [status, body, want] of cases) {
    assert.equal(run(`errorText(${status}, ${JSON.stringify(body)})`), want, JSON.stringify(body));
  }
});

test("api returns JSON, null on 204, and throws the worded error otherwise", async () => {
  ctx.fetch = async () => response(200, { ok: 1 });
  assert.deepEqual({ ...(await run(`api("GET", "/x")`)) }, { ok: 1 });

  ctx.fetch = async () => response(204, null);
  assert.equal(await run(`api("DELETE", "/x")`), null);

  ctx.fetch = async () => response(409, { error: { code: "conflict", details: { resource: "workspace" } } });
  await assert.rejects(run(`api("POST", "/x", {})`), { message: "That workspace already exists" });

  ctx.fetch = async () => ({ status: 500, ok: false, json: async () => { throw new SyntaxError("not JSON"); } });
  await assert.rejects(run(`api("GET", "/x")`), { message: "HTTP 500" });
});

test("api sends a JSON body only when there is one", async () => {
  const calls = [];
  ctx.fetch = async (path, init) => { calls.push([path, init]); return response(200, {}); };
  await run(`api("POST", "/admin/api/orgs", { slug: "acme" })`);
  await run(`api("GET", "/admin/api/orgs")`);
  assert.equal(calls[0][1].body, '{"slug":"acme"}');
  assert.equal(calls[0][1].headers["Content-Type"], "application/json");
  assert.equal(calls[0][1].credentials, "same-origin");
  assert.equal(calls[1][1].body, undefined);
  assert.deepEqual({ ...calls[1][1].headers }, {});
});

test("a 401 shows the login form, except from the login call itself", async () => {
  byId.get("#login").hidden = true;
  byId.get("#app").hidden = false;
  ctx.fetch = async () => response(401, { error: { code: "unauthorized" } });
  await assert.rejects(run(`api("GET", "/admin/api/stats")`), (e) => e.constructor.name === "Unauthorized");
  assert.equal(byId.get("#login").hidden, false);
  assert.equal(byId.get("#app").hidden, true);

  byId.get("#login").hidden = true;
  await assert.rejects(run(`api("POST", "/admin/login", { token: "x" })`),
    { message: "Wrong admin token, or the session has ended" });
  assert.equal(byId.get("#login").hidden, true);
});

test("qs drops empty values and encodes the rest", () => {
  assert.equal(run(`qs({})`), "");
  assert.equal(run(`qs({ a: "", b: null, c: undefined, d: false })`), "");
  assert.equal(run(`qs({ org: "acme", days: 30, n: 0 })`), "?org=acme&days=30&n=0");
  assert.equal(run(`qs({ q: "a b&c=d" })`), "?q=a+b%26c%3Dd");
});

test("ago rounds down to the largest unit", () => {
  const at = (sec) => run(`ago(new Date(Date.now() - ${sec * 1000}).toISOString())`);
  assert.equal(at(5), "just now");
  assert.equal(at(90), "1m ago");
  assert.equal(at(2 * 3600 + 5), "2h ago");
  assert.equal(at(3 * 86400), "3d ago");
  assert.equal(at(65 * 86400), "2mo ago");
  assert.equal(at(800 * 86400), "2y ago");
});

test("fmtN shortens only large numbers", () => {
  assert.equal(run(`fmtN(42)`), new Intl.NumberFormat().format(42));
  assert.notEqual(run(`fmtN(25000)`), new Intl.NumberFormat().format(25000));
});

test("niceTicks starts at zero, steps evenly by whole numbers and covers the maximum", () => {
  assert.deepEqual([...run(`niceTicks(0)`)], [0, 1]);
  for (const max of [1, 3, 7, 10, 37, 99, 1000, 12345]) {
    const t = [...run(`niceTicks(${max})`)];
    assert.equal(t[0], 0);
    assert.ok(t[t.length - 1] >= max, `${max}: ${t}`);
    const step = t[1] - t[0];
    assert.ok(Number.isInteger(step) && step >= 1, `${max}: ${t}`);
    t.forEach((v, i) => assert.equal(v, i * step));
  }
});

test("topRounded keeps its radius within the bar", () => {
  assert.equal(run(`topRounded(0, 0, 10, 20, 4)`), "M0,20V4Q0,0 4,0H6Q10,0 10,4V20Z");
  assert.equal(run(`topRounded(0, 0, 2, 20, 4)`), "M0,20V1Q0,0 1,0H1Q2,0 2,1V20Z");
});

test("layers run lowest to highest precedence, and an unknown layer reads as org", () => {
  assert.deepEqual([...run(`LAYERS.map((l) => l.id)`)], ["org", "user", "workspace", "user@workspace"]);
  assert.equal(run(`layerOf("user@workspace").kind`), "user_workspace");
  assert.equal(run(`layerOf("nonsense").id`), "org");
});

test("segbar sizes segments by share and skips empty ones", () => {
  const bar = run(`segbar([[3, "org"], [0, "user"], [1, "workspace"]])`);
  assert.equal(bar.children.length, 2);
  assert.equal(bar.children[0].style.flex, "0.75");
  assert.equal(bar.attrs["aria-label"], "org 3, user 0, workspace 1");
});

test("h sets text, classes, listeners and attributes without parsing HTML", () => {
  ctx.hostile = "<img src=x onerror=alert(1)>";
  const fn = () => {};
  ctx.fn = fn;
  const el = run(`h("button", { class: "btn", text: hostile, onclick: fn, "aria-label": hostile, hidden: false,
    title: null, dataset: { id: "7" }, tabindex: 0, required: true })`);
  assert.equal(el.className, "btn");
  assert.equal(el.textContent, ctx.hostile);
  assert.deepEqual(el.listeners.click, [fn]);
  assert.equal(el.attrs["aria-label"], ctx.hostile);
  assert.equal(el.attrs.tabindex, "0");
  assert.equal(el.attrs.required, "");
  assert.ok(!("hidden" in el.attrs) && !("title" in el.attrs));
  assert.equal(el.dataset.id, "7");

  const nested = run(`h("div", {}, [hostile, [null, false, 3]], h("span", { text: "x" }))`);
  assert.equal(nested.textContent, ctx.hostile + "3x");
  assert.ok(nested.children[0] instanceof Text);
});

const hostileMemory = {
  id: "0190-aaaa", layer: "workspace", scope: "acme/<b>payments</b>", precedence: 3,
  content: "<script>steal()</script> & </textarea><img src=x onerror=alert(1)>",
  key: "<i>k</i>", author: "@<svg onload=x>", tags: ["<a href=javascript:x>", "ok"],
  metadata: { note: "</pre><script>x()</script>" },
  created_at: "2026-12-01T10:00:00Z", updated_at: "2026-12-02T10:00:00Z",
};

test("a memory row shows agent-written text as text", () => {
  ctx.m = hostileMemory;
  const row = run(`memRow(m, () => {})`);
  const text = row.textContent;
  for (const s of [hostileMemory.content, hostileMemory.scope, "key: " + hostileMemory.key,
    "by " + hostileMemory.author, ...hostileMemory.tags]) {
    assert.ok(text.includes(s), `missing ${s}`);
  }
  assert.equal(row.attrs.tabindex, "0");
});

test("the memory drawer shows agent-written text as text, and saves the edited fields", async () => {
  ctx.m = hostileMemory;
  let changed = 0;
  ctx.onChange = () => changed++;
  run(`openDrawer(m, onChange)`);
  const drawer = byId.get("#drawer");
  assert.equal(drawer.hidden, false);
  assert.ok(drawer.textContent.includes(hostileMemory.scope));
  assert.ok(drawer.textContent.includes(hostileMemory.author));
  assert.ok(drawer.textContent.includes(JSON.stringify(hostileMemory.metadata, null, 2)));

  const all = [...drawer.walk()];
  const content = all.find((e) => e.tagName === "TEXTAREA");
  assert.equal(content.value, hostileMemory.content);

  const calls = [];
  ctx.fetch = async (path, init) => { calls.push([path, init]); return response(200, {}); };
  all.find((e) => e.tagName === "INPUT" && e.value === "<a href=javascript:x>, ok").value = " a , , b ";
  await all.find((e) => e.textContent === "Save").listeners.click[0]();
  assert.equal(calls[0][0], "/admin/api/memories/0190-aaaa");
  assert.equal(calls[0][1].method, "PATCH");
  assert.deepEqual(JSON.parse(calls[0][1].body),
    { content: hostileMemory.content, key: hostileMemory.key, tags: ["a", "b"] });
  assert.equal(drawer.hidden, true);
  assert.equal(changed, 1);
});

test("deleting from the drawer asks first and does nothing when refused", async () => {
  ctx.m = hostileMemory;
  const calls = [];
  ctx.fetch = async (path, init) => { calls.push([path, init.method]); return response(204, null); };
  run(`openDrawer(m, () => {})`);
  const del = [...byId.get("#drawer").walk()].find((e) => e.textContent === "Delete");

  ctx.confirm = () => false;
  await del.listeners.click[0]();
  assert.equal(calls.length, 0);

  ctx.confirm = () => true;
  await del.listeners.click[0]();
  assert.deepEqual(calls, [["/admin/api/memories/0190-aaaa", "DELETE"]]);
});

test("a new key's MCP command names the workspace only for keys that need one", () => {
  for (const [kind, owner, want] of [
    ["workspace", "acme/payments", `--header "X-Ginkgo-Workspace: acme/payments"`],
    ["user", "@ana", `--header "X-Ginkgo-Workspace: <org/workspace>"`],
    ["org", "acme", null],
  ]) {
    ctx.k = { kind, owner, name: "laptop" };
    run(`showKey(k, "secret-value")`);
    const text = byId.get("#modal").textContent;
    assert.ok(text.includes("https://memory.example.com/mcp"));
    assert.ok(text.includes(`Authorization: Bearer secret-value`));
    if (want) assert.ok(text.includes(want), kind);
    else assert.ok(!text.includes("X-Ginkgo-Workspace"), kind);
  }
});
