// ginkgo admin UI. No framework, no build step, no third-party code.
// SECURITY: memory content, tags, metadata and names are written by agents.
// Everything here builds DOM with createElement/textContent; never innerHTML.
"use strict";

// Shared helpers (h, api, LAYERS, the charts and the graph) are in lib.js, loaded first.
page.signIn = showLogin;
page.unauthorized = "Wrong admin token, or the session has ended";

// ------------------------------------------------------------------ state --
const state = {
  org: localStorage.getItem("ginkgo.org") || "",
  days: 30,
  orgs: [],
  users: [],
  mem: { q: "", layer: "", workspace: "", tag: "" },
  graph: { layer: "", n: 300 },
  selectedOrg: "",
};

async function loadDirectory() {
  const [o, u] = await Promise.all([api("GET", "/admin/api/orgs"), api("GET", "/admin/api/users")]);
  state.orgs = o.orgs;
  state.users = u.users;
  if (state.org && !state.orgs.some((x) => x.slug === state.org)) state.org = "";
  const sel = $("#org-filter");
  sel.replaceChildren(h("option", { value: "", text: "All organizations" }),
    ...state.orgs.map((x) => h("option", { value: x.slug, text: x.name ? `${x.name} (${x.slug})` : x.slug })));
  sel.value = state.org;
}

async function orgWorkspaces(slugs) {
  const details = await Promise.all(slugs.map((s) => api("GET", "/admin/api/orgs/" + encodeURIComponent(s))));
  return details.flatMap((d) => d.workspace_list.map((w) => w.path));
}

// ----------------------------------------------------------------- shell ---
function showLogin() {
  $("#app").hidden = true;
  $("#login").hidden = false;
  $("#token").focus();
}

async function start() {
  try {
    const sess = await api("GET", "/admin/api/session");
    $("#version").textContent = $("#version").title = sess.version;
    const op = sess.who && sess.who.handle;
    $("#who").textContent = op ? "@" + op : "Admin token";
    $("#who-via").textContent = op ? "operator via sign-in" : "full access";
  } catch (e) {
    if (e instanceof Unauthorized) return;
    throw e;
  }
  $("#login").hidden = true;
  $("#app").hidden = false;
  await loadDirectory();
  route();
}

$("#login-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const btn = ev.target.querySelector("button");
  btn.disabled = true;
  $("#login-error").textContent = "";
  try {
    await api("POST", "/admin/login", { token: $("#token").value });
    $("#token").value = "";
    await start();
  } catch (e) {
    $("#login-error").textContent = e.message;
  } finally {
    btn.disabled = false;
  }
});

showProviders("admin", "Use the admin token instead");

$("#logout").addEventListener("click", async () => {
  await api("POST", "/admin/logout").catch(() => {});
  showLogin();
});

$("#org-filter").addEventListener("change", (ev) => {
  state.org = ev.target.value;
  localStorage.setItem("ginkgo.org", state.org);
  state.mem.workspace = "";
  route();
});

const views = { overview, memories, graph, orgs, users, keys };
const titles = { overview: "Overview", memories: "Shared memories", graph: "Memory graph", orgs: "Organizations", users: "Users", keys: "API keys" };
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
  views[name](view)
    .catch((e) => { if (!(e instanceof Unauthorized)) view.replaceChildren(h("div", { class: "card error", text: e.message })); })
    .finally(() => view.classList.remove("loading"));
}
addEventListener("hashchange", route);
addEventListener("keydown", (e) => { if (e.key === "Escape") { closeDrawer(); closeModal(); } });

function browseTag(tag) { state.mem = { q: "", layer: "", workspace: "", tag }; goMemories(); }

function goMemories() {
  if (location.hash === "#/memories") route(); else location.hash = "#/memories";
}

