const decode = text => Uint8Array.from(atob(text.replaceAll('-', '+').replaceAll('_', '/')), c => c.charCodeAt(0))
const encode = buffer => btoa(Array.from(new Uint8Array(buffer), b => String.fromCharCode(b)).join(''))
  .replaceAll('+', '-').replaceAll('/', '_').replace(/=+$/, '')

async function post(path, data) {
  const response = await fetch(path, {
    method: 'POST', headers: {'Accept': 'text/html', 'Content-Type': 'application/json', 'Datastar-Request': 'true'},
    body: JSON.stringify(data)
  })
  if (response.headers.has('Frosty-Head-Changed')) location.replace(location.pathname + '?changed=1')
  if (!response.ok) throw new Error(await response.text())
  if (response.headers.get('Content-Type')?.startsWith('text/html')) {
    return new DOMParser().parseFromString(await response.text(), 'text/html').body.firstElementChild
  }
  if (response.status !== 204) return response.json()
}

async function verify(prompt, register) {
  const pk = prompt.options.publicKey
  pk.challenge = decode(pk.challenge)
  if (register) pk.user.id = decode(pk.user.id)
  for (const item of pk.allowCredentials || pk.excludeCredentials || []) item.id = decode(item.id)
  const key = register ? await navigator.credentials.create({publicKey: pk}) : await navigator.credentials.get({publicKey: pk})
  const response = {}
  for (const name of ['clientDataJSON', 'attestationObject', 'authenticatorData', 'signature', 'userHandle']) {
    if (key.response[name]) response[name] = encode(key.response[name])
  }
  if (register && key.response.getTransports) response.transports = key.response.getTransports()
  return {challenge_id: prompt.challenge_id, assertion: {
    id: key.id, type: key.type, rawId: encode(key.rawId), response,
    clientExtensionResults: key.getClientExtensionResults()
  }}
}

function gateAnswer(form) {
  const parts = Array.from(form.querySelectorAll('fieldset'), part => {
    const kind = part.dataset.type
    const text = part.querySelector('textarea').value
    const decision = part.querySelector('select')?.value
    return [part.dataset.part, {kind, text, decision}]
  })
  return form.dataset.promptKind === 'multi_question'
    ? {kind: 'multi_question', answers: Object.fromEntries(parts)}
    : parts[0][1]
}

document.addEventListener('click', async event => {
  const button = event.target.closest('button[data-kind]')
  if (!button) return
  const {kind, target, binding} = button.dataset
  if (kind === 'deny' && button.dataset.confirm && !confirm(button.dataset.confirm)) return
  const notice = document.getElementById('action-notice')
  const comments = kind === 'send_back' ? document.getElementById('comments') : null
  const gate = kind === 'answer_question' ? button.form : null
  if (gate && !gate.reportValidity()) return
  const answer = gate ? gateAnswer(gate) : undefined
  if (gate) gate.querySelectorAll('fieldset').forEach(part => { part.disabled = true })
  if (comments && !comments.reportValidity()) return
  if (comments) comments.readOnly = true
  button.disabled = true
  try {
    let prompt
    if (kind === 'deny') {
      prompt = await post('/batches/' + target + '/deny', {})
    } else if (kind === 'register') {
      const code = document.getElementById('setup-code')
      prompt = await post('/settings/passkeys/register/begin', {setup_code: code.value})
      code.value = ''
    } else {
      prompt = await post('/passkey/begin', {kind, targets: target ? [target] : [], binding, comments: comments?.value, answer})
      const summary = button.closest('.decision').querySelector('.summary')
      if (summary.textContent !== prompt.summary) throw new Error('Action changed. Reload to review it again.')
      notice.textContent = prompt.summary
      prompt = await post('/passkey/finish', await verify(prompt, false))
    }
    if (gate) {
      location.assign('/')
      return
    }
    if (kind === 'approve_rerun') {
      location.reload()
      return
    }
    if (prompt instanceof Element) {
      notice.textContent = ''
      const status = document.getElementById('batch-status')
      if (status) status.textContent = prompt.textContent
      button.closest(kind === 'approve_pr' || kind === 'approve_reviewed_pr' ? '.decision' : '.actionbar').replaceWith(prompt)
      return
    }
    if (prompt) {
      const result = await verify(prompt, true)
      result.label = document.getElementById('key-label').value
      await post('/settings/passkeys/register/finish', result)
    }
    location.reload()
  } catch (error) {
    notice.textContent = error instanceof DOMException ? 'Passkey request cancelled or unavailable.' : error.message
    if (gate) gate.querySelectorAll('fieldset').forEach(part => { part.disabled = false })
    if (comments) comments.readOnly = false
    button.disabled = false
  }
})

document.getElementById('request-rerun')?.addEventListener('submit', async event => {
  event.preventDefault()
  try {
    await post('/reruns/request', Object.fromEntries(new FormData(event.target)))
    location.assign('/')
  } catch (error) {
    document.getElementById('action-notice').textContent = error.message
  }
})

document.addEventListener('click', async event => {
  const button = event.target.closest('button[data-stop-review]')
  if (!button) return
  if (button.dataset.confirm && !confirm(button.dataset.confirm)) return
  button.disabled = true
  try {
    await post(button.dataset.stopReview, {})
    location.reload()
  } catch (error) {
    button.textContent = error.message
    button.disabled = false
  }
})

document.getElementById('limits-form')?.addEventListener('submit', async event => {
  event.preventDefault()
  const notice = document.getElementById('action-notice')
  const form = event.target
  const value = key => {
    if (form.elements[key + '-default']?.checked) return 'default'
    const input = form.elements[key]
    // An untouched field is left alone, so a stale page cannot undo a change made elsewhere.
    return input.value.trim() === input.defaultValue ? 'keep' : input.value.trim()
  }
  const binding = ['max_tasks', 'max_tasks_per_repo', 'budget'].map(key => key + '=' + value(key)).join(';')
  const button = form.querySelector('button[type=submit]')
  button.disabled = true
  try {
    try {
      await post('/settings/limits', {binding})
    } catch (error) {
      if (error.message.trim() !== 'passkey required') throw error
      let prompt = await post('/passkey/begin', {kind: 'change_limits', binding})
      notice.textContent = prompt.summary
      await post('/passkey/finish', await verify(prompt, false))
    }
    location.reload()
  } catch (error) {
    notice.textContent = error instanceof DOMException ? 'Passkey request cancelled or unavailable.' : error.message
    button.disabled = false
  }
})
