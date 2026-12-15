// ginkgo: a user's own view of their memories, every layer they can read. No framework, no build step.
// The API key is swapped for an HttpOnly session cookie at sign-in and is never kept: not in a variable, not in
// localStorage or sessionStorage. Reads go to /app/api/v1, the agent API, so the server's access rules apply as is.
// SECURITY: memory content, tags, metadata and names are written by agents.
// Everything here builds DOM with createElement/textContent (h() in lib.js); never innerHTML.
"use strict";

page.signIn = showLogin;
page.unauthorized = "Wrong or revoked key, or the session has ended";

const API = "/app/api/v1";
const PAGE = 100; // the API's largest page
const SNAPSHOT_PAGES = 10; // the overview and the graph read at most the newest 1,000 memories

const state = {
  me: null, // GET /v1/me
  snap: null, // { memories, truncated }: newest first
  mem: { q: "", workspace: "", layer: "", tag: "" },
  graph: { layer: "", n: 300 },
};

// ------------------------------------------------------------------ shell --
function showLogin() {
  state.me = null;
  state.snap = null;
  closeDrawer();
  $("#app").hidden = true;
  $("#login").hidden = false;
  $("#key").focus();
}

async function start() {
  try {
    state.me = await api("GET", API + "/me");
  } catch (e) {
    if (e instanceof Unauthorized) return;
    throw e;
  }
  $("#who").textContent = "@" + state.me.user;
  // Browser sign-ins share one credential with this name (auth.SignIn); a key keeps the name it was given.
  $("#who-via").textContent = state.me.key_name === "browser sign-in"
    ? "via Google or GitHub" : `via key "${state.me.key_name}"`;
  $("#login").hidden = true;
  $("#app").hidden = false;
  route();
}

$("#login-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const btn = ev.target.querySelector("button");
  btn.disabled = true;
  $("#login-error").textContent = "";
  const body = { key: $("#key").value.trim() };
  $("#key").value = ""; // the key leaves with this request and nowhere else
  try {
    await api("POST", "/app/login", body);
    await start();
  } catch (e) {
    $("#login-error").textContent = e.message;
  } finally {
    btn.disabled = false;
  }
});

showProviders("app", "Use an API key instead");

$("#logout").addEventListener("click", async () => {
  await api("POST", "/app/logout").catch(() => {});
  showLogin();
});

const views = { overview, memories, graph, connect };
const titles = { overview: "My memories", memories: "Memories", graph: "Memory graph", connect: "Connect an agent" };
let teardown = null;

function route() {
  const [path] = location.hash.slice(2).split("?");
  const name = views[path] ? path : "overview";
  document.querySelectorAll(".sidebar nav a").forEach((a) => a.classList.toggle("active", a.dataset.view === name));
  $("#view-title").textContent = titles[name];
  if (teardown) { teardown(); teardown = null; }
  tip.hide();
  const view = $("#view");
  view.classList.add("loading");
  return views[name](view)
    .catch((e) => {
      if (!(e instanceof Unauthorized)) view.replaceChildren(h("div", { class: "card error", text: e.message }));
    })
    .finally(() => view.classList.remove("loading"));
}
addEventListener("hashchange", route);
addEventListener("keydown", (e) => { if (e.key === "Escape") closeDrawer(); });

function browse(filter) {
  state.mem = { q: "", workspace: "", layer: "", tag: "", ...filter };
  if (location.hash === "#/memories") route(); else location.hash = "#/memories";
}

// --------------------------------------------------------------- snapshot --
// The newest memories the caller can reach, every layer and workspace, paged with `before`.
async function snapshot(fresh) {
  if (state.snap && !fresh) return state.snap;
  const memories = [];
  let before = "", truncated = false;
  for (let i = 0; i < SNAPSHOT_PAGES; i++) {
    const data = await api("GET", API + "/memories" + qs({ all: true, limit: PAGE, before }));
    memories.push(...data.memories);
    if (data.memories.length < PAGE) break;
    before = data.memories[data.memories.length - 1].id;
    truncated = i === SNAPSHOT_PAGES - 1;
  }
  state.snap = { memories, truncated };
  return state.snap;
}

