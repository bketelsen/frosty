import assert from "node:assert/strict";
import { test } from "node:test";

const attrs = (o) => ({
  attrs: o,
  disabled: false,
  busy: null,
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; },
  setAttribute(k, v) { if (k === "aria-busy") this.busy = v; },
  removeAttribute(k) { if (k === "aria-busy") this.busy = null; },
});
const button = (action, payload, confirm) => {
  const b = attrs({ "data-action": action, ...(payload === undefined ? {} : { "data-payload": payload }), ...(confirm ? { "data-confirm": confirm } : {}) });
  b.closest = () => b;
  return b;
};

let listener;
let submitListener;
let live = [];
let liveForms = [];
const result = { textContent: "start" };
globalThis.document = {
  addEventListener: (type, fn) => { if (type === "click") listener = fn; if (type === "submit") submitListener = fn; },
  getElementById: (id) => (id === "action-result" ? result : null),
  querySelectorAll: (selector) => (selector.startsWith("form") ? liveForms : live),
};
await import("../internal/web/static/actions.js");

const click = (b) => listener({ target: b });
const reply = (status, body = "") => ({ ok: status >= 200 && status < 300, status, text: async () => body });
const tick = () => new Promise((r) => setImmediate(r));

test("a double click sends once, with the right request shape", async () => {
  const calls = [];
  let release;
  globalThis.fetch = (path, init) => { calls.push([path, init]); return new Promise((r) => { release = () => r(reply(204)); }); };
  const b = button("/work/1/retry");
  live = [b];
  const first = click(b);
  await click(b);
  assert.equal(calls.length, 1);
  assert.equal(b.disabled, true);
  assert.equal(b.busy, "true");
  const [path, init] = calls[0];
  assert.equal(path, "/work/1/retry");
  assert.equal(init.method, "POST");
  assert.equal(init.headers["Datastar-Request"], "true");
  assert.equal(init.headers["Content-Type"], "application/json");
  assert.equal(init.credentials, "same-origin");
  assert.equal(init.signal, undefined);
  release();
  await first;
  assert.equal(b.disabled, false);
  assert.equal(b.busy, null);
  const second = click(b);
  assert.equal(calls.length, 2);
  release();
  await second;
});

test("two keys on one path both send and the payload is verbatim", async () => {
  const calls = [];
  const pending = [];
  globalThis.fetch = (path, init) => { calls.push(init.body); return new Promise((r) => pending.push(() => r(reply(200)))); };
  const a = button("/memory/watches/pause", '{"paused":true,"repo":"a/b"}');
  const c = button("/memory/watches/pause", '{"paused":true,"repo":"c/d"}');
  live = [a, c];
  const p = [click(a), click(c)];
  assert.deepEqual(calls, ['{"paused":true,"repo":"a/b"}', '{"paused":true,"repo":"c/d"}']);
  pending.forEach((f) => f());
  await Promise.all(p);
});

test("a 409 body that resolves later lands in #action-result", async () => {
  let resolveText;
  globalThis.fetch = async () => ({ ok: false, status: 409, text: () => new Promise((r) => { resolveText = r; }) });
  const b = button("/work/2/stop");
  live = [b];
  globalThis.confirm = () => true;
  const p = click(b);
  await tick();
  resolveText("  task already finished \n");
  await p;
  assert.equal(result.textContent, "task already finished");
});

test("a network error shows the fixed text and does not retry; success clears", async () => {
  let n = 0;
  globalThis.fetch = async () => { n++; throw new TypeError("offline"); };
  const b = button("/work/3/retry");
  live = [b];
  await click(b);
  assert.equal(n, 1);
  assert.equal(result.textContent, "The action failed; check your connection.");
  globalThis.fetch = async () => reply(204);
  await click(b);
  assert.equal(result.textContent, "");
});

