// Runs under a repository-owned GITHUB_TOKEN, never with the dispatcher App key.
// One event-driven callback updates the original Actions-owned publication check.
const sha = value => typeof value === 'string' && /^[a-f0-9]{40}$/.test(value)
const uuid = value => typeof value === 'string' && /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/.test(value)
const positive = value => Number.isSafeInteger(Number(value)) && Number(value) > 0
const demand = (ok, message) => { if (!ok) throw Error(message) }
export async function reportPublicationStatus({ api, manifest, policy, env }) {
  const binding = manifest.dispatcher
  demand(binding && positive(binding.appId) && binding.backendId === policy.dispatcher?.backendId && binding.appId === policy.dispatcher?.appId, 'Untrusted dispatcher binding')
  demand(env.GITHUB_EVENT_NAME === 'workflow_dispatch' && env.GITHUB_REF_NAME === policy.defaultBranch, 'Status callback must run from the protected default branch')
  demand(uuid(env.REQUEST_ID) && sha(env.SOURCE_SHA) && positive(env.PARENT_RUN_ID) && positive(env.PARENT_ATTEMPT) && /^[a-f0-9]{64}$/.test(env.STATUS_FINGERPRINT || ''), 'Invalid status callback identity')
  const external = `sluicework-queue-v3:${env.PARENT_RUN_ID}:${env.PARENT_ATTEMPT}:${env.REQUEST_ID}`
  async function receipt() {
    const matches = [], seen = new Set()
    let total
    for (let page = 1; page <= 10; page++) {
      const list = await api('GET', `/commits/${env.SOURCE_SHA}/check-runs?check_name=Sluicework%20queue&filter=all&per_page=100&page=${page}`)
      demand(Number.isSafeInteger(list.total_count) && list.total_count >= 0 && list.total_count <= 1000 && Array.isArray(list.check_runs), 'Incomplete queue receipt listing')
      total ??= list.total_count
      demand(total === list.total_count && list.check_runs.length === Math.min(100, Math.max(0, total - (page - 1) * 100)), 'Inconsistent queue receipt pagination')
      for (const c of list.check_runs) {
        demand(positive(c.id) && !seen.has(c.id), 'Ambiguous queue receipt listing'); seen.add(c.id)
        if (c.app?.id === binding.appId && c.name === 'Sluicework queue' && c.head_sha === env.SOURCE_SHA && c.external_id === external) matches.push(c)
      }
      if (page * 100 >= total) break
    }
    demand(matches.length === 1 && (matches[0].output?.text || '').length <= 256 * 1024, 'Missing or ambiguous App-owned publication receipt')
    const payload = JSON.parse(matches[0].output.text), r = payload.request
    demand(payload.version === 3 && payload.backendId === binding.backendId && r?.id === env.REQUEST_ID && r.repository === env.GITHUB_REPOSITORY && r.parentId === Number(env.PARENT_RUN_ID) && r.parentAttempt === Number(env.PARENT_ATTEMPT) && r.checkSha === env.SOURCE_SHA && r.sourceSha === env.SOURCE_SHA && positive(r.checkId) && r.publication, 'Publication receipt identity differs')
    const rule = policy.coordinators?.[r.parentWorkflow]
    demand(rule?.publication && rule.kind === r.kind && rule.publication.targets?.[r.publication.upstream?.kind || 'direct'] === r.publication.target, 'Publication target is not approved')
    return r
  }
  const r = await receipt(), notice = r.publicationNotice
  if (notice?.current !== env.STATUS_FINGERPRINT) return false // obsolete callback
  demand(typeof notice.title === 'string' && notice.title.length <= 255 && typeof notice.summary === 'string' && notice.summary.length <= 60000, 'Invalid publication status output')
  const check = await api('GET', `/check-runs/${r.checkId}`)
  demand(check.id === r.checkId && check.name === policy.coordinators[r.parentWorkflow].check && check.app?.slug === 'github-actions' && check.head_sha === r.checkSha && check.external_id === `sluicework-v3:${r.parentId}:${r.parentAttempt}:${r.id}`, 'Original publication check identity differs')
  if (check.status === 'completed') return false
  const current = await receipt()
  if (current.publicationNotice?.current !== env.STATUS_FINGERPRINT || current.checkId !== r.checkId) return false
  const abandoned = current.publicationReconciled === true && current.state === 'failed' && current.conclusion === 'cancelled'
  const rejected = current.state === 'failed' && current.conclusion === 'failure' && !current.attempt
  if (['completed', 'failed'].includes(current.state) && !abandoned && !rejected) return false // completion owns terminal worker results
  await api('PATCH', `/check-runs/${r.checkId}`, {
    status: abandoned || rejected ? 'completed' : 'in_progress', ...(abandoned || rejected ? { conclusion: rejected ? 'failure' : 'cancelled' } : {}),
    output: { title: notice.title, summary: notice.summary },
  })
  return true
}