// --------------------------------------------------------------- overview --
async function overview(view) {
  const st = await api("GET", "/admin/api/stats" + qs({ org: state.org, days: state.days }));
  const total = st.memories;

  const range = h("select", { "aria-label": "Date range", onchange: (e) => { state.days = +e.target.value; route(); } },
    [7, 30, 90].map((d) => h("option", { value: d, text: `Last ${d} days`, selected: d === state.days })));

  const tile = (label, value, sub, hero) =>
    h("div", { class: "tile" + (hero ? " hero" : "") },
      h("div", { class: "label", text: label }), h("div", { class: "value", text: fmtN(value) }),
      sub ? h("div", { class: "sub", text: sub }) : null);

  const legend = () => h("div", { class: "legend" },
    LAYERS.map((l) => h("span", {}, h("i", { class: "key k-" + l.kind }), l.label)));

  const dailyCard = h("div", { class: "card" },
    h("div", { class: "card-head" },
      h("div", {}, h("h2", { text: "Memories written per day" }),
        h("p", { class: "muted small", text: `Last ${state.days} days, by layer` })),
      legend()),
    h("div", { class: "chart-host" }),
    dailyTable(st.daily));

  const counts = LAYERS.map((l) => [st.layers[l.kind], l.kind]);
  const layersCard = h("div", { class: "card" },
    h("div", { class: "card-head" }, h("div", {}, h("h2", { text: "Layers" }),
      h("p", { class: "muted small", text: "Lowest to highest precedence" }))),
    h("div", { class: "split" },
      segbar(counts),
      h("table", {}, h("tbody", {}, LAYERS.map((l) => h("tr", {},
        h("td", {}, h("span", { class: "badge " + l.kind, text: l.label })),
        h("td", { class: "muted small", text: l.desc + (PERSONAL.has(l.kind) ? " · count only" : "") }),
        h("td", { class: "num", text: nf.format(st.layers[l.kind]) })))))),
    h("div", { class: "card-head" }, h("div", {}, h("h2", { text: "Top tags" }),
      h("p", { class: "muted small", text: "Shared layers · click to browse" }))),
    h("div", { class: "tags-host" }));

  view.replaceChildren(
    h("div", { class: "filters" }, range),
    h("div", { class: "tiles" },
      tile("Memories", total, `${nf.format(st.last_24h)} in the last 24 h`, true),
      state.org ? null : tile("Organizations", st.orgs),
      tile("Users", st.users),
      tile("Workspaces", st.workspaces),
      tile("Active API keys", st.keys_active)),
    h("div", { class: "grid-2" }, dailyCard, layersCard));

  const draw = () => {
    columnChart($(".chart-host", dailyCard), st.daily);
    tagBars($(".tags-host", layersCard), st.top_tags, browseTag);
  };
  draw();
  const ro = new ResizeObserver(debounce(draw, 60));
  ro.observe(dailyCard);
  teardown = () => ro.disconnect();
}

