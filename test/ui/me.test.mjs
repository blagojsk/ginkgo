// Tests for the user view (internal/api/ui/lib.js, then internal/api/app/me.js), run with `node --test test/ui`.
import { test, beforeEach } from "node:test";
import assert from "node:assert/strict";
import { response, loadPage, source, codeOnly, SINKS } from "./dom.mjs";

const KEY = "gk_" + "k".repeat(43);
let ctx, byId, writes, run;
beforeEach(() => {
  ({ ctx, byId, writes, run } = loadPage(["internal/api/ui/lib.js", "internal/api/app/me.js"]));
});
const tick = () => new Promise((r) => setTimeout(r, 0));

// A fake server: records each call and answers from routes, keyed "METHOD path" (path without the query).
function serve(routes) {
  const calls = [];
  ctx.fetch = async (url, init) => {
    calls.push({ url, method: init.method, body: init.body, credentials: init.credentials });
    const route = routes[`${init.method} ${url.split("?")[0]}`];
    const [status, body] = typeof route === "function" ? route(url) : route || [404, {}];
    return response(status, body);
  };
  return calls;
}

const me = { user: "ana", key_name: "laptop", orgs: { acme: "owner" },
  workspaces: { "acme/payments": "writer", "~/notes": "writer" } };

const hostile = {
  id: "0190-bbbb", layer: "user@workspace", scope: "@ana in acme/<b>payments</b>", precedence: 4,
  content: "<script>steal()</script> & </pre><img src=x onerror=alert(1)>",
  key: "<i>k</i>", author: "@<svg onload=x>", tags: ["<a href=javascript:x>", "ok"],
  metadata: { note: "</pre><script>x()</script>" }, shadows: 2, promoted_from: "<u>p</u>",
  created_at: "2026-12-01T10:00:00Z", updated_at: "2026-12-02T10:00:00Z",
};

const mem = (id, layer, scope, tags = [], created_at = new Date().toISOString()) =>
  ({ id, layer, scope, tags, content: "c" + id, created_at, updated_at: created_at, precedence: 1, metadata: {} });

test("no HTML-parsing sink, and no web storage or cookie access, appears in the code", () => {
  const code = codeOnly(source("internal/api/app/me.js").code);
  for (const sink of SINKS) assert.ok(!code.includes(sink), `me.js uses ${sink}`);
  for (const store of ["localStorage", "sessionStorage", "document.cookie", "indexedDB"]) {
    assert.ok(!code.includes(store), `me.js uses ${store}`);
  }
});

test("the boot without a session shows the sign-in form", async () => {
  await tick();
  assert.equal(byId.get("#app").hidden, true);
  assert.equal(byId.get("#login").hidden, false);
});

test("signing in sends the key once, to /app/login, then reads through /app/api and keeps nothing", async () => {
  const calls = serve({
    "POST /app/login": [200, { ok: true }],
    "GET /app/api/v1/me": [200, me],
    "GET /app/api/v1/memories": [200, { memories: [mem("1", "user", "@ana")] }],
  });
  byId.get("#key").value = "  " + KEY + "\n";
  await byId.get("#login-form").listeners.submit[0]({ preventDefault() {}, target: byId.get("#login-form") });
  await tick();

  assert.equal(calls[0].url, "/app/login");
  assert.equal(calls[0].method, "POST");
  assert.deepEqual(JSON.parse(calls[0].body), { key: KEY });
  assert.equal(byId.get("#key").value, "");
  for (const c of calls.slice(1)) {
    assert.ok(c.url.startsWith("/app/api/v1/"), c.url);
    assert.equal(c.credentials, "same-origin");
    assert.ok(!(c.body || "").includes(KEY) && !c.url.includes(KEY));
  }
  assert.equal(calls.filter((c) => (c.body || "").includes(KEY)).length, 1);
  assert.deepEqual(writes, []);
  assert.ok(!JSON.stringify(run("state")).includes(KEY));
  assert.equal(byId.get("#app").hidden, false);
  assert.equal(byId.get("#login").hidden, true);
  assert.equal(byId.get("#who").textContent, "@ana");
  assert.equal(byId.get("#who-via").textContent, 'via key "laptop"');
});

test("a refused sign-in says why and stays on the form", async () => {
  for (const [status, body, want] of [
    [401, { error: { code: "unauthorized" } }, "Wrong or revoked key, or the session has ended"],
    [403, { error: { code: "forbidden", message: "sign in with a user key; org keys have no personal memory" } },
      "sign in with a user key; org keys have no personal memory"],
  ]) {
    serve({ "POST /app/login": [status, body] });
    byId.get("#login").hidden = false;
    byId.get("#key").value = KEY;
    await byId.get("#login-form").listeners.submit[0]({ preventDefault() {}, target: byId.get("#login-form") });
    assert.equal(byId.get("#login-error").textContent, want);
    assert.equal(byId.get("#login").hidden, false);
    assert.equal(byId.get("#key").value, "");
  }
  assert.deepEqual(writes, []);
});

