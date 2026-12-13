package githubqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"sluicework/internal/githubapp"
)

// The fixture never contacts GitHub. Run creation is deliberately independent
// of the latest attempt's completion and artifact creation.
type arrivals struct {
	*mockRepository
	files       map[int]*RequestFile
	parents     map[int]map[string]any
	artifacts   []artifact
	fault       map[int]string
	checks      map[int]int
	now         time.Time
	filtered    bool
	failListing error
}

func (a *arrivals) QueueArtifact(ctx context.Context, id int64, digest string) ([]byte, error) {
	if a.fault[int(id)] == "digest" {
		return nil, githubapp.ErrArtifactDigest
	}
	if a.fault[int(id)] == "timeout" {
		return nil, context.DeadlineExceeded
	}
	return json.Marshal(a.files[int(id)])
}
func (a *arrivals) add(id, attempt int, pr bool) {
	sha := strings.Repeat("a", 40)
	f := &RequestFile{Version: 3, BackendID: "test", ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", id), ParentID: int64(id), ParentAttempt: attempt, CheckID: int64(id), CheckSHA: sha, SourceSHA: sha, WorkflowSHA: sha, Ref: "main", Kind: "site", Placement: "prefer-local"}
	r := map[string]any{"id": id, "run_attempt": attempt, "workflow_id": 4, "path": ".github/workflows/ci.yml", "event": "workflow_dispatch", "head_sha": sha, "head_branch": "main", "created_at": a.now, "updated_at": a.now, "status": "completed", "conclusion": "success", "repository": map[string]any{"id": 7, "full_name": "o/r", "private": true}, "head_repository": map[string]string{"full_name": "o/r"}, "actor": map[string]string{"type": "User"}}
	if pr {
		f.PR = id
		f.SourceSHA = strings.Repeat("b", 40)
		f.BaseSHA = strings.Repeat("c", 40)
		r["event"] = "pull_request"
		r["pull_requests"] = []map[string]int{{"number": id}}
	}
	if attempt > 1 {
		r["created_at"] = a.now.Add(-2 * time.Hour)
	}
	a.parents[id] = r
	a.files[id] = f
	item := artifact{ID: int64(id), Created: a.now, Name: fmt.Sprintf("sluicework-request-%d", attempt), Digest: "sha256:" + strings.Repeat("d", 64), Size: 400}
	item.Run.ID, item.Run.SHA = int64(id), sha
	a.artifacts = append(a.artifacts, item)
}
func (a *arrivals) callAPI(method, path string, body any) (any, error) {
	path = strings.TrimPrefix(path, "/repos/o/r")
	var id int
	switch {
	case strings.HasPrefix(path, "/actions/artifacts?"):
		if a.failListing != nil {
			return nil, a.failListing
		}
		return map[string]any{"total_count": len(a.artifacts), "artifacts": a.artifacts}, nil
	case strings.Contains(path, "/actions/workflows/ci.yml/runs?") || strings.HasPrefix(path, "/actions/runs?"):
		var runs []any
		for n := 20; n >= 1; n-- {
			if r := a.parents[n]; r != nil && (n > 6 || a.filtered) {
				runs = append(runs, r)
			}
		}
		return map[string]any{"total_count": len(runs), "workflow_runs": runs}, nil
	case strings.HasPrefix(path, "/actions/runs/"):
		fmt.Sscanf(path, "/actions/runs/%d", &id)
		if a.fault[id] == "deferred_parent" {
			return nil, githubapp.HTTPError(502)
		}
		if strings.Contains(path, "/artifacts?") {
			var items []artifact
			for _, item := range a.artifacts {
				if item.Run.ID == int64(id) {
					items = append(items, item)
				}
			}
			if a.fault[id] == "hidden" || (a.fault[id] == "hide_second" && a.checks[id] == 1) {
				items = nil
			}
			return map[string]any{"total_count": len(items), "artifacts": items}, nil
		}
		return a.parents[id], nil
	case strings.HasPrefix(path, "/pulls/"):
		fmt.Sscanf(path, "/pulls/%d", &id)
		ref := map[string]any{"sha": a.files[id].CheckSHA, "ref": "main", "repo": map[string]string{"full_name": "o/r"}}
		return map[string]any{"state": "open", "head": ref, "base": ref, "user": map[string]string{"type": "User"}, "author_association": "MEMBER"}, nil
	case strings.HasPrefix(path, "/git/commits/"):
		return map[string]any{"parents": []map[string]string{{"sha": strings.Repeat("a", 40)}, {"sha": strings.Repeat("c", 40)}}}, nil
	case strings.HasPrefix(path, "/check-runs/"):
		fmt.Sscanf(path, "/check-runs/%d", &id)
		a.checks[id]++
		if a.fault[id] == "404" {
			return nil, githubapp.HTTPError(404)
		}
		f := a.files[id]
		checkName := "build"
		if a.fault[id] == "foreign_check" {
			checkName = "other"
		}
		return map[string]any{"id": id, "name": checkName, "head_sha": f.CheckSHA, "app": map[string]string{"slug": "github-actions"}, "status": "in_progress", "external_id": fmt.Sprintf("sluicework-v3:%d:%d:%s", id, f.ParentAttempt, f.ID), "output": map[string]string{"title": "Build queued"}}, nil
	case strings.Contains(path, "check_name=Sluicework+queue"):
		return map[string]int{"total_count": 0}, nil
	}
	return a.mockRepository.call(method, path, body)
}
func (a *arrivals) QueueRequest(ctx context.Context, method, path string, body, out any) error {
	if method != "GET" {
		return errors.New("unexpected write")
	}
	m := mockRepository{call: a.callAPI}
	return m.QueueRequest(ctx, method, path, body, out)
}
func arrivalFixture(t *testing.T, kind string) (*Peer, *arrivals, guardedStore) {
	p, m, _ := peerFixture(t)
	q, _ := guardStores(t, kind)
	a := &arrivals{mockRepository: m, files: map[int]*RequestFile{}, parents: map[int]map[string]any{}, checks: map[int]int{}, fault: map[int]string{}, now: p.now()}
	p.Config.Since = a.now.Add(-24 * time.Hour)
	p.Config.Repositories[0].DiscoveryMode = "admit"
	p.Clients["o/r"] = a
	p.Store = q
	p.Now = func() time.Time { return a.now }
	return p, a, q
}
func scanAgain(t *testing.T, p *Peer, a *arrivals) []Request {
	t.Helper()
	// Simulate a new process on every tick.
	fresh := &Peer{Config: p.Config, Clients: p.Clients, Store: p.Store, Now: p.Now}
	ctx := context.WithValue(context.Background(), heartbeatAttemptedKey{}, true)
	rows, err := fresh.Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a.now = a.now.Add(time.Minute)
	return rows
}
func TestDiscoveryBurstAcrossRestarts(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			p, a, q := arrivalFixture(t, kind)
			for i := 1; i <= 6; i++ {
				a.add(i, 1, true)
				if i > 3 {
					a.fault[i] = "hidden"
				}
			}
			take := func(count int) {
				rows := scanAgain(t, p, a)
				if len(rows) != count {
					t.Fatalf("got %d want %d", len(rows), count)
				}
				for i := range rows {
					r := &rows[i]
					if r.PRNumber > 0 && r.CheckSHA == r.SourceSHA {
						t.Fatal("merge identity lost")
					}
					if err := q.Save(context.Background(), r); err != nil {
						t.Fatal(err)
					}
				}
			}
			take(3)
			a.now = a.now.Add(90 * time.Minute)
			a.artifacts = nil
			for i := 4; i <= 6; i++ {
				a.add(i, 2, true)
				delete(a.fault, i)
			}
			for i := 7; i <= 10; i++ {
				a.add(i, 1, false)
			}
			take(7)
			take(0)
			rows, err := q.Active(context.Background())
			if err != nil || len(rows) != 10 {
				t.Fatal(len(rows), err)
			}
		})
	}
}
func TestDiscoveryBackoffVisibilityAndStrictManifest(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			p, a, q := arrivalFixture(t, kind)
			for i := 1; i <= 4; i++ {
				a.add(i, 2, false)
			}
			a.fault[1] = "404"
			a.fault[2] = "hidden"
			a.fault[3] = "timeout"
			prior := a.artifacts[3]
			prior.Name = "sluicework-request-1"
			a.artifacts = append(a.artifacts, prior)
			if got := scanAgain(t, p, a); len(got) != 0 {
				t.Fatal(got)
			}
			delete(a.fault, 1)
			delete(a.fault, 3)
			rows := scanAgain(t, p, a)
			if len(rows) != 2 || a.checks[1] != 3 || a.checks[4] != 0 {
				t.Fatal(len(rows), a.checks)
			}
			for i := range rows {
				if err := q.Save(context.Background(), &rows[i]); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 3; i++ {
				scanAgain(t, p, a)
			}
			state, err := q.(discoveryStore).loadDiscovery(context.Background(), discoveryKey(p.Config, p.Config.Repositories[0]))
			if err != nil || !state.Pending["7:2:2:site"].Delayed || state.Pending["7:4:2:site"].Reason != "unexpected_artifact" {
				t.Fatal(state, err)
			}
			delete(a.fault, 2)
			a.now = a.now.Add(5 * time.Minute)
			if got := scanAgain(t, p, a); len(got) != 1 || got[0].ParentID != 2 {
				t.Fatal(got)
			}
		})
	}
}