// --------------------------------------------------------------- memories --
async function memories(view) {
  const f = state.mem;
  const wsPaths = await orgWorkspaces(state.org ? [state.org] : state.orgs.map((o) => o.slug));
  const search = h("input", { type: "search", placeholder: "Search shared memories…", value: f.q, "aria-label": "Search" });
  const layerSel = h("select", { "aria-label": "Layer" },
    [["", "Org + workspace layers"], ["org", "Org layer"], ["workspace", "Workspace layer"]]
      .map(([v, l]) => h("option", { value: v, text: l, selected: f.layer === v })));
  const wsSel = h("select", { "aria-label": "Workspace" }, h("option", { value: "", text: "All workspaces" }),
    wsPaths.map((p) => h("option", { value: p, text: p, selected: f.workspace === p })));
  const tag = h("input", { type: "text", placeholder: "Tag", value: f.tag, "aria-label": "Tag", size: 12 });
  const list = h("div", { class: "mem-list" });
  const more = h("div", { class: "more" });
  const count = h("span", { class: "muted small" });

  let cursor = "";
  async function load(reset) {
    if (reset) cursor = "";
    const data = await api("GET", "/admin/api/memories" + qs({
      org: state.org, q: f.q, layer: f.layer, workspace: f.workspace, tag: f.tag, limit: 50, before: f.q ? "" : cursor }));
    if (reset) list.replaceChildren();
    for (const m of data.memories) list.append(memRow(m, () => load(true)));
    if (!list.children.length) list.append(h("div", { class: "empty", text: "No shared memories match" }));
    count.textContent = `${list.querySelectorAll(".mem").length} shown`;
    cursor = data.memories.length ? data.memories[data.memories.length - 1].id : "";
    more.replaceChildren(!f.q && data.memories.length === 50
      ? h("button", { class: "btn", text: "Load more", onclick: () => load(false) }) : "");
  }
  const reload = () => { view.classList.add("loading"); load(true).finally(() => view.classList.remove("loading")); };
  search.addEventListener("input", debounce(() => { f.q = search.value.trim(); reload(); }, 220));
  layerSel.addEventListener("change", () => { f.layer = layerSel.value; reload(); });
  wsSel.addEventListener("change", () => { f.workspace = wsSel.value; reload(); });
  tag.addEventListener("input", debounce(() => { f.tag = tag.value.trim(); reload(); }, 300));

  view.replaceChildren(
    h("div", { class: "note", text: "Personal layers (user and user @ workspace) belong to each user and are never shown to operators; the overview shows their counts only." }),
    h("div", { class: "filters" }, search, layerSel, wsSel, tag, count),
    h("div", { class: "card" }, list, more));
  await load(true);
}

function memRow(m, onChange) {
  const L = layerOf(m.layer);
  const tags = m.tags.map((t) => h("span", { class: "chip", text: t, onclick: (e) => {
    e.stopPropagation(); state.mem.tag = t; goMemories(); } }));
  return h("div", { class: "mem", tabindex: 0, onclick: () => openDrawer(m, onChange),
    onkeydown: (e) => { if (e.key === "Enter") openDrawer(m, onChange); } },
    h("div", { class: "mem-text", text: m.content }),
    h("div", { class: "mem-time", title: dateTimeFmt.format(new Date(m.created_at)), text: ago(m.created_at) }),
    h("div", { class: "mem-meta" },
      h("span", { class: "badge " + L.kind, text: L.label }),
      h("span", { text: m.scope }),
      m.key ? h("span", { class: "chip chip-key", text: "key: " + m.key }) : null,
      m.author ? h("span", { text: "by " + m.author }) : null,
      tags));
}

// ----------------------------------------------------------------- drawer --
function closeDrawer() { $("#drawer").hidden = true; $("#drawer-scrim").hidden = true; }
$("#drawer-scrim").addEventListener("click", closeDrawer);

async function openDrawerById(id, onChange) {
  openDrawer(await api("GET", "/admin/api/memories/" + encodeURIComponent(id)), onChange);
}

