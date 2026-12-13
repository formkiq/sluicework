import { useCallback, useEffect, useRef, useState } from 'react'
import { ArrowUpRight, Clock3, GitBranch, RefreshCw } from 'lucide-react'
import { api } from './api'
import { Badge, Empty, ErrorMessage, Heading, Panel } from './ui'
import './repository-status.css'

type Link = { name: string; state: string; url?: string }
type Run = Link & {
  id: number
  branch: string
  sha: string
  pr?: number
  updatedAt: string
}
type Repository = {
  name: string
  url: string
  branch?: string
  sha?: string
  priority?: string
  ci: string
  checks: Link[]
  runs: Run[]
  deployments: {
    environment: string
    sha: string
    state: string
    updatedAt: string
    url?: string
  }[]
  syncedAt?: string
  issue?: string
  deploymentIssue?: string
  partial: boolean
}
type Item = {
  id: string
  repository: string
  pr?: number
  branch: string
  sha: string
  kind: string
  priority: string
  createdAt: string
  parentId?: number
  parentAttempt?: number
  admittedAt?: string
  workerStartedAt?: string
  receiptPending?: boolean
  state: string
  conclusion?: string
  stage: string
  target: string
  reason: string
  reasonCode: string
  deadline?: string
  url: string
  workerUrl?: string
  deploymentTarget?: string
  deploymentGate?: string
  order?: number
  ahead: number
  blockers: { id: string; repository: string; pr?: number; url: string }[]
}
export type RepositoryReport = {
  configured: boolean
  generatedAt: string
  repositories: Repository[]
  queue: {
    source: string
    syncedAt?: string
    items: Item[]
    partial: boolean
    issue?: string
  }
}
const loadAdmin = () => api<RepositoryReport>('/github/status')
const ago = (iso: string | undefined, now: number) => {
  if (!iso) return 'Not synced yet'
  const seconds = Math.max(0, Math.floor((now - Date.parse(iso)) / 1000))
  return seconds < 60
    ? 'Just now'
    : seconds < 3600
      ? `${Math.floor(seconds / 60)}m ago`
      : `${Math.floor(seconds / 3600)}h ago`
}
const interval = (from?: string, to?: string | number) => {
  if (!from || !to) return 'unavailable'
  const ms = (typeof to === 'number' ? to : Date.parse(to)) - Date.parse(from)
  if (!Number.isFinite(ms) || ms < 0) return 'unavailable'
  const seconds = Math.floor(ms / 1000)
  return seconds < 60 ? `${seconds}s` : `${Math.floor(seconds / 60)}m ${seconds % 60}s`
}
const stale = (iso: string | undefined, now: number) =>
  !iso || now - Date.parse(iso) > 180_000
const External = ({
  href,
  children,
}: {
  href?: string
  children: React.ReactNode
}) =>
  href ? (
    <a href={href} target="_blank" rel="noreferrer">
      {children}
      <ArrowUpRight size={13} aria-label="Open GitHub" />
    </a>
  ) : (
    <span>{children}</span>
  )