type canaryQueue struct {
	*fakeGitHub
	peer        *Peer
	failReceipt bool
}

func (c *canaryQueue) Discover(ctx context.Context) ([]Request, error) {
	return c.peer.Discover(context.WithValue(ctx, heartbeatAttemptedKey{}, true))
}
func (c *canaryQueue) Publish(ctx context.Context, r Request) error {
	if c.failReceipt {
		c.failReceipt = false
		return errors.New("synthetic receipt timeout")
	}
	return nil
}
func TestDiscoveryCanaryThroughReceiptAndStart(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			p, a, q := arrivalFixture(t, kind)
			e, _, gh, _ := fixture()
			adapter := &canaryQueue{gh, p, false}
			e.GitHub = adapter
			e.Store = q
			e.Now = p.Now
			for i := 1; i <= 3; i++ {
				a.add(i, 1, false)
			}
			p.Config.Repositories[0].DiscoveryMode = "observe"
			tick(t, e)
			ctx := context.Background()
			if rows, err := q.Active(ctx); err != nil || len(rows) != 0 {
				t.Fatal("observer admitted artifact-only hints", rows, err)
			}
			p.Config.Repositories[0].DiscoveryMode = "admit"
			for i := 1; i <= 3; i++ {
				a.fault[i] = "404"
			}
			for i := 0; i < 5; i++ {
				a.now = a.now.Add(time.Minute)
				tick(t, e)
			}
			if rows, _ := q.Active(ctx); len(rows) != 0 {
				t.Fatal("missing check authorized work")
			}
			operator := Engine{Store: q, GitHub: p, ID: "test", Now: p.Now}
			info, err := operator.InspectBuild(ctx, "7:1:1:site", false)
			if err != nil || info.Discovery == nil || !info.Discovery.Delayed || info.Discovery.Reason != "check_not_visible" || info.Check != "unavailable" {
				t.Fatal(info, err)
			}
			a.fault = map[int]string{}
			if info, err = operator.InspectBuild(ctx, "7:1:1:site", true); err != nil || !info.RescanQueued {
				t.Fatal(info, err)
			}
			a.now = a.now.Add(4 * time.Minute)
			adapter.failReceipt = true
			if err = e.Tick(ctx); err == nil {
				t.Fatal("missing receipt fault")
			}
			if rows, _ := q.Active(ctx); len(rows) != 3 {
				t.Fatal("lost durable prefix", rows)
			}
			a.now = a.now.Add(time.Minute)
			gh.capacity["linux-x64:linux-runner-01"] = 2
			e = &Engine{Store: q, GitHub: adapter, ID: "test", Now: p.Now}
			tick(t, e)
			if len(gh.dispatches) != 2 {
				t.Fatal(gh.dispatches)
			}
			gh.capacity["linux-x64:linux-runner-01"] = 0
			for _, r := range gh.dispatches {
				start := a.now
				observe(gh, r, Observation{Found: true, ID: r.ParentID + 100, Status: "in_progress", Assigned: true, WorkerStart: &start})
			}
			a.now = a.now.Add(time.Minute)
			tick(t, e)
			rows, err := q.Active(ctx)
			if err != nil || len(rows) != 3 || len(gh.dispatches) != 2 {
				t.Fatal(err, len(rows), len(gh.dispatches))
			}
			report := DescribeQueue(p.Config, rows, a.now)
			running, queued := 0, 0
			for _, item := range report.Items {
				if item.Admitted == nil || item.Admitted.Sub(item.Created) < 5*time.Minute || item.ReceiptPending {
					t.Fatal(item)
				}
				if item.State == "running" && item.WorkerStart != nil {
					running++
				}
				if item.State == "queued" && item.WorkerStart == nil {
					queued++
				}
			}
			if running != 2 || queued != 1 {
				t.Fatal(report)
			}
			info, err = operator.InspectBuild(ctx, "7:1:1:site", false)
			if err != nil || info.Discovery == nil || info.Discovery.Delayed || info.Check != "stale_submission_label" || len(info.Related) != 2 {
				t.Fatal(info, err)
			}
			if _, err = operator.InspectBuild(ctx, "7:1:1:site", true); !errors.Is(err, ErrConflict) {
				t.Fatal("duplicate rescan", err)
			}
		})
	}
}