const dayKey = (d) =>
  `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;

// The workspace a scope belongs to: "acme/payments" for both "acme/payments" and "@ana in acme/payments".
function scopeWorkspace(m) {
  if (m.layer === "workspace") return m.scope;
  if (m.layer === "user@workspace") return m.scope.slice(m.scope.indexOf(" in ") + 4);
  return "";
}

// Counts for the overview: per layer, per scope, per tag, and per day over the last `days` days.
function summarize(ms, days = 30, now = new Date()) {
  const layers = Object.fromEntries(LAYERS.map((l) => [l.kind, 0]));
  const scopes = new Map(), tags = new Map(), byDay = new Map();
  for (let i = days - 1; i >= 0; i--) {
    const d = new Date(now.getFullYear(), now.getMonth(), now.getDate() - i);
    byDay.set(dayKey(d), { day: dayKey(d), ...Object.fromEntries(LAYERS.map((l) => [l.kind, 0])) });
  }
  let last24h = 0;
  for (const m of ms) {
    const kind = layerOf(m.layer).kind;
    layers[kind]++;
    const id = m.layer + " " + m.scope;
    if (!scopes.has(id)) {
      scopes.set(id, { label: m.scope, count: 0, kind, layer: m.layer, workspace: scopeWorkspace(m) });
    }
    scopes.get(id).count++;
    for (const t of m.tags) tags.set(t, (tags.get(t) || 0) + 1);
    const created = new Date(m.created_at);
    const day = byDay.get(dayKey(created));
    if (day) day[kind]++;
    if (now - created < 86400000) last24h++;
  }
  const desc = (a, b) => b.count - a.count || (a.label || a.tag).localeCompare(b.label || b.tag);
  return {
    total: ms.length, last24h, layers,
    scopes: [...scopes.values()].sort(desc),
    tags: [...tags].map(([tag, count]) => ({ tag, count })).sort(desc).slice(0, 12),
    daily: [...byDay.values()],
  };
}

// --------------------------------------------------------------- overview --
async function overview(view) {
  const snap = await snapshot(true);
  const sum = summarize(snap.memories);
  const L = sum.layers;
  const mine = L.user + L.user_workspace, shared = L.org + L.workspace;
  const nWs = Object.keys(state.me.workspaces || {}).length, nOrgs = Object.keys(state.me.orgs || {}).length;

  const tile = (label, value, sub, hero) =>
    h("div", { class: "tile" + (hero ? " hero" : "") },
      h("div", { class: "label", text: label }), h("div", { class: "value", text: fmtN(value) }),
      sub ? h("div", { class: "sub", text: sub }) : null);
  const legend = () => h("div", { class: "legend" },
    LAYERS.map((l) => h("span", {}, h("i", { class: "key k-" + l.kind }), l.label)));

  const dailyCard = h("div", { class: "card" },
    h("div", { class: "card-head" },
      h("div", {}, h("h2", { text: "Memories written per day" }),
        h("p", { class: "muted small", text: "Last 30 days, by layer" })),
      legend()),
    h("div", { class: "chart-host" }),
    dailyTable(sum.daily));

  const layersCard = h("div", { class: "card" },
    h("div", { class: "card-head" }, h("div", {}, h("h2", { text: "Layers" }),
      h("p", { class: "muted small", text: "Lowest to highest precedence · click to browse" }))),
    h("div", { class: "split" },
      segbar(LAYERS.map((l) => [L[l.kind], l.kind])),
      h("table", {}, h("tbody", {}, LAYERS.map((l) => h("tr", { class: "link-row", tabindex: 0,
        onclick: () => browse({ layer: l.id }), onkeydown: (e) => { if (e.key === "Enter") browse({ layer: l.id }); } },
        h("td", {}, h("span", { class: "badge " + l.kind, text: l.label })),
        h("td", { class: "muted small", text: PERSONAL.has(l.kind) ? "only you" : l.desc }),
        h("td", { class: "num", text: nf.format(L[l.kind]) })))))));

  const scopesCard = h("div", { class: "card" },
    h("div", { class: "card-head" }, h("div", {}, h("h2", { text: "Where they live" }),
      h("p", { class: "muted small", text: "Memories per scope, colored by layer · click to browse" }))),
    h("div", { class: "scopes-host" }));
  const tagsCard = h("div", { class: "card" },
    h("div", { class: "card-head" }, h("div", {}, h("h2", { text: "Top tags" }),
      h("p", { class: "muted small", text: "Every layer you can read · click to browse" }))),
    h("div", { class: "tags-host" }));

  view.replaceChildren();
  append(view, [
    snap.truncated
      ? h("div", { class: "note", text: `Counting your newest ${nf.format(sum.total)} memories only.` }) : null,
    sum.total ? null : h("div", { class: "card cta" }, h("div", {},
      h("h2", { text: "No memories yet" }),
      h("p", { class: "muted small", text: "Connect an agent and it will start remembering as you work." })),
      h("a", { class: "btn btn-primary", href: "#/connect", text: "Connect an agent" })),
    h("div", { class: "tiles" },
      tile("Memories", sum.total, `${nf.format(sum.last24h)} in the last 24 h`, true),
      tile("Personal", mine, "user and user @ workspace: only you"),
      tile("Shared", shared, "org and workspace layers"),
      tile("Workspaces", nWs),
      tile("Organizations", nOrgs)),
    h("div", { class: "grid-2" }, dailyCard, layersCard),
    h("div", { class: "grid-2" }, scopesCard, tagsCard)]);

  const draw = () => {
    columnChart($(".chart-host", dailyCard), sum.daily);
    barList($(".scopes-host", scopesCard), sum.scopes.slice(0, 12),
      (r) => browse({ layer: r.layer, workspace: r.workspace }), "No memories yet");
    tagBars($(".tags-host", tagsCard), sum.tags, (tag) => browse({ tag }));
  };
  draw();
  const ro = new ResizeObserver(debounce(draw, 60));
  ro.observe(dailyCard);
  teardown = () => ro.disconnect();
}

// --------------------------------------------------------------- memories --
// Without a workspace the list spans everything the caller can reach (all=true). In a workspace it is what an
// agent working there recalls, where a keyed memory hides lower layers' memories with the same key.
function listQuery(f, before) {
  return qs({ q: f.q, all: !f.workspace, workspace: f.workspace, layer: f.layer, tag: f.tag, limit: 50,
    before: f.q ? "" : before });
}

async function memories(view) {
  const f = state.mem;
  const wsPaths = Object.keys(state.me.workspaces || {}).sort();
  if (f.workspace && !wsPaths.includes(f.workspace)) wsPaths.push(f.workspace);
  const search = h("input", { type: "search", placeholder: "Search my memories…", value: f.q,
    "aria-label": "Search" });
  const wsSel = h("select", { "aria-label": "Workspace" }, h("option", { value: "", text: "Every workspace" }),
    wsPaths.map((p) => h("option", { value: p, text: p, selected: f.workspace === p })));
  const layerSel = h("select", { "aria-label": "Layer" }, h("option", { value: "", text: "Every layer" }),
    LAYERS.map((l) => h("option", { value: l.id, text: l.label, selected: f.layer === l.id })));
  const tag = h("input", { type: "text", placeholder: "Tag", value: f.tag, "aria-label": "Tag", size: 12 });
  const note = h("div", { class: "note" });
  const list = h("div", { class: "mem-list" });
  const more = h("div", { class: "more" });
  const count = h("span", { class: "muted small" });

  let cursor = "";
  async function load(reset) {
    if (reset) cursor = "";
    note.textContent = f.workspace
      ? `What an agent in ${f.workspace} recalls: your org's layer, your global layer, the workspace and your ` +
        "notes in it. A keyed memory hides lower layers' memories with the same key."
      : "Everything you can read, in every workspace. Personal layers are yours alone: no other user, and no " +
        "operator screen, shows them.";
    const data = await api("GET", API + "/memories" + listQuery(f, cursor));
    if (reset) list.replaceChildren();
    for (const m of data.memories) list.append(memRow(m));
    if (!list.children.length) list.append(h("div", { class: "empty", text: "No memories match" }));
    count.textContent = `${list.querySelectorAll(".mem").length} shown`;
    cursor = data.memories.length ? data.memories[data.memories.length - 1].id : "";
    more.replaceChildren(!f.q && data.memories.length === 50
      ? h("button", { class: "btn", text: "Load more", onclick: () => load(false) }) : "");
  }
  const reload = () => {
    view.classList.add("loading");
    return load(true).catch((e) => toast(e.message)).finally(() => view.classList.remove("loading"));
  };
  search.addEventListener("input", debounce(() => { f.q = search.value.trim(); reload(); }, 220));
  wsSel.addEventListener("change", () => { f.workspace = wsSel.value; reload(); });
  layerSel.addEventListener("change", () => { f.layer = layerSel.value; reload(); });
  tag.addEventListener("input", debounce(() => { f.tag = tag.value.trim(); reload(); }, 300));

  view.replaceChildren(note, h("div", { class: "filters" }, search, wsSel, layerSel, tag, count),
    h("div", { class: "card" }, list, more));
  await load(true);
}