test("a 401 from the API ends the session view", async () => {
  byId.get("#login").hidden = true;
  byId.get("#app").hidden = false;
  run(`state.me = { user: "ana" }`);
  serve({});
  ctx.fetch = async () => response(401, { error: { code: "unauthorized" } });
  await assert.rejects(run(`api("GET", API + "/me")`), (e) => e.constructor.name === "Unauthorized");
  assert.equal(byId.get("#login").hidden, false);
  assert.equal(byId.get("#app").hidden, true);
  assert.equal(run("state.me"), null);
});

test("signing out drops the session on the server and shows the form", async () => {
  const calls = serve({ "POST /app/logout": [204, null] });
  byId.get("#app").hidden = false;
  await byId.get("#logout").listeners.click[0]();
  assert.deepEqual(calls.map((c) => `${c.method} ${c.url}`), ["POST /app/logout"]);
  assert.equal(byId.get("#login").hidden, false);
  assert.equal(byId.get("#app").hidden, true);
});

test("the list spans every workspace with all=true, or one workspace as an agent there sees it", () => {
  assert.equal(run(`listQuery({ q: "", workspace: "", layer: "", tag: "" }, "")`), "?all=true&limit=50");
  assert.equal(run(`listQuery({ q: "", workspace: "acme/payments", layer: "user@workspace", tag: "x" }, "id9")`),
    "?workspace=acme%2Fpayments&layer=user%40workspace&tag=x&limit=50&before=id9");
  assert.equal(run(`listQuery({ q: "tabs", workspace: "", layer: "", tag: "" }, "id9")`), "?q=tabs&all=true&limit=50");
});

test("the snapshot pages back with before, and says when it stopped at the cap", async () => {
  let n = 0;
  const calls = serve({ "GET /app/api/v1/memories": () => {
    n++;
    return [200, { memories: Array.from({ length: n < 3 ? 100 : 7 }, (_, i) => mem(`${n}-${i}`, "user", "@ana")) }];
  } });
  const snap = await run(`snapshot(true)`);
  assert.equal(snap.memories.length, 207);
  assert.equal(snap.truncated, false);
  assert.deepEqual(calls.map((c) => c.url), [
    "/app/api/v1/memories?all=true&limit=100",
    "/app/api/v1/memories?all=true&limit=100&before=1-99",
    "/app/api/v1/memories?all=true&limit=100&before=2-99",
  ]);

  serve({ "GET /app/api/v1/memories": [200, { memories: Array.from({ length: 100 }, (_, i) => mem(i, "user", "@ana")) }] });
  const full = await run(`snapshot(true)`);
  assert.equal(full.memories.length, 1000);
  assert.equal(full.truncated, true);
});

test("summarize counts by layer, scope, tag and day", () => {
  const now = new Date(2026, 11, 7, 12);
  ctx.now = now;
  ctx.ms = [
    mem("1", "org", "acme", ["style"], new Date(2026, 11, 7, 9).toISOString()),
    mem("2", "user", "@ana", ["style", "go"], new Date(2026, 11, 6, 9).toISOString()),
    mem("3", "workspace", "acme/payments", ["go"], new Date(2026, 11, 6, 10).toISOString()),
    mem("4", "user@workspace", "@ana in acme/payments", ["go"], new Date(2026, 9, 1).toISOString()),
    mem("5", "user@workspace", "@ana in ~/notes", [], new Date(2026, 11, 7, 11).toISOString()),
  ];
  const sum = run(`summarize(ms, 30, now)`);
  assert.equal(sum.total, 5);
  assert.equal(sum.last24h, 2);
  assert.deepEqual({ ...sum.layers }, { org: 1, user: 1, workspace: 1, user_workspace: 2 });
  assert.deepEqual([...sum.tags].map((t) => `${t.tag}:${t.count}`), ["go:3", "style:2"]);
  const scopes = Object.fromEntries(sum.scopes.map((r) => [r.label, r]));
  assert.equal(scopes["@ana in acme/payments"].workspace, "acme/payments");
  assert.equal(scopes["@ana in ~/notes"].workspace, "~/notes");
  assert.equal(scopes["acme/payments"].workspace, "acme/payments");
  assert.equal(scopes["acme"].workspace, "");
  assert.equal(sum.daily.length, 30);
  assert.equal(sum.daily[29].day, "2026-12-07");
  assert.deepEqual([sum.daily[29].org, sum.daily[29].user_workspace, sum.daily[28].user, sum.daily[28].workspace],
    [1, 1, 1, 1]);
  assert.equal(sum.daily.reduce((a, d) => a + d.user_workspace, 0), 1); // the October one is outside the window
});