function openDrawer(m, onChange) {
  const d = $("#drawer");
  const L = layerOf(m.layer);
  const content = h("textarea", { "aria-label": "Content" });
  content.value = m.content;
  const key = h("input", { type: "text", value: m.key || "", placeholder: "none", spellcheck: false });
  const tags = h("input", { type: "text", value: m.tags.join(", ") });
  let meta = m.metadata;
  try { meta = JSON.stringify(m.metadata, null, 2); } catch { /* keep raw */ }

  const save = h("button", { class: "btn btn-primary", text: "Save" });
  save.addEventListener("click", async () => {
    save.disabled = true;
    try {
      await api("PATCH", "/admin/api/memories/" + m.id, {
        content: content.value, key: key.value.trim(),
        tags: tags.value.split(",").map((t) => t.trim()).filter(Boolean) });
      toast("Memory saved"); closeDrawer(); onChange && onChange();
    } catch (e) { toast(e.message); } finally { save.disabled = false; }
  });
  const del = h("button", { class: "btn btn-danger", text: "Delete" });
  del.addEventListener("click", async () => {
    if (!confirm("Delete this shared memory permanently? This cannot be undone.")) return;
    try { await api("DELETE", "/admin/api/memories/" + m.id); toast("Memory deleted"); closeDrawer(); onChange && onChange(); }
    catch (e) { toast(e.message); }
  });

  d.replaceChildren(
    h("div", { class: "drawer-head" }, h("h2", { text: "Memory" }),
      h("button", { class: "btn btn-ghost btn-sm", text: "Close", onclick: closeDrawer })),
    h("dl", { class: "kv" },
      h("dt", { text: "Layer" }), h("dd", {}, h("span", { class: "badge " + L.kind, text: `${L.label} (precedence ${m.precedence})` })),
      h("dt", { text: "Scope" }), h("dd", { text: m.scope }),
      h("dt", { text: "Author" }), h("dd", { text: m.author || "—" }),
      h("dt", { text: "Created" }), h("dd", { text: dateTimeFmt.format(new Date(m.created_at)) }),
      h("dt", { text: "Updated" }), h("dd", { text: dateTimeFmt.format(new Date(m.updated_at)) }),
      h("dt", { text: "ID" }), h("dd", { class: "mono", text: m.id })),
    h("label", { class: "field" }, h("span", { text: "Content" }), content),
    h("label", { class: "field" }, h("span", { text: "Key (more specific layers with the same key override this one)" }), key),
    h("label", { class: "field" }, h("span", { text: "Tags (comma separated)" }), tags),
    h("div", { class: "field" }, h("span", { text: "Metadata" }), h("pre", { class: "json", text: meta })),
    h("div", { class: "actions" }, del, save));
  d.hidden = false;
  $("#drawer-scrim").hidden = false;
  content.focus();
}

// ------------------------------------------------------------------ modal --
function closeModal() { $("#modal").hidden = true; $("#modal-scrim").hidden = true; }
function openModal(...kids) {
  $("#modal").replaceChildren();
  append($("#modal"), kids);
  $("#modal").hidden = false;
  $("#modal-scrim").hidden = false;
}
const roleSel = (roles, value) => h("select", { "aria-label": "Role" }, roles.map((r) => h("option", { value: r, text: r, selected: r === value })));
const userSel = (users, label = "Choose a user") => h("select", { "aria-label": "User", required: true },
  h("option", { value: "", text: label }), users.map((u) => h("option", { value: u.handle, text: "@" + u.handle + (u.name ? ` (${u.name})` : "") })));

// ------------------------------------------------------------------- orgs --
async function orgs(view) {
  await loadDirectory();
  if (!state.selectedOrg || !state.orgs.some((o) => o.slug === state.selectedOrg)) state.selectedOrg = state.org || (state.orgs[0] && state.orgs[0].slug) || "";

  const slugIn = h("input", { type: "text", placeholder: "slug, e.g. acme", required: true, "aria-label": "Org slug", size: 14 });
  const nameIn = h("input", { type: "text", placeholder: "Display name", "aria-label": "Org name", size: 14 });
  const create = h("form", { class: "inline-form" }, slugIn, nameIn, h("button", { class: "btn btn-primary", type: "submit", text: "Create" }));
  create.addEventListener("submit", async (e) => {
    e.preventDefault();
    try { const o = await api("POST", "/admin/api/orgs", { slug: slugIn.value, name: nameIn.value }); state.selectedOrg = o.slug; toast("Organization created"); await orgs(view); }
    catch (err) { toast(err.message); }
  });
  const picker = h("div", { class: "pick-list" }, state.orgs.map((o) =>
    h("button", { class: o.slug === state.selectedOrg ? "active" : "", onclick: () => { state.selectedOrg = o.slug; orgs(view); } },
      h("span", { text: o.slug }), h("span", { class: "muted small", text: `${o.members} · ${o.workspaces} ws` }))));
  const left = h("div", { class: "card stack" }, h("h2", { text: "Organizations" }),
    state.orgs.length ? picker : h("p", { class: "muted", text: "None yet." }), h("h3", { text: "New organization" }), create);

  const right = h("div", { class: "stack" });
  if (state.selectedOrg) right.append(...await orgDetail(state.selectedOrg, () => orgs(view)));
  view.replaceChildren(h("div", { class: "org-grid" }, left, right));
}

