export function githubAPI({ token, repository, fetcher = fetch }) {
  if (!token || !/^[\w.-]+\/[\w.-]+$/.test(repository || '')) throw new Error('GitHub token and repository are required')
  return async (method, path, body) => {
    const response = await fetcher(`https://api.github.com/repos/${repository}${path}`, {
      method, signal: AbortSignal.timeout(30_000), redirect: 'error',
      headers: { authorization: `Bearer ${token}`, accept: 'application/vnd.github+json', 'content-type': 'application/json', 'x-github-api-version': '2022-11-28' },
      body: body === undefined ? undefined : JSON.stringify(body),
    })
    if (!response.ok) { const error = new Error(`GitHub ${method} ${path.split('?')[0]} returned ${response.status}`); error.status = response.status; throw error }
    return response.status === 204 ? undefined : response.json()
  }
}