test("a memory row and the drawer show agent-written text as text, and the drawer has no write controls", () => {
  ctx.m = hostile;
  const row = run(`memRow(m)`);
  for (const s of [hostile.content, hostile.scope, "key: " + hostile.key, "by " + hostile.author, "overrides 2",
    ...hostile.tags]) {
    assert.ok(row.textContent.includes(s), `row is missing ${s}`);
  }
  run(`openDrawer(m)`);
  const drawer = byId.get("#drawer");
  assert.equal(drawer.hidden, false);
  for (const s of [hostile.content, hostile.scope, hostile.author, hostile.key, hostile.promoted_from,
    JSON.stringify(hostile.metadata, null, 2), "Only you can read this memory."]) {
    assert.ok(drawer.textContent.includes(s), `drawer is missing ${s}`);
  }
  const all = [...drawer.walk()];
  assert.ok(!all.some((e) => ["TEXTAREA", "INPUT", "FORM"].includes(e.tagName)));
  assert.deepEqual(all.filter((e) => e.tagName === "BUTTON").map((e) => e.textContent), ["Close"]);
});

test("the drawer by id reads the memory through the API", async () => {
  const calls = serve({ "GET /app/api/v1/memories/a%20b": [200, hostile] });
  await run(`openDrawerById("a b")`);
  assert.equal(calls[0].url, "/app/api/v1/memories/a%20b");
  assert.ok(byId.get("#drawer").textContent.includes(hostile.content));
});

test("graphData filters by layer, caps the count and counts tags", () => {
  ctx.ms = [mem("1", "user", "@ana", ["a"]), mem("2", "org", "acme", ["a", "b"]), mem("3", "user", "@ana", ["b"])];
  const all = run(`graphData(ms, "", 2)`);
  assert.deepEqual([...all.memories].map((m) => m.id), ["1", "2"]);
  assert.equal(all.truncated, true);
  assert.deepEqual([...all.tags].map((t) => `${t.tag}:${t.count}`), ["a:2", "b:1"]);
  assert.equal(all.memories[0].snippet, "c1");
  const users = run(`graphData(ms, "user", 300)`);
  assert.deepEqual([...users.memories].map((m) => m.id), ["1", "3"]);
  assert.equal(users.truncated, false);
});

test("the overview renders from the snapshot without touching storage", async () => {
  serve({ "GET /app/api/v1/memories": [200, { memories: [hostile, mem("2", "org", "acme", ["x"])] }] });
  run(`state.me = ${JSON.stringify(me)}`);
  await run(`route()`);
  const text = byId.get("#view").textContent;
  assert.ok(text.includes("Memories written per day"), text.slice(0, 200));
  assert.ok(text.includes("Where they live"));
  assert.ok(!text.includes("null") && !text.includes("undefined"), text);
  assert.deepEqual(writes, []);
});

test("the sign-in form offers the server's providers for /app", async () => {
  ctx.fetch = async (url, init) => {
    assert.equal(url, "/auth/providers");
    assert.equal(init.credentials, "same-origin");
    return response(200, { providers: [{ name: "github", title: "GitHub" }] });
  };
  await run(`showProviders("app", "Use an API key instead")`);
  const [github] = byId.get("#providers").children;
  assert.equal(github.getAttribute("href"), "/auth/github/start?to=app");
  assert.equal(byId.get("#key-login").hidden, true);
  assert.equal(byId.get("#login-alt").children[1].textContent, "Use an API key instead");
});

test("the connect view gives the endpoint and the steps, by whether the server offers sign-in", async () => {
  run(`state.me = ${JSON.stringify(me)}`);
  for (const [providers, want, not] of [
    [[{ name: "google", title: "Google" }], "Sign in", "Use an API key"],
    [null, "Use an API key", "Sign in"],
  ]) {
    ctx.fetch = async (url) => providers ? response(200, { providers }) : response(404, {});
    await run(`connect(document.querySelector("#view"))`);
    const text = byId.get("#view").textContent;
    assert.ok(text.includes("/plugin install ginkgo --marketplace blagojsk/ginkgo"));
    assert.ok(text.includes("https://memory.example.com/mcp"));
    assert.ok(text.includes("ginkgo workspace: acme/payments"));
    assert.ok(text.includes(want) && !text.includes(not), want);
    assert.equal(text.includes("Authorization: Bearer <your key>"), !providers);
  }
});

test("a copy button copies its text and says so", async () => {
  const copied = [];
  ctx.navigator.clipboard = { writeText: async (t) => { copied.push(t); } };
  const btn = run(`copyBtn("https://memory.example.com/mcp")`);
  const target = { textContent: "Copy" };
  await btn.listeners.click[0]({ target });
  assert.deepEqual(copied, ["https://memory.example.com/mcp"]);
  assert.equal(target.textContent, "Copied");
  ctx.navigator.clipboard = { writeText: async () => { throw new Error("denied"); } };
  await btn.listeners.click[0]({ target: {} });
  assert.equal(byId.get("#toast").textContent, "Copy failed; select the text instead");
});

test("an empty overview points to connecting an agent", async () => {
  run(`state.me = ${JSON.stringify(me)}`);
  ctx.fetch = async () => response(200, { memories: [] });
  await run(`overview(document.querySelector("#view"))`);
  const cta = byId.get("#view").querySelector(".cta");
  assert.ok(cta.textContent.includes("No memories yet"));
  assert.ok([...cta.walk()].some((e) => e.tagName === "A" && e.getAttribute("href") === "#/connect"));
});