func TestDiscoveryBackoffStopsFurtherReads(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			p, a, q := arrivalFixture(t, kind)
			a.add(1, 1, false)
			e, _, gh, _ := fixture()
			e.GitHub = &canaryQueue{gh, p, false}
			e.Store = q
			e.Now = p.Now
			a.failListing = artifactProviderPause{until: a.now.Add(3 * time.Minute)}
			if err := e.Tick(context.Background()); githubapp.RetryAt(err).IsZero() {
				t.Fatal("rate limit lost", err)
			}
			a.failListing = nil
			a.now = a.now.Add(time.Minute)
			next := &Engine{ID: e.ID, Store: q, GitHub: e.GitHub, Now: p.Now}
			if err := next.Tick(context.Background()); err == nil || len(a.checks) != 0 {
				t.Fatal("backoff lost", err)
			}
			a.now = a.now.Add(3 * time.Minute)
			tick(t, next)
			if len(a.checks) != 1 {
				t.Fatal("no retry")
			}
		})
	}
}

func TestDiscoveryOverlappingPagesResumeAndDeduplicate(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			p, a, q := arrivalFixture(t, kind)
			repo := p.Config.Repositories[0]
			store := q.(discoveryStore)
			key := discoveryKey(p.Config, repo)
			ctx := context.Background()
			state, _ := decodeDiscovery(nil)
			old := a.mockRepository.call
			shifted := false
			m := &mockRepository{call: func(method, path string, b any) (any, error) {
				if !strings.HasPrefix(path, "/repos/o/r/actions/artifacts?") {
					return old(method, path, b)
				}
				var page int
				fmt.Sscanf(path, "/repos/o/r/actions/artifacts?per_page=50&page=%d", &page)
				total := 52
				if shifted {
					total--
				}
				var items []artifact
				for n := (page-1)*50 + 1; n <= min(total, page*50); n++ {
					id := n
					if shifted {
						id++
					}
					item := artifact{Name: "sluicework-request-1"}
					item.Run.ID = int64(id)
					items = append(items, item)
				}
				return map[string]any{"total_count": total, "artifacts": items}, nil
			}}
			p.Clients[repo.Name] = m
			if err := p.scanPage(ctx, repo, &state, "artifacts", a.now); err != nil {
				t.Fatal(err)
			}
			if state.Cursors["artifacts"].Page != 2 || len(state.Pending) != 50 {
				t.Fatal("first checkpoint")
			}
			if err := store.saveDiscovery(ctx, key, state); err != nil {
				t.Fatal(err)
			}
			if err := store.saveDiscovery(ctx, key, state); !errors.Is(err, ErrConflict) {
				t.Fatal("stale checkpoint accepted", err)
			}
			state, err := store.loadDiscovery(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			shifted = true
			if err = p.scanPage(ctx, repo, &state, "artifacts", a.now); err != nil {
				t.Fatal(err)
			}
			if len(state.Pending) != 52 || state.Pending["7:51:1:"] == nil || state.Cursors["artifacts"].LastComplete.IsZero() {
				t.Fatal("shifted boundary lost or repeated")
			}
		})
	}
}