async function orgDetail(slug, refresh) {
  const d = await api("GET", "/admin/api/orgs/" + encodeURIComponent(slug));
  const act = (fn, msg) => async (e) => { e && e.preventDefault(); try { await fn(); toast(msg); await refresh(); } catch (err) { if (err.message !== "Cancelled") toast(err.message); } };
  const memberHandles = new Set(d.people.map((p) => p.handle));

  // Members
  const addUser = userSel(state.users.filter((u) => !memberHandles.has(u.handle)), "Add a user…");
  const addRole = roleSel(["member", "admin", "owner"], "member");
  const addForm = h("form", { class: "inline-form" }, addUser, addRole, h("button", { class: "btn", type: "submit", text: "Add member" }));
  addForm.addEventListener("submit", act(() => api("POST", `/admin/api/orgs/${slug}/members`, { user: addUser.value, role: addRole.value }), "Member added"));
  const people = h("div", { class: "people" }, d.people.map((p) =>
    h("span", { class: "person" }, "@" + p.handle, h("span", { class: "role", text: p.role }),
      h("button", { title: `Remove @${p.handle}`, "aria-label": `Remove @${p.handle}`, text: "×", onclick: act(async () => {
        if (!confirm(`Remove @${p.handle} from ${slug}? They also leave its workspaces and lose access to its memories.`)) throw new Error("Cancelled");
        await api("DELETE", `/admin/api/orgs/${slug}/members/${p.handle}`);
      }, "Member removed") }))));

  const membersCard = h("div", { class: "card stack" },
    h("div", { class: "card-head" }, h("div", {}, h("h2", { text: d.name ? `${d.name} (${d.slug})` : d.slug }),
      h("p", { class: "muted small", text: `${nf.format(d.org_memories)} org memories · ${nf.format(d.workspace_memories)} workspace memories` }))),
    h("h3", { text: "Members" }), d.people.length ? people : h("p", { class: "muted", text: "No members yet." }), addForm);

  // Workspaces
  const wsSlug = h("input", { type: "text", placeholder: "workspace slug, e.g. payments", required: true, "aria-label": "Workspace slug", size: 22 });
  const wsForm = h("form", { class: "inline-form" }, wsSlug, h("button", { class: "btn btn-primary", type: "submit", text: "Create workspace" }));
  wsForm.addEventListener("submit", act(() => api("POST", `/admin/api/orgs/${slug}/workspaces`, { slug: wsSlug.value }), "Workspace created"));
  const wsCards = d.workspace_list.map((w) => {
    const inWs = new Set(w.members.map((m) => m.handle));
    const u = userSel(d.people.filter((p) => !inWs.has(p.handle)), "Add an org member…");
    const r = roleSel(["writer", "reader"], "writer");
    const f = h("form", { class: "inline-form" }, u, r, h("button", { class: "btn btn-sm", type: "submit", text: "Add" }));
    f.addEventListener("submit", act(() => api("POST", `/admin/api/workspaces/${w.path}/members`, { user: u.value, role: r.value }), "Added to workspace"));
    return h("div", { class: "ws-card" },
      h("div", { class: "ws-head" }, h("b", { text: w.path }), h("span", { class: "muted small", text: `${w.members.length} members · private container` })),
      h("div", { class: "people" }, w.members.length ? w.members.map((m) =>
        h("span", { class: "person" }, "@" + m.handle, h("span", { class: "role", text: m.role }),
          h("button", { title: `Remove @${m.handle}`, "aria-label": `Remove @${m.handle}`, text: "×",
            onclick: act(() => api("DELETE", `/admin/api/workspaces/${w.path}/members/${m.handle}`), "Removed from workspace") })))
        : h("span", { class: "muted small", text: "No members: only workspace members can read it." })),
      f);
  });
  const wsCard = h("div", { class: "card stack" }, h("h2", { text: "Workspaces" }),
    wsCards.length ? h("div", { class: "stack" }, wsCards) : h("p", { class: "muted", text: "No workspaces yet." }), wsForm);
  return [membersCard, wsCard];
}