test("cancelling the confirm sends nothing", async () => {
  let n = 0;
  let asked;
  globalThis.fetch = async () => { n++; return reply(204); };
  globalThis.confirm = (t) => { asked = t; return false; };
  const b = button("/work/4/withdraw", undefined, "Withdraw this task?");
  live = [b];
  await click(b);
  assert.equal(n, 0);
  assert.equal(asked, "Withdraw this task?");
  assert.equal(b.disabled, false);
  globalThis.confirm = () => true;
  await click(b);
  assert.equal(n, 1);
});

test("the lock releases after the node is replaced", async () => {
  let release;
  let n = 0;
  globalThis.fetch = () => { n++; return new Promise((r) => { release = () => r(reply(204)); }); };
  const old = button("/work/5/retry");
  live = [old];
  const p = click(old);
  const fresh = button("/work/5/retry");
  fresh.disabled = true;
  fresh.busy = "true";
  live = [fresh];
  await click(fresh);
  assert.equal(n, 1, "a second click on the replacement is still blocked");
  release();
  await p;
  assert.equal(fresh.disabled, false);
  assert.equal(fresh.busy, null);
  const again = click(fresh);
  assert.equal(n, 2);
  release();
  await again;
});

test("a network error while reading a failed body shows the fixed text, no retry", async () => {
  let n = 0;
  globalThis.fetch = async () => { n++; return { ok: false, status: 500, text: async () => { throw new TypeError("terminated"); } }; };
  const b = button("/work/9/retry");
  live = [b];
  await click(b);
  await tick();
  assert.equal(n, 1);
  assert.equal(result.textContent, "The action failed; check your connection.");
});

// Forms: fields stand in for FormData's entries, in document order.
const form = (action, fields, arrays) => {
  const f = attrs({ "data-action": action, ...(arrays ? { "data-arrays": arrays } : {}) });
  f.fields = fields;
  f.closest = () => f;
  return f;
};
globalThis.FormData = class { constructor(f) { this.fields = f.fields; } [Symbol.iterator]() { return this.fields[Symbol.iterator](); } };
const nav = { reloads: 0, assigned: [] };
globalThis.location = { reload: () => { nav.reloads++; }, assign: (p) => { nav.assigned.push(p); } };
const formReply = (status, body = "", headers = {}) => ({ ...reply(status, body), headers: { get: (k) => headers[k] ?? null } });
const submit = async (f) => { let prevented = false; await submitListener({ target: f, preventDefault: () => { prevented = true; } }); return prevented; };

test("a form posts its fields as JSON with arrays, then reloads", async () => {
  const calls = [];
  globalThis.fetch = async (path, init) => { calls.push([path, init]); return formReply(204); };
  nav.reloads = 0;
  const f = form("/repos/o/r/groups", [["purpose", "x"], ["groups", "a"], ["groups", "b"]], "groups");
  assert.equal(await submit(f), true);
  assert.equal(calls.length, 1);
  const [path, init] = calls[0];
  assert.equal(path, "/repos/o/r/groups");
  assert.equal(init.method, "POST");
  assert.equal(init.headers["Datastar-Request"], "true");
  assert.equal(init.headers["Content-Type"], "application/json");
  assert.deepEqual(JSON.parse(init.body), { groups: ["a", "b"], purpose: "x" });
  assert.equal(nav.reloads, 1);
  assert.equal(f.busy, null);
});

test("an array with nothing checked is sent as [] and Frosty-Location navigates", async () => {
  let sent;
  globalThis.fetch = async (path, init) => { sent = JSON.parse(init.body); return formReply(204, "", { "Frosty-Location": "/repos/o/r" }); };
  nav.reloads = 0; nav.assigned = [];
  await submit(form("/repos/add", [["repo", "o/r"]], "groups"));
  assert.deepEqual(sent, { groups: [], repo: "o/r" });
  assert.deepEqual(nav.assigned, ["/repos/o/r"]);
  assert.equal(nav.reloads, 0);
});