func TestDiscoveryRejectionsNeverLaunch(t *testing.T) {
	for _, fault := range []string{"actor", "base", "attempt", "duplicate", "digest", "foreign_check", "old", "backend", "workflow", "head"} {
		t.Run(fault, func(t *testing.T) {
			p, a, q := arrivalFixture(t, "sqlite")
			a.add(1, 1, true)
			a.fault[1] = fault
			switch fault {
			case "actor":
				a.parents[1]["actor"] = map[string]string{"type": "Bot"}
			case "head":
				a.parents[1]["head_sha"] = strings.Repeat("b", 40)
			case "base":
				a.files[1].BaseSHA = strings.Repeat("e", 40)
			case "attempt":
				a.files[1].ParentAttempt = 2
			case "duplicate":
				a.artifacts = append(a.artifacts, a.artifacts[0])
			case "old":
				a.parents[1]["created_at"] = a.now.Add(-48 * time.Hour)
			case "workflow":
				a.parents[1]["workflow_id"] = 12
			case "backend":
				a.files[1].BackendID = "other"
			}
			if got := scanAgain(t, p, a); len(got) != 0 {
				t.Fatal("invalid candidate accepted", fault)
			}
			s, err := q.(discoveryStore).loadDiscovery(context.Background(), discoveryKey(p.Config, p.Config.Repositories[0]))
			h := s.Pending["7:1:1:site"]
			if err != nil || h == nil || h.Reason == "" || h.Outcome != "rejected" && h.Outcome != "expired" {
				t.Fatal(fault, h, err)
			}
		})
	}
}
func TestDiscoveryTransientCheckNotNegativelyCached(t *testing.T) {
	p, m, _ := peerFixture(t)
	old := m.call
	calls := 0
	m.call = func(method, path string, b any) (any, error) {
		if strings.HasSuffix(path, "/check-runs/8") {
			calls++
			if calls == 1 {
				return nil, githubapp.HTTPError(404)
			}
		}
		return old(method, path, b)
	}
	for i := 0; i < 2; i++ {
		rows, err := p.Discover(context.Background())
		if err != nil || len(rows) != i {
			t.Fatal(i, rows, err)
		}
	}
}