// ------------------------------------------------------------------ users --
async function users(view) {
  await loadDirectory();
  const handle = h("input", { type: "text", placeholder: "handle, e.g. ana", required: true, "aria-label": "Handle", size: 16 });
  const name = h("input", { type: "text", placeholder: "Full name", "aria-label": "Name", size: 18 });
  const form = h("form", { class: "inline-form" }, handle, name, h("button", { class: "btn btn-primary", type: "submit", text: "Create user" }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    try { await api("POST", "/admin/api/users", { handle: handle.value, name: name.value }); toast("User created"); await users(view); }
    catch (err) { toast(err.message); }
  });
  const act = (fn, msg) => async (e) => {
    e && e.preventDefault();
    try { await fn(); toast(msg); await users(view); } catch (err) { toast(err.message); }
  };
  const path = (u) => "/admin/api/users/" + encodeURIComponent(u.handle);
  const rows = state.org ? state.users.filter((u) => u.orgs.includes(state.org)) : state.users;
  const signIns = (u) => h("td", {}, u.sign_ins.length ? u.sign_ins.map((s) => {
    const provider = s.split(":")[0];
    return h("span", { class: "chip chip-removable" }, h("span", { text: s }), h("button", {
      class: "chip-x", type: "button", "aria-label": "Unlink " + s, title: "Unlink " + s, text: "×",
      onclick: act(() => api("DELETE", path(u) + "/sign-ins/" + encodeURIComponent(provider)), "Sign-in unlinked"),
    }));
  }) : h("span", { class: "muted", text: "—" }));
  const operator = (u) => h("td", {}, h("button", {
    class: "btn btn-sm" + (u.operator ? " btn-primary" : ""), type: "button",
    text: u.operator ? "Operator" : "Make operator",
    onclick: act(() => api("POST", path(u) + "/operator", { operator: !u.operator }),
      u.operator ? "No longer an operator" : "Now an operator"),
  }));
  const table = rows.length ? h("table", {},
    h("thead", {}, h("tr", {}, h("th", { text: "User" }), h("th", { text: "Organizations" }),
      h("th", { text: "Sign-ins" }), h("th", { text: "/admin" }), h("th", { class: "num", text: "User layer" }),
      h("th", { class: "num", text: "User @ workspace" }), h("th", { text: "Created" }))),
    h("tbody", {}, rows.map((u) => h("tr", {},
      h("td", {}, h("b", { text: "@" + u.handle }), u.name ? h("span", { class: "muted", text: " " + u.name }) : null),
      h("td", { text: u.orgs.join(", ") || "—" }),
      signIns(u),
      operator(u),
      h("td", { class: "num", text: nf.format(u.user_memories) }),
      h("td", { class: "num", text: nf.format(u.user_workspace_memories) }),
      h("td", { class: "muted", text: dateFmt.format(new Date(u.created_at)) })))))
    : h("div", { class: "empty", text: "No users yet." });
  const who = userSel(state.users);
  const provider = h("select", { "aria-label": "Provider" },
    [["google", "Google"], ["github", "GitHub"], ["oidc", "OpenID Connect"]].map(([value, text]) =>
      h("option", { value, text })));
  const account = h("input", {
    type: "text", placeholder: "email or GitHub login", required: true, "aria-label": "Account", size: 22,
  });
  const link = h("form", { class: "inline-form" }, who, provider, account,
    h("button", { class: "btn", type: "submit", text: "Link" }));
  link.addEventListener("submit", act(() => api("POST", path({ handle: who.value }) + "/sign-ins",
    { provider: provider.value, account: account.value }), "Sign-in linked"));
  const head = (title, text) => h("div", { class: "card-head" },
    h("div", {}, h("h2", { text: title }), h("p", { class: "muted small", text })));
  view.replaceChildren(
    h("div", { class: "card" }, head("New user",
      "Then add them to organizations, and link the account they sign in with."), form),
    h("div", { class: "card" }, head("Link a sign-in", "Only linked accounts can sign in; nobody becomes a user by " +
      "signing in. For GitHub give the login, otherwise the verified email."), link),
    h("div", { class: "note", text: "Personal memory counts only: their content is private to each user." }),
    h("div", { class: "card" }, table));
}

