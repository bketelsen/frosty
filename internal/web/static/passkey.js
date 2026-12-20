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

document.addEventListener('click', async event => {
  const button = event.target.closest('button[data-kind]')
  if (!button) return
  const {kind, target, binding} = button.dataset
  const notice = document.getElementById('action-notice')
  const comments = kind === 'send_back' ? document.getElementById('comments') : null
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
      prompt = await post('/passkey/begin', {kind, targets: target ? [target] : [], binding, comments: comments?.value})
      const summary = button.closest('.decision').querySelector('.summary')
      if (summary.textContent !== prompt.summary) throw new Error('Action changed. Reload to review it again.')
      notice.textContent = prompt.summary
      prompt = await post('/passkey/finish', await verify(prompt, false))
    }
    if (prompt instanceof Element) {
      notice.textContent = ''
      const status = document.getElementById('batch-status')
      if (status) status.textContent = prompt.textContent
      button.closest(kind === 'approve_pr' ? '.decision' : '.actionbar').replaceWith(prompt)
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
    if (comments) comments.readOnly = false
    button.disabled = false
  }
})
