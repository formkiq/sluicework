// Call only after resolveQueuedCompletion authenticated the App-owned receipt.
import { authenticateWorkerArtifact } from './queue.mjs'
import { bundle } from './bundle.mjs'
export function verifyNativeHandoff(receipt, archiveBytes, extractedRoot, trustedConfig) {
  authenticateWorkerArtifact(receipt, archiveBytes)
  if (trustedConfig.executionContract !== 1) throw new Error('Native handoff requires execution contract 1')
  bundle('verify', extractedRoot, trustedConfig, {
    repository: receipt.repository,
    sourceSha: receipt.sourceSha,
    runId: String(receipt.child.id),
    executionPlatform: receipt.execution.platform,
    artifactTarget: receipt.execution.artifactTarget,
  })
}