// ------------------------------------------------------------------- keys --
const keyType = (k) => k.type === "key" ? k.kind : k.type === "oauth" ? "MCP client" : "browser";
async function keys(view) {
  await loadDirectory();
  const [data, wsPaths] = await Promise.all([api("GET", "/admin/api/keys"), orgWorkspaces(state.orgs.map((o) => o.slug))]);
  const owner = h("select", { "aria-label": "Key acts as", required: true },
    h("option", { value: "", text: "Acts as…" }),
    h("optgroup", { label: "Users (personal + their orgs and workspaces)" }, state.users.map((u) => h("option", { value: "@" + u.handle, text: "@" + u.handle }))),
    h("optgroup", { label: "Organizations (org layer only)" }, state.orgs.map((o) => h("option", { value: o.slug, text: o.slug }))),
    h("optgroup", { label: "Workspaces (that workspace + org layer)" }, wsPaths.map((p) => h("option", { value: p, text: p }))));
  const name = h("input", { type: "text", placeholder: "Name, e.g. laptop", required: true, "aria-label": "Key name", size: 16 });
  const form = h("form", { class: "inline-form" }, owner, name, h("button", { class: "btn btn-primary", type: "submit", text: "Create key" }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    try {
      const res = await api("POST", "/admin/api/keys", { owner: owner.value, name: name.value });
      showKey(res.key, res.secret);
      name.value = "";
      await keys(view);
    } catch (err) { toast(err.message); }
  });
  const visible = data.keys.filter((k) => !state.org || k.owner === state.org || k.owner.startsWith(state.org + "/") ||
    (k.kind === "user" && (state.users.find((u) => "@" + u.handle === k.owner)?.orgs || []).includes(state.org)));
  const table = visible.length ? h("table", {},
    h("thead", {}, h("tr", {}, h("th", { text: "Acts as" }), h("th", { text: "Kind" }), h("th", { text: "Name" }),
      h("th", { text: "Created" }), h("th", { text: "Status" }), h("th", {}))),
    h("tbody", {}, visible.map((k) => h("tr", {},
      h("td", {}, h("b", { text: k.owner })), h("td", { class: "muted", text: keyType(k) }), h("td", { text: k.name }),
      h("td", { class: "muted", text: dateFmt.format(new Date(k.created_at)) }),
      h("td", {}, h("span", { class: "badge " + (k.revoked_at ? "revoked" : "active"), text: k.revoked_at ? "revoked" : "active" })),
      h("td", { class: "num" }, k.revoked_at ? null : h("button", { class: "btn btn-sm btn-danger", text: "Revoke", onclick: async () => {
        if (!confirm(`Revoke key "${k.name}" for ${k.owner}? Agents using it lose access immediately.`)) return;
        try { await api("POST", `/admin/api/keys/${k.id}/revoke`); toast("Key revoked"); await keys(view); }
        catch (err) { toast(err.message); }
      } }))))))
    : h("div", { class: "empty", text: "No keys yet." });
  view.replaceChildren(
    h("div", { class: "card" }, h("div", { class: "card-head" }, h("div", {}, h("h2", { text: "New API key" }),
      h("p", { class: "muted small", text: "A user key reads up from wherever the user works. An org key sees only the org layer; a workspace key sees that workspace and the org layer. The secret is shown once." }))), form),
    h("div", { class: "card" }, table));
}

