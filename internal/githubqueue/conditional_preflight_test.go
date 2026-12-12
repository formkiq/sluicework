package githubqueue

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"sluicework/internal/githubapp"
	"sluicework/internal/publication"
)

type failedConditionalRead struct{ publication.Store }

func (failedConditionalRead) Get(context.Context, string) (publication.State, error) {
	return publication.State{}, githubapp.HTTPError(502)
}

func TestConditionalWorkerLookupFailureRemainsBeforePOST(t *testing.T) {
	p, m, r := authenticatedDispatchFixture(t)
	r.Conditional = &ConditionalReference{Version: 1, Target: "site", ReleaseID: "release", IntentID: "intent"}
	p.Conditional = &PublicationProvider{Store: failedConditionalRead{}}
	posts, barriers := 0, 0
	old := m.call
	m.call = func(method, path string, body any) (any, error) {
		if method == "POST" {
			posts++
		}
		return old(method, path, body)
	}
	_, err := p.DispatchPrepared(context.Background(), r, func() error { barriers++; return nil })
	if !notAttempted(err) || !errors.Is(err, githubapp.HTTPError(502)) || posts != 0 || barriers != 0 {
		t.Fatal("conditional store failure became an uncertain worker POST", err, posts, barriers)
	}
}

func TestConditionalCoordinatorCrossesDurablePOSTBoundary(t *testing.T) {
	for _, mode := range []string{"success", "policy-read", "source-read", "changed-source", "admission", "boundary", "lost-post"} {
		t.Run(mode, func(t *testing.T) {
			peer, m, _ := peerFixture(t)
			peer.Config.Repositories[0].Coordinators[0].Deploy = true
			peer.Config.Repositories[0].Coordinators = append(peer.Config.Repositories[0].Coordinators, Coordinator{File: "publish.yml", Kind: "publish", Check: "publish", WorkerWorkflow: "publisher.yml", Publication: &PublicationRule{Targets: map[string]string{"site": "site"}}})
			target := conditionalTarget()
			intent := publication.Intent{ID: "00000000-0000-4000-8000-000000000001", Kind: "release", SourceSHA: strings.Repeat("a", 40), CreatedAt: peer.now()}
			policy := map[string]any{"schemaVersion": 1, "targets": []any{map[string]any{"target": "site", "ref": "main", "timezone": "Etc/UTC", "hugoVersion": target.HugoVersion, "timezoneDataVersion": target.TimezoneDataVersion, "origin": target.Origin, "inventoryPath": target.InventoryPath, "buildWorkflow": "ci.yml", "manifestWorkflow": "index.yml", "stableIdParam": "publicationId", "sections": []string{"blog"}}}}
			posts, barriers := 0, 0
			m.call = func(method, path string, body any) (any, error) {
				switch {
				case path == "/repos/o/r":
					return map[string]any{"id": 7, "default_branch": "main", "private": true}, nil
				case strings.Contains(path, "sluicework-publication.json"):
					if mode == "policy-read" {
						return nil, githubapp.HTTPError(502)
					}
					raw, _ := json.Marshal(policy)
					return map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString(raw)}, nil
				case strings.Contains(path, "/git/ref/"):
					if mode == "source-read" {
						return nil, githubapp.HTTPError(502)
					}
					sha := intent.SourceSHA
					if mode == "changed-source" {
						sha = strings.Repeat("b", 40)
					}
					return map[string]any{"object": map[string]string{"sha": sha}}, nil
				case strings.Contains(path, "check-runs") && method == "GET":
					return map[string]any{"total_count": 0, "check_runs": []any{}}, nil
				case strings.Contains(path, "check-runs") && method == "POST":
					if mode == "admission" {
						return nil, githubapp.HTTPError(502)
					}
					return map[string]any{"id": 8}, nil
				case strings.HasSuffix(path, "/dispatches"):
					posts++
					if barriers != 1 {
						t.Fatal("coordinator POST preceded phase persistence")
					}
					if mode == "lost-post" {
						return nil, context.DeadlineExceeded
					}
					return map[string]any{"workflow_run_id": 501}, nil
				}
				return nil, fmt.Errorf("unexpected synthetic operation %s %s", method, path)
			}
			provider := &PublicationProvider{Peer: peer}
			id, err := provider.DispatchPrepared(context.Background(), target, intent, nil, func() error {
				barriers++
				if mode == "boundary" {
					return context.DeadlineExceeded
				}
				return nil
			})
			if mode == "success" {
				if err != nil || id != 501 || posts != 1 {
					t.Fatal("selected coordinator not recorded", err, id, posts)
				}
			} else if mode == "lost-post" {
				if err == nil || notAttempted(err) || posts != 1 {
					t.Fatal("POST outcome lost its uncertainty", err)
				}
			} else if !notAttempted(err) || posts != 0 {
				t.Fatal("preflight failure reached POST", err, posts)
			}
		})
	}
}

type failedPublicationScan struct {
	publication.Store
	err error
}

func (s failedPublicationScan) List(context.Context) ([]publication.Summary, error) {
	return nil, s.err
}

type discoveryCount struct {
	*fakeGitHub
	calls int
}

func (g *discoveryCount) Discover(c context.Context) ([]Request, error) {
	g.calls++
	return g.fakeGitHub.Discover(c)
}

func TestConditionalFailureDoesNotStarveBuildsAndRateLimitStillStopsCalls(t *testing.T) {
	for _, limited := range []bool{false, true} {
		e, _, github, now := fixture()
		failure := error(githubapp.HTTPError(502))
		if limited {
			failure = fixedPreflightPause{until: now.Add(10 * time.Minute)}
		}
		e.Publications = &publication.Service{Store: failedPublicationScan{err: failure}}
		github.incoming = []Request{request("healthy-publication-neighbor", High, *now)}
		github.capacity[github.incoming[0].Policy.Primary.Key()] = 1
		count := &discoveryCount{fakeGitHub: github}
		e.GitHub = count
		err := e.Tick(context.Background())
		if limited {
			if githubapp.RetryAt(err).IsZero() || len(github.dispatches) != 0 || count.calls != 0 {
				t.Fatal("conditional provider pause allowed more GitHub calls", err)
			}
		} else if !errors.Is(err, failure) || len(github.dispatches) != 1 || count.calls != 1 {
			t.Fatal("failed conditional target stalled an unrelated build", err)
		}
	}
}
