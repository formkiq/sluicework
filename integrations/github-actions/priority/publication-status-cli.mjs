import { readFileSync } from 'node:fs'
import { githubAPI } from './github-api.mjs'
import { reportPublicationStatus } from './publication-status.mjs'
try {
  await reportPublicationStatus({
    api: githubAPI({token:process.env.GH_TOKEN,repository:process.env.GITHUB_REPOSITORY}),
    manifest: JSON.parse(readFileSync('.github/sluicework.json','utf8')),
    policy: JSON.parse(readFileSync('.github/sluicework-events.json','utf8')),
    env: process.env,
  })
} catch(error) { console.error(error.message); process.exitCode = 1 }