function showKey(k, secret) {
  const origin = location.origin;
  let mcpCmd = `claude mcp add --transport http ginkgo ${origin}/mcp --header "Authorization: Bearer ${secret}"`;
  if (k.kind === "workspace") mcpCmd += ` --header "X-Ginkgo-Workspace: ${k.owner}"`;
  else if (k.kind === "user") mcpCmd += ` --header "X-Ginkgo-Workspace: <org/workspace>"`;
  openModal(
    h("h2", { text: `API key "${k.name}" for ${k.owner}` }),
    h("div", { class: "warn", text: "Copy it now. Only a hash is stored, so it can't be shown again." }),
    h("div", { class: "keybox" }, h("code", { text: secret }), copyBtn(secret)),
    h("div", { class: "field" }, h("span", { text: "Add to Claude Code (MCP)" }),
      h("div", { class: "keybox" }, h("code", { text: mcpCmd }), copyBtn(mcpCmd))),
    k.kind === "user" ? h("p", { class: "muted small", text: "Set X-Ginkgo-Workspace per project (e.g. acme/payments, or ~/notes for a personal workspace) so recall sees that workspace's layers. Leave it out to use only org and personal global memory." }) : null,
    h("div", { class: "actions" }, h("span"), h("button", { class: "btn btn-primary", text: "Done", onclick: closeModal })));
}

// ------------------------------------------------------------------ graph --
// Bipartite force layout over the shared layers: tags are hubs, memories are
// leaves linked to each of their tags, colored by layer.
async function graph(view) {
  const f = state.graph;
  const layerSel = h("select", { "aria-label": "Layer" },
    [["", "Org + workspace layers"], ["org", "Org layer"], ["workspace", "Workspace layer"]]
      .map(([v, l]) => h("option", { value: v, text: l, selected: f.layer === v })));
  const nSel = h("select", { "aria-label": "How many" },
    [100, 300, 600].map((n) => h("option", { value: n, text: `Newest ${n}`, selected: f.n === n })));
  layerSel.onchange = () => { f.layer = layerSel.value; route(); };
  nSel.onchange = () => { f.n = +nSel.value; route(); };

  const data = await api("GET", "/admin/api/graph" + qs({ org: state.org, layer: f.layer, n: f.n }));
  const canvas = h("canvas", { "aria-label": "Memory graph" });
  const nOrg = data.memories.filter((m) => m.layer === "org").length;
  const overlay = h("div", { class: "graph-overlay legend" },
    h("span", {}, h("i", { class: "key key-dot k-org" }), `Org memory (${nOrg})`),
    h("span", {}, h("i", { class: "key key-dot k-workspace" }), `Workspace memory (${data.memories.length - nOrg})`),
    h("span", {}, h("i", { class: "key k-hub" }), `Tag (${data.tags.length})`));
  const wrap = h("div", { class: "card graph-wrap" }, canvas, overlay,
    h("div", { class: "graph-hint", text: "Drag to pan · scroll to zoom · click a memory to open it, a tag to list its memories" }));
  view.replaceChildren(h("div", { class: "filters" }, layerSel, nSel,
    data.truncated ? h("span", { class: "muted small", text: "Showing the newest memories only" }) : null), wrap);

  if (!data.memories.length) {
    wrap.replaceChildren(h("div", { class: "empty", text: "No shared memories to draw" }));
    return;
  }
  teardown = forceGraph(canvas, data, {
    memory: (m) => openDrawerById(m.id, () => route()).catch((err) => toast(err.message)),
    tag: browseTag,
  });
}

// ------------------------------------------------------------------- boot --
start().catch((e) => { if (!(e instanceof Unauthorized)) console.error(e); });
