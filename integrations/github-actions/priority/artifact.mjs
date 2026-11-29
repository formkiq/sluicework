// Verify the downloaded ZIP before extraction, then run bundle/native suite verification.
import { readFileSync } from 'node:fs'
import { authenticateWorkerArtifact } from './queue.mjs'
try {
  const receipt = JSON.parse(readFileSync(process.argv[2], 'utf8'))
  authenticateWorkerArtifact(receipt, readFileSync(process.argv[3]))
} catch (error) { console.error(error.message); process.exitCode = 1 }
