export function githubAPI({ token, repository, fetcher = fetch }) {
  if (!token || !/^[\w.-]+\/[\w.-]+$/.test(repository || '')) throw new Error('GitHub token and repository are required')
  return async (method, path, body) => {
    // Operation labels are fixed; never render repository paths, query strings,
    // fetch errors, response bodies, authorization headers or signed URLs.
    const parts = String(path).split(/[?#]/)[0].split('/')
    const known = ['check-runs', 'workflows', 'runs', 'artifacts', 'runners', 'variables', 'contents', 'commits', 'git']
    const operation = known.find(part => parts.includes(part)) || 'api-request'
    const verb = ['GET','POST','PATCH','PUT','DELETE','HEAD'].includes(method) ? method : 'request'
    const fail = (stage, status) => {
      const error = new Error(`GitHub ${verb} ${operation}${Number.isInteger(status) ? ` (HTTP ${status})` : ''}: ${stage}`)
      if (Number.isInteger(status)) error.status = status
      error.operation = operation
      throw error
    }
    let response
    try {
      response = await fetcher(`https://api.github.com/repos/${repository}${path}`, {
        method, signal: AbortSignal.timeout(30_000), redirect: 'error',
        headers: { authorization: `Bearer ${token}`, accept: 'application/vnd.github+json', 'content-type': 'application/json', 'x-github-api-version': '2022-11-28' },
        body: body === undefined ? undefined : JSON.stringify(body),
      })
    } catch { fail('request failed') }
    if (!response.ok) fail('request rejected', response.status)
    if (response.status === 204) return undefined
    try { return await response.json() } catch { fail('response decoding failed', response.status) }
  }
}
