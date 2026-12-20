// Keeps the #live badge in step with Datastar's live stream. Datastar
// dispatches `datastar-fetch` on the document with detail {type, el}. A drop
// shows "Reconnecting" while it retries and "Offline" once retries are spent.
// The server's first patch of a (re)connected stream replaces the badge with
// "Live", which clears the state set here.
export const STATES = {
  retrying: ["reconnecting", "Reconnecting"],
  error: ["reconnecting", "Reconnecting"],
  "retries-failed": ["offline", "Offline"],
  // A stream that ends cleanly (EOF) finishes without retrying: it is closed.
  finished: ["offline", "Offline"],
};

// isLiveStream reports whether the event came from the live request itself:
// the element that carries the live data-init. Descendants such as action
// buttons issue their own requests and must not match.
export function isLiveStream(el) {
  const init = el && el.getAttribute ? el.getAttribute("data-init") : "";
  return Boolean(init) && init.includes("@get('/live/");
}

// applyFetchEvent updates the badge for one event and returns the state shown.
export function applyFetchEvent(badge, detail) {
  if (!badge || !detail || !isLiveStream(detail.el)) return null;
  if (detail.type === "started") return badge.dataset.state || null;
  const next = STATES[detail.type];
  if (!next) return null;
  // An error or finish after the last failed retry must not undo "Offline".
  if ((detail.type === "error" || detail.type === "finished") && badge.dataset.state === "offline") return "offline";
  badge.dataset.state = next[0];
  badge.textContent = next[1];
  return next[0];
}

// applyVisibility covers Datastar's silent hide/resume: its GET defaults to
// openWhenHidden:false, so hiding the tab aborts the stream and returning
// starts a new fetch, neither emitting a fetch event. The badge must not read
// Live while no stream is attached, so any visibility change shows
// "Reconnecting"; the resumed stream's first patch replaces the badge with
// "Live". An Offline badge stays Offline until that patch arrives too.
export function applyVisibility(badge) {
  if (!badge) return null;
  if (badge.dataset.state === "offline") return "offline";
  badge.dataset.state = "reconnecting";
  badge.textContent = "Reconnecting";
  return "reconnecting";
}

if (typeof document !== "undefined" && document.addEventListener) {
  document.addEventListener("datastar-fetch", (event) => {
    applyFetchEvent(document.getElementById("live"), event.detail);
  });
  document.addEventListener("visibilitychange", () => {
    applyVisibility(document.getElementById("live"));
  });
}