type failedAdmissionStore struct {
	guardedStore
	discoveryStore
	failed bool
}

func (s *failedAdmissionStore) Save(ctx context.Context, r *Request) error {
	if !s.failed && r.Version == 0 {
		s.failed = true
		return context.DeadlineExceeded
	}
	return s.guardedStore.Save(ctx, r)
}

func TestDiscoverySaveRestartAndIndependentCallbacks(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			p, a, q := arrivalFixture(t, kind)
			a.add(1, 2, true)
			a.add(2, 1, false)
			store := &failedAdmissionStore{guardedStore: q, discoveryStore: q.(discoveryStore)}
			e, _, gh, _ := fixture()
			adapter := &canaryQueue{gh, p, false}
			e.GitHub = adapter
			e.Store = store
			e.Now = p.Now
			gh.capacity["linux-x64:linux-runner-01"] = 2
			ctx := context.Background()
			if err := e.Tick(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
			if len(gh.dispatches) != 1 {
				t.Fatal("save fault blocked unrelated attempt", gh.dispatches)
			}
			a.now = a.now.Add(time.Minute)
			e = &Engine{Store: q, ID: e.ID, GitHub: adapter, Now: p.Now}
			tick(t, e)
			if len(gh.dispatches) != 2 {
				t.Fatal("missing retry", gh.dispatches)
			}
			first, second := gh.dispatches[0], gh.dispatches[1]
			if first.CheckSHA != second.CheckSHA || first.SourceSHA == second.SourceSHA || first.ExternalID() == second.ExternalID() {
				t.Fatal("head conflated with tested revision")
			}
			for i, r := range []Request{second, first} {
				observe(gh, r, Observation{ID: r.ParentID + 200, Found: true, Assigned: true, Status: "completed", Conclusion: "success"})
				a.now = a.now.Add(time.Minute)
				e = &Engine{Store: q, ID: e.ID, GitHub: adapter, Now: p.Now}
				tick(t, e)
				if len(gh.callbacks) != i+1 || gh.callbacks[i].CheckID != r.CheckID || gh.callbacks[i].ParentAttempt != r.ParentAttempt || gh.callbacks[i].SourceSHA != r.SourceSHA {
					t.Fatal("callback routed to another check", gh.callbacks)
				}
			}
			tick(t, e)
			if len(gh.callbacks) != 2 || len(gh.dispatches) != 2 || len(gh.cancels) > 0 {
				t.Fatal("duplicated work or cancelled unrelated head")
			}
		})
	}
}