export function RepositoryStatus({
  load = loadAdmin,
  signIn,
}: {
  load?: () => Promise<RepositoryReport>
  signIn?: string
}) {
  const [report, setReport] = useState<RepositoryReport>(),
    [error, setError] = useState(''),
    [busy, setBusy] = useState(false)
  const [filter, setFilter] = useState('all'),
    [search, setSearch] = useState(''),
    [now, setNow] = useState(Date.now()),
    [auth, setAuth] = useState(false)
  const pending = useRef(false),
    mounted = useRef(true)
  const refresh = useCallback(async () => {
    if (pending.current) return
    pending.current = true
    setBusy(true)
    try {
      const fresh = await load()
      if (mounted.current) {
        setReport(fresh)
        setError('')
        setAuth(false)
        setNow(Date.now())
      }
    } catch (e) {
      if (mounted.current) {
        setError((e as Error).message)
        setAuth(!!signIn && (e as Error).name === 'SignInRequired')
      }
    } finally {
      pending.current = false
      if (mounted.current) setBusy(false)
    }
  }, [load, signIn])
  useEffect(() => {
    mounted.current = true
    void refresh()
    const timer = setInterval(() => {
      setNow(Date.now())
      if (!document.hidden) void refresh()
    }, 60_000)
    const visible = () => {
      if (!document.hidden) void refresh()
    }
    document.addEventListener('visibilitychange', visible)
    return () => {
      mounted.current = false
      clearInterval(timer)
      document.removeEventListener('visibilitychange', visible)
    }
  }, [refresh])
  const matches = (repo: string, priority: string = '') =>
    (filter === 'all' || priority === filter) &&
    repo.toLowerCase().includes(search.toLowerCase())
  const queue = report?.queue,
    items = queue?.items.filter((i) => matches(i.repository, i.priority)) || []
  const repositories =
    report?.repositories.filter((r) =>
      matches(
        r.name,
        r.priority ||
          queue?.items.find((i) => i.repository === r.name)?.priority,
      ),
    ) || []
  const running = queue?.items.filter((i) => i.state === 'running').length || 0
  const attention =
    queue?.items.filter((i) =>
      ['reconciliation', 'dispatch_uncertain', 'spot_reconciliation'].includes(
        i.reasonCode,
      ),
    ).length || 0
  return (
    <div className="repository-status">
      <Heading
        title="Repository status"
        description="CI, deployment and the work waiting ahead."
        action={
          <button onClick={() => void refresh()} disabled={busy}>
            <RefreshCw size={16} className={busy ? 'spinning' : ''} />
            {busy ? 'Syncing…' : 'Refresh'}
          </button>
        }
      />
      {auth && signIn ? (
        <section className="status-signin">
          <GitBranch size={28} />
          <h2>Sign in with GitHub</h2>
          <p>Use an account approved by this console’s administrator.</p>
          <a className="button primary" href={signIn}>
            Continue with GitHub <ArrowUpRight size={16} />
          </a>
        </section>
      ) : (
        <>
          {error && (
            <ErrorMessage>
              {error}
              {report && ' Last known data remains below.'}
            </ErrorMessage>
          )}
          {!report ? (
            !error && <p role="status">Reading repository and queue status…</p>
          ) : !report.configured ? (
            <Empty title="No connected repositories">
              Connect a GitHub App in Settings to see repository status.
            </Empty>
          ) : (
            <>
              <div className="status-summary">
                <div>
                  <b>{report.repositories.length}</b>
                  <span>Connected repositories</span>
                </div>
                <div>
                  <b>{queue?.items.filter((i) => i.order).length || 0}</b>
                  <span>Waiting or reconciling</span>
                </div>
                <div>
                  <b>{running}</b>
                  <span>Running</span>
                </div>
                <div className={attention ? 'needs-attention' : ''}>
                  <b>{attention}</b>
                  <span>Awaiting reconciliation</span>
                </div>
              </div>
              <div className="status-filters">
                <label>
                  Find repository
                  <input
                    type="search"
                    placeholder="Search repositories"
                    value={search}
                    onChange={(e) => setSearch(e.target.value)}
                  />
                </label>
                <label>
                  Priority
                  <select
                    value={filter}
                    onChange={(e) => setFilter(e.target.value)}
                  >
                    <option value="all">All priorities</option>
                    <option value="high">High priority</option>
                    <option value="low">Low priority</option>
                  </select>
                </label>
                <span>Auto-refresh every minute</span>
              </div>
              <Panel
                title="Priority queue"
                action={
                  <span
                    className={
                      'status-freshness ' +
                      (stale(queue?.syncedAt, now) ? 'stale' : '')
                    }
                  >
                    {ago(queue?.syncedAt, now)}
                  </span>
                }
              >
                <div className="status-note">
                  <p>
                    Eligible work is considered by priority, then queue age.
                    Running jobs continue; different runner pools may work
                    concurrently. Position is precedence, not a start-time
                    estimate.
                  </p>
                  {queue?.partial && (
                    <p className="status-caution">
                      <strong>Partial queue view.</strong>{' '}
                      {queue.issue ||
                        'The bounded snapshot may omit work. Positions and counts cover only the visible requests.'}
                    </p>
                  )}
                  {!queue?.partial && queue?.issue && (
                    <p className="status-caution">{queue.issue}</p>
                  )}
                  {stale(queue?.syncedAt, now) && (
                    <p className="status-caution">
                      Queue data is stale or not synced. Waiting reasons may
                      have changed.
                    </p>
                  )}
                </div>
                {!items.length ? (
                  <Empty
                    title={
                      search || filter !== 'all'
                        ? 'No matching requests'
                        : 'No active requests in this snapshot'
                    }
                  >
                    {queue?.partial
                      ? 'Some queued work may be outside this view.'
                      : 'Completed CI runs and GitHub-reported deployments appear below.'}
                  </Empty>
                ) : (
                  <ol className="status-queue">
                    {items.map((item) => (
                      <li key={item.repository + ':' + item.id}>
                        <span
                          className={
                            'queue-position ' +
                            (item.state === 'running' ? 'is-running' : '')
                          }
                          aria-label={
                            item.order
                              ? `Queue precedence ${item.order}`
                              : item.state
                          }
                        >
                          {item.order ||
                            (item.state === 'running' ? '▶' : '✓')}
                        </span>
                        <div className="queue-entry">
                          <div className="queue-title">
                            <External href={item.url}>
                              {item.repository}
                              {item.pr ? ` · PR #${item.pr}` : ''}
                            </External>
                            <span className={'priority-label ' + item.priority}>
                              {item.priority} priority
                            </span>
                            <Badge value={item.conclusion || item.state} />
                          </div>
                          <p className="queue-reason">{item.reason}</p>
                          <div className="queue-meta">
                            <span>
                              {item.kind}
                              {item.deploymentTarget
                                ? ` → ${item.deploymentTarget}`
                                : ''}
                            </span>
                            <span>
                              {item.stage} · {item.target}
                            </span>
                            <span>Submitted {ago(item.createdAt, now)}</span>
                            {item.parentId && item.parentAttempt && (
                              <span>Run {item.parentId} · Attempt {item.parentAttempt}</span>
                            )}
                            <span>Admission delay {interval(item.createdAt, item.admittedAt)}</span>
                            <span>Runner wait {interval(item.admittedAt, item.workerStartedAt ||
                              (!item.conclusion && ['queued', 'dispatching', 'waiting-spot'].includes(item.state) ? now : undefined))}</span>
                            {item.ahead > 0 && (
                              <span>
                                {item.ahead} earlier waiting request
                                {item.ahead === 1 ? '' : 's'} in this pool
                              </span>
                            )}
                          </div>
                          {item.receiptPending && (
                            <p className="status-caution">Admitted. GitHub receipt pending. Follow the dispatcher state here.</p>
                          )}
                          {item.deadline && (
                            <p className="queue-deadline">
                              <Clock3 size={14} />
                              {Date.parse(item.deadline) > now
                                ? 'Current decision window ends '
                                : 'Decision window elapsed '}
                              {new Date(item.deadline).toLocaleString()} ·
                              evaluated on the next dispatcher tick
                            </p>
                          )}
                          {item.deploymentGate && (
                            <p className="queue-gate">{item.deploymentGate}</p>
                          )}
                          {item.blockers.length > 0 && (
                            <p className="queue-gate">
                              Target reserved by:{' '}
                              {item.blockers.map((blocker) => (
                                <External key={blocker.id} href={blocker.url}>
                                  {blocker.repository}
                                  {blocker.pr ? ` #${blocker.pr}` : ''}
                                </External>
                              ))}
                            </p>
                          )}
                          {item.workerUrl && (
                            <External href={item.workerUrl}>
                              Selected worker
                            </External>
                          )}
                        </div>
                      </li>
                    ))}
                  </ol>
                )}
              </Panel>
              <div className="status-repositories">
                {repositories.map((repo) => (
                  <section className="panel status-repository" key={repo.name}>
                    <header>
                      <div>
                        <External href={repo.url}>
                          <h2>{repo.name}</h2>
                        </External>
                        <span className="muted">
                          {repo.branch || 'Default branch unknown'}
                          {repo.sha && ` · ${repo.sha.slice(0, 7)}`}
                        </span>
                      </div>
                      {repo.priority && (
                        <span className={'priority-label ' + repo.priority}>
                          {repo.priority}
                        </span>
                      )}
                    </header>
                    <div className="repository-ci">
                      <span>Default-branch CI</span>
                      <Badge value={repo.ci} />
                    </div>
                    {repo.issue && (
                      <p className="status-caution">{repo.issue}</p>
                    )}
                    <div className="repository-deployments">
                      <h3>Deployments</h3>
                      {repo.deploymentIssue ? (
                        <p className="status-caution">{repo.deploymentIssue}</p>
                      ) : repo.deployments.length ? (
                        repo.deployments.map((d) => (
                          <div key={d.environment}>
                            <External href={d.url}>{d.environment}</External>
                            <code>{d.sha.slice(0, 7)}</code>
                            <Badge value={d.state} />
                          </div>
                        ))
                      ) : (
                        <p className="muted">
                          No GitHub deployment records reported. A successful
                          build alone does not confirm deployment.
                        </p>
                      )}
                    </div>
                    <details>
                      <summary>
                        {repo.runs.length} recent workflow runs · checks and
                        details
                      </summary>
                      <h3>
                        Checks for {repo.sha?.slice(0, 7) || 'default branch'}
                      </h3>
                      {repo.checks.length ? (
                        repo.checks.map((check, n) => (
                          <div className="status-detail" key={n}>
                            <External href={check.url}>{check.name}</External>
                            <Badge value={check.state} />
                          </div>
                        ))
                      ) : (
                        <p className="muted">
                          No checks reported for this revision.
                        </p>
                      )}
                      <h3>Recent workflows</h3>
                      {repo.runs.map((run) => (
                        <div className="status-detail" key={run.id}>
                          <div>
                            <External href={run.url}>{run.name}</External>
                            <small>
                              {run.pr ? `PR #${run.pr} · ` : ''}
                              {run.branch} · {run.sha.slice(0, 7)}
                            </small>
                          </div>
                          <Badge value={run.state} />
                        </div>
                      ))}
                    </details>
                    <footer
                      className={stale(repo.syncedAt, now) ? 'stale' : ''}
                    >
                      {stale(repo.syncedAt, now) ? 'Stale · ' : 'Synced · '}
                      {ago(repo.syncedAt, now)}
                      {repo.partial && ' · limited recent history'}
                    </footer>
                  </section>
                ))}
              </div>
            </>
          )}
        </>
      )}
    </div>
  )
}