function memRow(m) {
  const L = layerOf(m.layer);
  const tags = m.tags.map((t) => h("span", { class: "chip", text: t, onclick: (e) => {
    e.stopPropagation(); browse({ tag: t }); } }));
  return h("div", { class: "mem", tabindex: 0, onclick: () => openDrawer(m),
    onkeydown: (e) => { if (e.key === "Enter") openDrawer(m); } },
    h("div", { class: "mem-text", text: m.content }),
    h("div", { class: "mem-time", title: dateTimeFmt.format(new Date(m.created_at)), text: ago(m.created_at) }),
    h("div", { class: "mem-meta" },
      h("span", { class: "badge " + L.kind, text: L.label }),
      h("span", { text: m.scope }),
      m.key ? h("span", { class: "chip chip-key", text: "key: " + m.key }) : null,
      m.shadows ? h("span", { text: `overrides ${m.shadows}` }) : null,
      m.author ? h("span", { text: "by " + m.author }) : null,
      tags));
}

// ----------------------------------------------------------------- drawer --
function closeDrawer() { $("#drawer").hidden = true; $("#drawer-scrim").hidden = true; }
$("#drawer-scrim").addEventListener("click", closeDrawer);

async function openDrawerById(id) {
  openDrawer(await api("GET", API + "/memories/" + encodeURIComponent(id)));
}

