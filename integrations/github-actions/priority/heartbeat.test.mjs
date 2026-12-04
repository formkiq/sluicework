import test from 'node:test'
import assert from 'node:assert/strict'
import { queueReady, dispatcherHeartbeatMaxAgeMs, dispatcherHeartbeatFutureToleranceMs } from './queue.mjs'

const now = Date.parse('2026-12-01T12:00:00Z')
const binding = { appId: 55, backendId: 'example-backend', heartbeatSha: 'a'.repeat(40) }
const manifest = { version: 3, dispatcher: binding, defaultBranch: 'main' }
const payload = { version: 3, backendId: binding.backendId, ready: true, at: new Date(now).toISOString() }
const check = { app: { id: 55 }, external_id: 'sluicework-dispatcher:example-backend', head_sha: binding.heartbeatSha,
  status: 'completed', conclusion: 'neutral', output: { text: JSON.stringify(payload) } }
function api(checks, listing) {
  return async (method, path) => {
    assert.equal(method, 'GET')
    if (path.startsWith('/contents/')) return { content: Buffer.from(JSON.stringify(manifest)).toString('base64') }
    return listing || { total_count: checks.length, check_runs: checks }
  }
}
const record = health => ({ ...check, output: { text: JSON.stringify(health) } })

test('heartbeat errors distinguish failure states without echoing untrusted text or identities', async () => {
  const cases = [
    ['missing', [], undefined],
    ['missing', [{ ...check, app: { id: 99 } }], undefined],
    ['missing', [{ ...check, external_id: 'sluicework-dispatcher:other' }], undefined],
    ['missing', [{ ...check, head_sha: 'b'.repeat(40) }], undefined],
    ['ambiguous', [check, check], undefined],
    ['malformed', [{ ...check, output: { text: 'SECRET_BODY not JSON https://signed.invalid/?secret=SECRET' } }], undefined],
    ['malformed', [record(null)], undefined],
    ['malformed', [record({ ...payload, backendId: 'SECRET_BACKEND' })], 0],
    ['malformed', [record({ ...payload, version: 2 })], 0],
    ['malformed', [record({ ...payload, at: 'SECRET_TIMESTAMP' })], undefined],
    ['malformed', [record({ ...payload, at: 42 })], undefined],
    ['malformed', [record({ ...payload, ready: 'true' })], 0],
    ['stale', [record({ ...payload, at: new Date(now - 360_001).toISOString() })], 360_001],
    ['future-dated', [record({ ...payload, at: new Date(now + 30_001).toISOString() })], -30_001],
    ['unready', [record({ ...payload, ready: false })], 0],
    ['unready', [{ ...check, status: 'in_progress' }], 0],
    ['unready', [{ ...check, conclusion: 'failure' }], 0],
  ]
  for (const [kind, checks, age] of cases) {
    await assert.rejects(queueReady(api(checks), manifest, now), error => {
      assert.match(error.message, new RegExp(`heartbeat is ${kind}`))
      assert.match(error.message, /expiry=360000ms/)
      assert.match(error.message, /future tolerance=30000ms/)
      assert.equal(error.ageMs, age)
      if (age !== undefined) assert.ok(error.message.includes(`observed age=${age}ms`))
      assert.doesNotMatch(error.message, /SECRET|signed\.invalid|other|example-backend/)
      return true
    })
  }
})

test('six-minute expiry and thirty-second future tolerance retain their exact boundaries', async () => {
  assert.equal(dispatcherHeartbeatMaxAgeMs, 360_000)
  assert.equal(dispatcherHeartbeatFutureToleranceMs, 30_000)
  for (const age of [-30_000, 0, 120_000, 240_001, 360_000]) {
    await queueReady(api([record({ ...payload, at: new Date(now - age).toISOString() })]), manifest, now)
  }
})

test('malformed and incomplete check listings fail closed with bounded API use', async () => {
  for (const listing of [{ total_count: 1, check_runs: [] }, { total_count: 1, check_runs: [null] }, { total_count: '1', check_runs: [check] }]) {
    await assert.rejects(queueReady(api([], listing), manifest, now), /heartbeat is malformed/)
  }
})

test('readiness preserves the API error and status rather than mislabeling an API outage as missing', async () => {
  for (const status of [404, 403, 429, 503]) {
    const rejected = Object.assign(new Error('GitHub GET check-runs request rejected'), { status })
    await assert.rejects(queueReady(async () => { throw rejected }, manifest, now), error => error === rejected && error.status === status)
  }
})