func TestDiscoveryFreshDuringBacklog(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			p, a, q := arrivalFixture(t, kind)
			repo := p.Config.Repositories[0]
			ctx := context.Background()
			store := q.(discoveryStore)
			k := discoveryKey(p.Config, repo)
			s, err := store.loadDiscovery(ctx, k)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 450; i++ {
				if !s.hint(repo, int64(100+i), 1, "site", "recent", a.now.Add(-time.Hour)) {
					t.Fatal(i)
				}
			}
			if err := store.saveDiscovery(ctx, k, s); err != nil {
				t.Fatal(err)
			}
			a.add(7, 1, false)
			rows := scanAgain(t, p, a)
			if len(rows) != 1 || rows[0].ParentID != 7 {
				t.Fatalf("fresh requests admitted: %d", len(rows))
			}
			s, err = store.loadDiscovery(ctx, k)
			if err != nil {
				t.Fatal(err)
			}
			tried := 0
			for _, h := range s.Pending {
				if !h.Last.IsZero() {
					tried++
				}
			}
			if tried < 2 || tried > 12 || len(s.Pending) != 451 {
				t.Fatalf("tried %d, retained %d", tried, len(s.Pending))
			}
		})
	}
}
func TestDiscoveryArtifactVanishesDuringRevalidation(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			p, a, q := arrivalFixture(t, kind)
			a.add(7, 1, false)
			a.now = a.now.Add(2 * time.Minute)
			a.fault[7] = "hide_second"
			if rows := scanAgain(t, p, a); len(rows) != 0 {
				t.Fatal("admitted without revalidation")
			}
			s, err := q.(discoveryStore).loadDiscovery(context.Background(), discoveryKey(p.Config, p.Config.Repositories[0]))
			if err != nil {
				t.Fatal(err)
			}
			h := s.Pending["7:7:1:site"]
			if h == nil || h.Outcome != "deferred" || h.Reason != "artifact_not_visible" {
				t.Fatalf("unexpected state: %+v", h)
			}
			delete(a.fault, 7)
			if rows := scanAgain(t, p, a); len(rows) != 1 || rows[0].ParentID != 7 {
				t.Fatal("did not recover next tick")
			}
		})
	}
}

func TestDiscoveryBurstKeepsPriorityUntilFirstAttempt(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			p, a, q := arrivalFixture(t, kind)
			repo := p.Config.Repositories[0]
			ctx := context.Background()
			store := q.(discoveryStore)
			k := discoveryKey(p.Config, repo)
			s, err := store.loadDiscovery(ctx, k)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 450; i++ {
				if !s.hint(repo, int64(100+i), 1, "site", "recent", a.now.Add(-time.Hour)) {
					t.Fatal(i)
				}
			}
			for _, h := range s.Pending {
				h.Last = a.now.Add(-time.Minute)
				h.Failures = 1
			}
			if err := store.saveDiscovery(ctx, k, s); err != nil {
				t.Fatal(err)
			}
			for id := 1; id <= 16; id++ {
				a.add(id, 1, false)
			}
			seen := map[int64]bool{}
			for tick := 1; tick <= 3; tick++ {
				if tick == 2 {
					for id := 17; id <= 24; id++ {
						a.add(id, 1, false)
					}
				}
				now := a.now
				rows := scanAgain(t, p, a)
				if len(rows) != 8 {
					t.Fatalf("tick %d: got %d first attempts, want 8", tick, len(rows))
				}
				for i := range rows {
					r := &rows[i]
					if seen[r.ParentID] || (tick <= 2 && r.ParentID > 16) {
						t.Fatalf("tick %d: duplicate or newer run %d displaced burst", tick, r.ParentID)
					}
					seen[r.ParentID] = true
					if err := q.Save(ctx, r); err != nil {
						t.Fatal(err)
					}
				}
				s, err = store.loadDiscovery(ctx, k)
				if err != nil {
					t.Fatal(err)
				}
				older := 0
				for _, h := range s.Pending {
					if h.Run <= 24 && h.Fresh != h.Last.IsZero() {
						t.Fatalf("tick %d: incorrect persisted priority for run %d", tick, h.Run)
					}
					if h.Run >= 100 && h.Last.Equal(now) {
						older++
					}
				}
				if older != 4 {
					t.Fatalf("tick %d: got %d historical attempts, want 4", tick, older)
				}
			}
		})
	}
}