// Read-only: agents write memories; this page shows them.
function openDrawer(m) {
  const L = layerOf(m.layer);
  let meta = m.metadata;
  try { meta = JSON.stringify(m.metadata, null, 2); } catch { /* keep raw */ }
  const who = PERSONAL.has(L.kind) ? "Only you can read this memory." : `Readable by everyone who can read ${m.scope}.`;
  const d = $("#drawer");
  d.replaceChildren(
    h("div", { class: "drawer-head" }, h("h2", { text: "Memory" }),
      h("button", { class: "btn btn-ghost btn-sm", text: "Close", onclick: closeDrawer })),
    h("div", { class: "note", text: who }),
    h("dl", { class: "kv" },
      h("dt", { text: "Layer" }),
      h("dd", {}, h("span", { class: "badge " + L.kind, text: `${L.label} (precedence ${m.precedence})` })),
      h("dt", { text: "Scope" }), h("dd", { text: m.scope }),
      h("dt", { text: "Key" }), h("dd", { class: "mono", text: m.key || "—" }),
      m.shadows
        ? [h("dt", { text: "Overrides" }), h("dd", { text: `${m.shadows} lower-layer memories with this key` })] : null,
      h("dt", { text: "Author" }), h("dd", { text: m.author || "—" }),
      h("dt", { text: "Created" }), h("dd", { text: dateTimeFmt.format(new Date(m.created_at)) }),
      h("dt", { text: "Updated" }), h("dd", { text: dateTimeFmt.format(new Date(m.updated_at)) }),
      m.promoted_from ? [h("dt", { text: "Promoted from" }), h("dd", { class: "mono", text: m.promoted_from })] : null,
      h("dt", { text: "ID" }), h("dd", { class: "mono", text: m.id })),
    h("div", { class: "field" }, h("span", { text: "Content" }), h("pre", { class: "memory-text", text: m.content })),
    h("div", { class: "field" }, h("span", { text: "Tags" }),
      h("div", { class: "people" }, m.tags.length ? m.tags.map((t) => h("span", { class: "chip", text: t,
        onclick: () => { closeDrawer(); browse({ tag: t }); } })) : h("span", { class: "muted small", text: "none" }))),
    h("div", { class: "field" }, h("span", { text: "Metadata" }), h("pre", { class: "json", text: meta })));
  d.hidden = false;
  $("#drawer-scrim").hidden = false;
}

// ------------------------------------------------------------------ graph --
// The snapshot as a tag graph: tags are hubs, memories leaves, colored by layer.
function graphData(ms, layer, n) {
  const picked = ms.filter((m) => !layer || m.layer === layer);
  const memories = picked.slice(0, n).map((m) => ({ id: m.id, layer: m.layer, scope: m.scope, tags: m.tags,
    created_at: m.created_at, snippet: m.content.slice(0, 160) }));
  const tags = new Map();
  for (const m of memories) for (const t of m.tags) tags.set(t, (tags.get(t) || 0) + 1);
  return { memories, tags: [...tags].map(([tag, count]) => ({ tag, count })), truncated: picked.length > n };
}

