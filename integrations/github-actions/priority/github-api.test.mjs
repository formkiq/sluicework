import test from 'node:test'
import assert from 'node:assert/strict'
import { githubAPI as priorityAPI } from './github-api.mjs'
import { githubAPI as legacyAPI } from '../route.mjs'

test('API operation/status diagnostics exclude paths, credentials, bodies and signed URLs in both adapters', async () => {
  for (const create of [priorityAPI, legacyAPI]) {
    for (const status of [404, 403, 429, 503]) {
      let calls = 0
      const api = create({ token: 'SECRET_TOKEN', repository: 'example-org/site', fetcher: async () => {
        calls++
        return { ok: false, status, json: () => { throw new Error('SECRET_BODY') } }
      } })
      await assert.rejects(api('GET', '/commits/SECRET_REVISION/check-runs?signature=SECRET_SIGNED'), error => {
        assert.equal(error.status, status)
        assert.equal(error.operation, 'check-runs')
        assert.match(error.message, /GitHub GET check-runs/)
        assert.ok(error.message.includes(`HTTP ${status}`))
        assert.doesNotMatch(error.message, /SECRET|example-org|signature|Authorization/)
        return true
      })
      assert.equal(calls, 1) // No automatic retries of uncertain work.
    }
    const transport = create({ token: 'SECRET_TOKEN', repository: 'example-org/site', fetcher: async () => { throw new Error('SECRET_SIGNED_URL') } })
    await assert.rejects(transport('POST', '/actions/workflows/SECRET_WORKFLOW/dispatches'), error => !error.message.includes('SECRET') && error.message.includes('request failed'))
    const invalid = create({ token: 'SECRET_TOKEN', repository: 'example-org/site', fetcher: async () => ({ ok: true, status: 200, json: () => { throw new Error('SECRET_BODY') } }) })
    await assert.rejects(invalid('GET', '/check-runs/7'), error => error.status === 200 && !error.message.includes('SECRET') && error.message.includes('response decoding failed'))
  }
})
