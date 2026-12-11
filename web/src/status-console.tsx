import { createRoot } from 'react-dom/client'
import { Brand } from './ui'
import { RepositoryStatus } from './repository-status'
import type { RepositoryReport } from './repository-status'
import './style.css'

async function load(): Promise<RepositoryReport> {
  const response = await fetch('/api/status', {
    credentials: 'same-origin',
    cache: 'no-store',
    redirect: 'error',
  })
  if (response.status === 401 || response.status === 403) {
    const error = new Error(
      response.status === 403
        ? 'This account is not approved.'
        : 'Sign in to continue.',
    )
    error.name = 'SignInRequired'
    throw error
  }
  if (!response.ok)
    throw new Error('Status sync is unavailable. Try again shortly.')
  return response.json()
}
createRoot(document.getElementById('root')!).render(
  <main className="status-shell">
    <header>
      <div>
        <Brand />
        <small>Repository status · Read only</small>
      </div>
      <button
        onClick={async () => {
          await fetch('/auth/logout', {
            method: 'POST',
            credentials: 'same-origin',
          })
          location.assign('/')
        }}
      >
        Sign out
      </button>
    </header>
    <RepositoryStatus load={load} signIn="/auth/login" />
  </main>,
)