func TestDiscoverySuccessiveBurstsReleaseSavedSlots(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			p, a, q := arrivalFixture(t, kind)
			ctx := context.Background()
			repo := p.Config.Repositories[0]
			store := q.(discoveryStore)
			key := discoveryKey(p.Config, repo)
			s, err := store.loadDiscovery(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			for id := 1000; id < 1450; id++ {
				a.fault[id] = "deferred_parent"
				if !s.hint(repo, int64(id), 1, "site", "recent", a.now.Add(-time.Hour)) {
					t.Fatal(id)
				}
			}
			if err := store.saveDiscovery(ctx, key, s); err != nil {
				t.Fatal(err)
			}
			// Each listing repeats the previous bursts as well as the new arrivals.
			// Nine bursts exceed the full first-page reserve. Restart on every scan.
			for burst := 0; burst < 9; burst++ {
				for i := 0; i < 8; i++ {
					a.add(100+8*burst+i, 1, false)
				}
				if len(a.artifacts) > 40 {
					a.artifacts = a.artifacts[8:]
				}
				rows := scanAgain(t, p, a)
				if len(rows) != 8 {
					t.Fatalf("burst %d: got %d requests", burst, len(rows))
				}
				for i := range rows {
					if rows[i].ParentID < int64(100+8*burst) {
						t.Fatal("duplicate admission")
					}
					if err := q.Save(ctx, &rows[i]); err != nil {
						t.Fatal(err)
					}
				}
				s, err = store.loadDiscovery(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				if len(s.Pending) != 458 {
					t.Fatalf("burst %d: %d pending, want 450 retries and 8 new saves", burst, len(s.Pending))
				}
			}
			if got := scanAgain(t, p, a); len(got) != 0 {
				t.Fatal("replayed saved request")
			}
			rows, err := q.Active(ctx)
			if err != nil || len(rows) != 72 {
				t.Fatal(len(rows), err)
			}
		})
	}
}

func TestAdmissionCacheBoundAndAttemptIsolation(t *testing.T) {
	p, a, _ := arrivalFixture(t, "sqlite")
	repo := p.Config.Repositories[0]
	s, _ := decodeDiscovery(nil)
	for id := 1; id <= 151; id++ {
		s.rememberAdmission(fmt.Sprintf("7:%d:1:site", id), a.now.Add(time.Duration(id)*time.Second))
	}
	now := a.now.Add(3 * time.Minute)
	if len(s.RecentAdmissions) != 150 || s.RecentAdmissions["7:1:1:site"] != 0 {
		t.Fatal("cache did not evict oldest admission")
	}
	for _, kind := range []string{"", "site"} {
		s.hint(repo, 151, 1, kind, "artifacts", now)
	}
	if len(s.Pending) != 0 {
		t.Fatal("prior admission consumed capacity")
	}
	s.hint(repo, 151, 2, "site", "recent", now)
	if s.Pending["7:151:2:site"] == nil {
		t.Fatal("prior admission hid a retry")
	}
	s.hint(repo, 151, 1, "site", "recent", now.Add(15*time.Minute))
	if s.Pending["7:151:1:site"] == nil {
		t.Fatal("expired cache suppressed a durable lookup")
	}
}