test("a Frosty-Location that is not a path is ignored", async () => {
  globalThis.fetch = async () => formReply(204, "", { "Frosty-Location": "https://example.com/" });
  nav.reloads = 0; nav.assigned = [];
  await submit(form("/repos/add", [["repo", "o/r"]]));
  assert.deepEqual(nav.assigned, []);
  assert.equal(nav.reloads, 1);
});

test("a failed form shows the answer and stays on the page", async () => {
  globalThis.fetch = async () => formReply(400, "Use owner/name, for example frostyard/nsl.\n");
  nav.reloads = 0; nav.assigned = [];
  const f = form("/repos/add", [["repo", "https://github.com/o/r"]]);
  await submit(f);
  assert.equal(result.textContent, "Use owner/name, for example frostyard/nsl.");
  assert.equal(nav.reloads, 0);
  assert.equal(f.busy, null);
  globalThis.fetch = async () => { throw new Error("offline"); };
  await submit(f);
  assert.equal(result.textContent, "The action failed; check your connection.");
});

test("a save keeps the page when another form has unsaved edits", async () => {
  globalThis.fetch = async () => formReply(204);
  nav.reloads = 0;
  const saved = form("/repos/o/r/attributes", [["purpose", "x"]]);
  const other = form("/repos/o/r/groups", [], "groups");
  other.elements = [{ type: "checkbox", checked: true, defaultChecked: false }];
  liveForms = [saved, other];
  await submit(saved);
  assert.equal(nav.reloads, 0);
  assert.match(result.textContent, /unsaved changes/);
  other.elements = [{ type: "checkbox", checked: false, defaultChecked: false }, { tagName: "SELECT", options: [{ selected: true, defaultSelected: true }] }, { type: "text", value: "a", defaultValue: "a" }];
  await submit(saved);
  assert.equal(nav.reloads, 1);
  assert.equal(result.textContent, "");
  liveForms = [];
});

test("a protocol-relative Frosty-Location is ignored", async () => {
  globalThis.fetch = async () => formReply(204, "", { "Frosty-Location": "//example.com/x" });
  nav.reloads = 0; nav.assigned = [];
  await submit(form("/repos/add", [["repo", "o/r"]]));
  assert.deepEqual(nav.assigned, []);
  assert.equal(nav.reloads, 1);
});

const field = (value) => ({ type: "text", value, defaultValue: value, disabled: false });

test("a form is locked while it saves and its saved values become the baseline", async () => {
  let release;
  globalThis.fetch = () => new Promise((r) => { release = () => r(formReply(204)); });
  nav.reloads = 0;
  const purpose = field("old");
  const saved = form("/repos/o/r/attributes", [["purpose", "new"]]);
  saved.elements = [purpose];
  purpose.value = "new";
  const other = form("/repos/o/r/groups", [], "groups");
  const box = { type: "checkbox", checked: true, defaultChecked: false, disabled: false };
  other.elements = [box];
  liveForms = [saved, other];
  const pending = submit(saved);
  await tick();
  assert.equal(purpose.disabled, true);
  release();
  await pending;
  assert.equal(purpose.disabled, false);
  assert.equal(purpose.defaultValue, "new");
  assert.equal(nav.reloads, 0);
  // Saving the other form next finds nothing unsaved, so the page reloads.
  globalThis.fetch = async () => formReply(204);
  await submit(other);
  assert.equal(box.defaultChecked, true);
  assert.equal(nav.reloads, 1);
  liveForms = [];
});

test("adding a repository doesn't navigate away from unsaved edits", async () => {
  globalThis.fetch = async () => formReply(204, "", { "Frosty-Location": "/repos/o/r" });
  nav.reloads = 0; nav.assigned = [];
  const add = form("/repos/add", [["repo", "o/r"]]);
  const group = form("/groups/save", []);
  group.elements = [field("")];
  group.elements[0].value = "GUI apps";
  liveForms = [add, group];
  await submit(add);
  assert.deepEqual(nav.assigned, []);
  assert.equal(nav.reloads, 0);
  assert.match(result.textContent, /\/repos\/o\/r/);
  liveForms = [];
});
