// Snapshot actions on the memory page. One delegated listener keeps them
// working after the page re-renders over server-sent events.
const notice = () => document.getElementById('memory-notice')

function show(message, bad, link) {
  const el = notice()
  el.className = bad ? 'bad' : ''
  el.textContent = message
  if (link) {
    const a = document.createElement('a')
    a.href = link.href
    a.textContent = link.text
    el.append(' ', a)
  }
}

async function post(path, data) {
  const response = await fetch(path, {
    method: 'POST', headers: {'Accept': 'application/json', 'Content-Type': 'application/json', 'Datastar-Request': 'true'},
    body: JSON.stringify(data)
  })
  if (!response.ok) throw new Error(await response.text())
  if (response.status !== 204) return response.json()
}

document.addEventListener('click', async event => {
  const button = event.target.closest('button[data-memory-action]')
  if (!button) return
  const {memoryAction, repo, number, run} = button.dataset
  let done
  if (memoryAction === 'check') {
    done = async () => { await post('/memory/watches/check', {repo}); show('Checked ' + repo) }
  } else if (memoryAction === 'review') {
    const focus = prompt('Focus for the review (optional)')
    if (focus === null) return
    done = async () => {
      const queued = await post('/memory/reviews/request', {repo, number: Number(number), focus: focus.trim()})
      show('Review queued.', false, {href: queued.path, text: 'Open review ' + queued.id})
    }
  } else if (memoryAction === 'rerun') {
    const reason = prompt('Reason for the rerun')
    if (reason === null || reason.trim() === '') return
    done = async () => {
      await post('/reruns/request', {repo, run_id: run, reason: reason.trim()})
      show('Rerun requested. Approve it with your passkey on the Work page.')
    }
  } else return
  button.disabled = true
  try {
    await done()
  } catch (error) {
    show(error.message, true)
  } finally {
    button.disabled = false
  }
})
