import assert from "node:assert/strict";
import { test } from "node:test";
import { applyFetchEvent, applyVisibility } from "../internal/web/static/live.js";

const main = { getAttribute: () => "@get('/live/work')" };
const other = { getAttribute: () => "@post('/action')" };
// A nested action button: no data-init of its own, but its live <main> is an ancestor.
const nested = { getAttribute: () => null, closest: () => main };
const badge = () => ({ dataset: {}, textContent: "Live" });

test("retrying shows Reconnecting, retries-failed shows Offline", () => {
  const b = badge();
  applyFetchEvent(b, { type: "error", el: main });
  assert.equal(b.textContent, "Reconnecting");
  assert.equal(b.dataset.state, "reconnecting");
  applyFetchEvent(b, { type: "retrying", el: main });
  assert.equal(b.textContent, "Reconnecting");
  applyFetchEvent(b, { type: "retries-failed", el: main });
  assert.equal(b.textContent, "Offline");
  assert.equal(b.dataset.state, "offline");
});

test("an error after retries-failed does not undo Offline", () => {
  const b = badge();
  applyFetchEvent(b, { type: "retries-failed", el: main });
  applyFetchEvent(b, { type: "error", el: main });
  assert.equal(b.textContent, "Offline");
});

test("a replaced badge is Live again and drops again", () => {
  const b = badge(); // the server patch swaps in a fresh badge
  assert.equal(applyFetchEvent(b, { type: "started", el: main }), null);
  assert.equal(b.textContent, "Live");
  applyFetchEvent(b, { type: "retrying", el: main });
  assert.equal(b.textContent, "Reconnecting");
});

test("events from other requests and a missing badge are ignored", () => {
  const b = badge();
  assert.equal(applyFetchEvent(b, { type: "error", el: other }), null);
  assert.equal(applyFetchEvent(b, { type: "error", el: undefined }), null);
  assert.equal(b.textContent, "Live");
  assert.equal(applyFetchEvent(null, { type: "error", el: main }), null);
});

test("a clean stream end with no retry shows Offline, and stays Offline", () => {
  const b = badge();
  applyFetchEvent(b, { type: "started", el: main });
  applyFetchEvent(b, { type: "finished", el: main });
  assert.equal(b.textContent, "Offline");
  assert.equal(b.dataset.state, "offline");
  applyFetchEvent(b, { type: "finished", el: main });
  assert.equal(b.textContent, "Offline");
});

test("a replaced badge after a finished stream is Live again", () => {
  const b = badge();
  applyFetchEvent(b, { type: "finished", el: main });
  const fresh = badge(); // server patch on reconnect
  assert.equal(fresh.textContent, "Live");
  assert.equal(applyFetchEvent(fresh, { type: "started", el: main }), null);
});

test("requests nested under the live host do not change the badge", () => {
  const b = badge();
  for (const type of ["error", "retrying", "retries-failed", "finished"]) {
    assert.equal(applyFetchEvent(b, { type, el: nested }), null);
  }
  assert.equal(b.textContent, "Live");
  assert.equal(b.dataset.state, undefined);
});

test("a hidden-tab abort and resume is not Live until the first patch", () => {
  let b = badge(); // Live
  // Datastar aborts on hide and refetches on return, with no fetch event.
  assert.equal(applyVisibility(b), "reconnecting");
  assert.equal(b.textContent, "Reconnecting");
  assert.equal(applyVisibility(b), "reconnecting"); // return to visible
  // The resumed fetch has no response yet: started must not restore Live.
  assert.equal(applyFetchEvent(b, { type: "started", el: main }), "reconnecting");
  assert.equal(b.textContent, "Reconnecting");
  b = badge(); // first patch of the resumed stream replaces the badge
  assert.equal(b.textContent, "Live");
  assert.equal(applyVisibility(null), null);
});

test("visibility changes do not undo Offline", () => {
  const b = badge();
  applyFetchEvent(b, { type: "retries-failed", el: main });
  assert.equal(applyVisibility(b), "offline");
  assert.equal(b.textContent, "Offline");
});