async function graph(view) {
  const f = state.graph;
  const layerSel = h("select", { "aria-label": "Layer" }, h("option", { value: "", text: "Every layer" }),
    LAYERS.map((l) => h("option", { value: l.id, text: l.label, selected: f.layer === l.id })));
  const nSel = h("select", { "aria-label": "How many" },
    [100, 300, 600].map((n) => h("option", { value: n, text: `Newest ${n}`, selected: f.n === n })));
  layerSel.onchange = () => { f.layer = layerSel.value; route(); };
  nSel.onchange = () => { f.n = +nSel.value; route(); };

  const data = graphData((await snapshot(false)).memories, f.layer, f.n);
  const canvas = h("canvas", { "aria-label": "Memory graph" });
  const overlay = h("div", { class: "graph-overlay legend" },
    LAYERS.map((l) => h("span", {}, h("i", { class: "key key-dot k-" + l.kind }),
      `${l.label} (${data.memories.filter((m) => m.layer === l.id).length})`)),
    h("span", {}, h("i", { class: "key k-hub" }), `Tag (${data.tags.length})`));
  const wrap = h("div", { class: "card graph-wrap" }, canvas, overlay,
    h("div", { class: "graph-hint",
      text: "Drag to pan · scroll to zoom · click a memory to open it, a tag to list its memories" }));
  view.replaceChildren(h("div", { class: "filters" }, layerSel, nSel,
    data.truncated ? h("span", { class: "muted small", text: "Showing the newest memories only" }) : null), wrap);

  if (!data.memories.length) {
    wrap.replaceChildren(h("div", { class: "empty", text: "No memories to draw" }));
    return;
  }
  teardown = forceGraph(canvas, data, {
    memory: (m) => openDrawerById(m.id).catch((err) => toast(err.message)),
    tag: (tag) => browse({ tag }),
  });
}

// ------------------------------------------------------------------- boot --
start().catch((e) => { if (!(e instanceof Unauthorized)) console.error(e); });

// --------------------------------------------------------------- connect --
// How to point an agent at this server. Claude Code signs in through the browser when the server offers sign-in;
// otherwise, and for clients without MCP authorization, an operator issues a key.
async function connect(view) {
  const url = location.origin + "/mcp";
  const signIn = (await providerList()).length > 0;
  const ws = Object.keys(state.me.workspaces || {}).find((w) => !w.startsWith("~/")) || "acme/payments";
  const step = (n, title, ...body) => h("li", { class: "step" }, h("span", { class: "step-n", text: String(n) }),
    h("div", { class: "step-body" }, h("b", { text: title }), ...body));
  const keyCmd = `claude mcp add --transport http ginkgo ${url} --header "Authorization: Bearer <your key>"`;
  view.replaceChildren(
    h("div", { class: "card stack" },
      h("div", {}, h("h2", { text: "Claude Code" }),
        h("p", { class: "muted small", text: "The plugin adds the memory tools and the skills that use them." })),
      h("ol", { class: "steps" },
        step(1, "Install the plugin", copyBox("/plugin install ginkgo --marketplace blagojsk/ginkgo")),
        step(2, "Enter this server's MCP endpoint when it asks", copyBox(url)),
        signIn
          ? step(3, "Sign in", h("p", { class: "muted small", text: "The first time Claude Code connects it opens " +
            "your browser. Sign in with the same Google or GitHub account you use here, then allow Claude Code." }))
          : step(3, "Use an API key", h("p", { class: "muted small", text: "This server has no Google or GitHub " +
            "sign-in. Ask your operator for a key, and connect without the plugin:" }), copyBox(keyCmd))),
      h("p", { class: "muted small", text: `Tell agents which workspace a repository uses with one line in its ` +
        `CLAUDE.md or AGENTS.md: "ginkgo workspace: ${ws}".` })),
    h("div", { class: "card stack" },
      h("div", {}, h("h2", { text: "Other MCP clients" }),
        h("p", { class: "muted small", text: (signIn ? "Clients that support MCP authorization sign in through " +
          "the browser like Claude Code. Others, and scripts, " : "MCP clients ") +
          "send an API key from your operator as Authorization: Bearer <key>." })),
      copyBox(url)));
}
