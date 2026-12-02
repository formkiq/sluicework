// Render only reviewed fixture files; no Docker, registry, AWS or GitHub calls.
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { parseArgs } from 'node:util'
const source = path.join(path.dirname(fileURLToPath(import.meta.url)), 'smoke')
export async function prepareSmoke(images, output) {
  const fields = { jobImage: 'REVIEWED_JOB_IMAGE', dockerfileBaseImage: 'REVIEWED_DOCKERFILE_BASE_IMAGE', actionImage: 'REVIEWED_ACTION_IMAGE', runtimeImage: 'REVIEWED_RUNTIME_IMAGE' }
  if (!images || typeof images !== 'object' || Array.isArray(images) || Object.keys(images).some(key => !Object.hasOwn(fields, key) && key !== 'jobCredentials')) throw new Error('Explicit image references and optional job credential selection required')
  for (const field of Object.keys(fields)) {
    const image = images?.[field]
    if (typeof image !== 'string' || !/^[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}$/.test(image) || /[\r\n]/.test(image)) throw new Error('Four reviewed digest-pinned image references required')
  }
  if (images.jobCredentials !== undefined && typeof images.jobCredentials !== 'boolean') throw new Error('Explicit job credential selection required')
  if (typeof output !== 'string' || !path.isAbsolute(output)) throw new Error('Absolute new output directory required')
  await mkdir(output, { mode: 0o700 }) // EEXIST prevents overwriting a checkout.
  for (const name of ['worker.fragment.yml', 'coordinator.example.yml', 'infrastructure.fragment.json', 'stack-parameters.fragment.json', 'completion.fragment.yml', 'image.Dockerfile',
    'dockerfile-action/Dockerfile', 'dockerfile-action/action.yml', 'dockerfile-action/entrypoint.sh', 'dockerfile-action/post.sh',
    'image-action/action.yml', 'post-check/action.yml', 'post-check/main.mjs', 'post-check/verify.mjs']) {
    await mkdir(path.dirname(path.join(output, name)), { recursive: true })
    let text = await readFile(path.join(source, name), 'utf8')
    for (const [field, placeholder] of Object.entries(fields)) text = text.replaceAll(placeholder, images[field])
    // Only GitHub secret references are rendered. Never accept literal registry
    // credentials or copy job pull authentication into action build contexts.
    text = text.replace('REVIEWED_JOB_CREDENTIALS', images.jobCredentials ?
      '      credentials:\n        username: ${{ secrets.SMOKE_REGISTRY_USERNAME }}\n        password: ${{ secrets.SMOKE_REGISTRY_PASSWORD }}' : '')
    await writeFile(path.join(output, name), text, { mode: name.endsWith('.sh') ? 0o755 : 0o644, flag: 'wx' })
  }
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    const { values } = parseArgs({ options: { 'job-image': { type: 'string' }, 'dockerfile-base-image': { type: 'string' }, 'action-image': { type: 'string' }, 'runtime-image': { type: 'string' }, 'job-credentials': { type: 'boolean', default: false }, output: { type: 'string' } } })
    await prepareSmoke({ jobImage: values['job-image'], dockerfileBaseImage: values['dockerfile-base-image'], actionImage: values['action-image'], runtimeImage: values['runtime-image'], jobCredentials: values['job-credentials'] }, values.output)
  } catch { console.error('Smoke fixture rendering failed; provide four reviewed digest pins, optional --job-credentials and a new absolute --output directory'); process.exitCode = 1 }
}
