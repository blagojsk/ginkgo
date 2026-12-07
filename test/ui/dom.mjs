// A small fake DOM for the web UI tests. The UI scripts are classic browser scripts with no build step, so they run
// here in one vm context, in the order the page loads them. Every HTML-parsing sink throws, which turns the "never
// innerHTML" rule into a test.
import { readFileSync } from "node:fs";
import vm from "node:vm";

export class Node {}
export class Text extends Node {
  constructor(s) { super(); this.data = String(s); }
  get textContent() { return this.data; }
}
export const htmlSink = () => { throw new Error("HTML parsing sink used"); };
export class El extends Node {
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
  // As in a browser, anything not a node becomes text: null becomes "null".
  append(...kids) { for (const k of kids) this.children.push(k instanceof Node ? k : new Text(k)); }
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

export function response(status, body) {
  return { status, ok: status >= 200 && status < 300, json: async () => body };
}

// Records every write to web storage, so a test can assert nothing was kept.
export function spyStorage(writes) {
  return {
    getItem: () => null,
    setItem: (k, v) => writes.push([k, String(v)]),
    removeItem: () => {},
    clear: () => {},
  };
}

export const source = (rel) => {
  const url = new URL("../../" + rel, import.meta.url);
  return { url, code: readFileSync(url, "utf8") };
};

// Loads the scripts into a fresh context. The boot fetch answers 401, so each page lands on its sign-in form.
export function loadPage(files) {
  const byId = new Map();
  const writes = [];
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
    set cookie(v) { writes.push(["document.cookie", String(v)]); },
    get cookie() { return ""; },
  };
  const ctx = vm.createContext({
    document, Node, URLSearchParams, setTimeout, clearTimeout, console,
    location: { hash: "", origin: "https://memory.example.com" },
    localStorage: spyStorage(writes),
    sessionStorage: spyStorage(writes),
    addEventListener: () => {},
    getComputedStyle: () => ({ getPropertyValue: () => "" }),
    ResizeObserver: class { observe() {} disconnect() {} },
    requestAnimationFrame: () => 0,
    cancelAnimationFrame: () => {},
    confirm: () => true,
    navigator: {},
    innerWidth: 1280,
    innerHeight: 800,
    fetch: async () => response(401, {}),
  });
  for (const f of files) {
    const { url, code } = source(f);
    vm.runInContext(code, ctx, { filename: url.pathname });
  }
  return { ctx, byId, writes, run: (code) => vm.runInContext(code, ctx) };
}

// The source without its comment lines, for greps that must not trip on prose.
export const codeOnly = (code) => code.split("\n").filter((l) => !l.trim().startsWith("//")).join("\n");

export const SINKS = ["innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function"];
