// Dashboard action buttons. One delegated click listener sends every
// mutation the dashboard makes (Datastar only does live GET streams).
//
// Convention for a new button:
//   <button data-action="/work/1/stop" data-confirm="Stop this task?"
//           data-payload="{{payload "key" .Key}}">Stop</button>
//   data-action   the POST path (required).
//   data-payload  optional JSON text sent verbatim as the body. Build it with
//                 the payload template function, never by hand.
//   data-confirm  optional text for a native confirm(); cancel sends nothing.
// One click sends at most one request: no retry, no abort. A button whose
// action+payload key is already in flight is ignored. A non-2xx response
// body, or a fixed network message, is shown in <p id="action-result">,
// which only this script writes. A success clears it.
//
// Convention for a form:
//   <form data-action="/repos/o/r/groups" data-arrays="groups">…</form>
//   data-action   the POST path (required). The form's fields are sent as a
//                 JSON object, one string per field name.
//   data-arrays   optional space-separated field names sent as arrays of
//                 every checked or filled value, [] when there are none.
// On success the page goes to the response's Frosty-Location header when it
// has one, and otherwise reloads, unless another form on the page has unsaved
// edits: then it stays put and says so, so those edits aren't lost. Errors
// show in #action-result, as for buttons.
const inflight = new Set()
const NETWORK = 'The action failed; check your connection.'
const SAVED_KEPT = 'Saved. The page did not reload, because another form has unsaved changes.'
const MAX = 300

function result(message) {
  const el = document.getElementById('action-result')
  if (el) el.textContent = message
}

function matching(key) {
  return [...document.querySelectorAll('button[data-action]')].filter(
    b => b.getAttribute('data-action') + b.getAttribute('data-payload') === key)
}

document.addEventListener('click', async event => {
  const button = event.target.closest?.('button[data-action]')
  if (!button) return
  const path = button.getAttribute('data-action')
  const body = button.getAttribute('data-payload')
  const key = path + body
  if (inflight.has(key)) return
  const text = button.getAttribute('data-confirm')
  if (text && !confirm(text)) return
  inflight.add(key)
  button.disabled = true
  button.setAttribute('aria-busy', 'true')
  try {
    const init = {
      method: 'POST',
      headers: {'Datastar-Request': 'true', 'Content-Type': 'application/json'},
      credentials: 'same-origin'
    }
    if (body !== null) init.body = body
    let response
    try {
      response = await fetch(path, init)
    } catch {
      result(NETWORK)
      return
    }
    if (response.ok) {
      result('')
    } else {
      let message
      try {
        message = (await response.text()).trim()
      } catch {
        result(NETWORK)
        return
      }
      result((message || 'The action failed (' + response.status + ').').slice(0, MAX))
    }
  } finally {
    inflight.delete(key)
    for (const b of matching(key)) {
      b.disabled = false
      b.removeAttribute('aria-busy')
    }
    button.disabled = false
    button.removeAttribute('aria-busy')
  }
})

// True when a form's fields differ from what the page was rendered with.
function dirty(form) {
  for (const el of form.elements || []) {
    if (el.type === 'checkbox' || el.type === 'radio') {
      if (el.checked !== el.defaultChecked) return true
    } else if (el.options) {
      for (const o of el.options) if (o.selected !== o.defaultSelected) return true
    } else if ('defaultValue' in el && el.value !== el.defaultValue) {
      return true
    }
  }
  return false
}

document.addEventListener('submit', async event => {
  const form = event.target.closest?.('form[data-action]')
  if (!form) return
  event.preventDefault()
  if (form.getAttribute('aria-busy') === 'true') return
  const arrays = (form.getAttribute('data-arrays') || '').split(/\s+/).filter(Boolean)
  const data = new FormData(form)
  const body = {}
  for (const name of arrays) body[name] = []
  for (const [name, value] of data) {
    if (arrays.includes(name)) body[name].push(value)
    else body[name] = value
  }
  form.setAttribute('aria-busy', 'true')
  try {
    let response
    try {
      response = await fetch(form.getAttribute('data-action'), {
        method: 'POST',
        headers: {'Datastar-Request': 'true', 'Content-Type': 'application/json'},
        credentials: 'same-origin',
        body: JSON.stringify(body)
      })
    } catch {
      result(NETWORK)
      return
    }
    if (response.ok) {
      const next = response.headers.get('Frosty-Location')
      if (next && next.startsWith('/') && !next.startsWith('//')) {
        result('')
        location.assign(next)
      } else if ([...document.querySelectorAll('form[data-action]')].some(f => f !== form && dirty(f))) {
        result(SAVED_KEPT)
      } else {
        result('')
        location.reload()
      }
      return
    }
    let message
    try {
      message = (await response.text()).trim()
    } catch {
      result(NETWORK)
      return
    }
    result((message || 'The action failed (' + response.status + ').').slice(0, MAX))
  } finally {
    form.removeAttribute('aria-busy')
  }
})
