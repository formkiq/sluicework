package githubqueue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	_ "modernc.org/sqlite"
	"sluicework/internal/publication"
)

type guardDynamo struct {
	dynamoMock
	items map[string]map[string]types.AttributeValue
}

func guardKey(item map[string]types.AttributeValue) string {
	return item["id"].(*types.AttributeValueMemberS).Value
}

func (d *guardDynamo) TransactWriteItems(_ context.Context, in *dynamodb.TransactWriteItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	check, put := in.TransactItems[0].ConditionCheck, in.TransactItems[1].Put
	if *check.TableName != *put.TableName || *check.ConditionExpression != "#version = :version" || check.ExpressionAttributeNames["#version"] != "version" || put.Item["expiresAt"] != nil {
		return nil, errors.New("invalid transaction")
	}
	if !reflect.DeepEqual(d.items[guardKey(check.Key)]["version"], check.ExpressionAttributeValues[":version"]) {
		return nil, &types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{Code: pointer("ConditionalCheckFailed")}, {}}}
	}
	return &dynamodb.TransactWriteItemsOutput{}, d.put(&dynamodb.PutItemInput{Item: put.Item, ConditionExpression: put.ConditionExpression, ExpressionAttributeValues: put.ExpressionAttributeValues})
}

type guardedStore interface {
	Store
	RecordReader
	saveConditional(context.Context, *Request, int64) error
}

func guardStores(t *testing.T, kind string) (guardedStore, publication.Store) {
	t.Helper()
	if kind == "sqlite" {
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { db.Close() })
		q, err := NewSQLiteStore(db)
		if err != nil {
			t.Fatal(err)
		}
		p, err := publication.NewSQLite(db)
		if err != nil {
			t.Fatal(err)
		}
		return q, p
	}
	d := &guardDynamo{items: map[string]map[string]types.AttributeValue{}}
	d.put = func(in *dynamodb.PutItemInput) error {
		key := guardKey(in.Item)
		old := d.items[key]
		if key != "lease" && in.ConditionExpression != nil && ((*in.ConditionExpression == "attribute_not_exists(id)" && old != nil) || (*in.ConditionExpression == "#version = :version" && !reflect.DeepEqual(old["version"], in.ExpressionAttributeValues[":version"]))) {
			return &types.ConditionalCheckFailedException{}
		}
		d.items[key] = in.Item
		return nil
	}
	d.get = func(in *dynamodb.GetItemInput) *dynamodb.GetItemOutput {
		return &dynamodb.GetItemOutput{Item: d.items[guardKey(in.Key)]}
	}
	d.query = func(in *dynamodb.QueryInput) *dynamodb.QueryOutput {
		out := &dynamodb.QueryOutput{}
		for _, item := range d.items {
			if reflect.DeepEqual(item["active"], in.ExpressionAttributeValues[":active"]) && in.ExpressionAttributeValues[":cutoff"] == nil {
				out.Items = append(out.Items, item)
			}
		}
		return out
	}
	return &DynamoStore{Table: "test", Client: d}, &publication.DynamoStore{Table: "test", Client: d}
}

type pausePreflight struct {
	*livePreflightGitHub
	pause func()
}

func (p *pausePreflight) DispatchPrepared(ctx context.Context, r Request, b func() error) (int64, error) {
	if p.pause != nil {
		p.pause()
		p.pause = nil
	}
	return p.livePreflightGitHub.DispatchPrepared(ctx, r, b)
}

func TestConditionalGuardAcrossRestoreAndPreflight(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			e, _, gh, now := fixture()
			q, targets := guardStores(t, kind)
			e.Store = q
			e.Publications = &publication.Service{Owner: e.ID, Store: targets, Now: e.Now}
			adapter := &pausePreflight{livePreflightGitHub: &livePreflightGitHub{fakeGitHub: gh}}
			e.GitHub = adapter
			gh.dispatchID = 501
			r := publicationRequest("one", request("one", High, *now).SourceSHA, request("one", High, *now))
			r.Repository, r.Ref, r.WorkflowSHA = "o/r", "main", r.SourceSHA
			r.Conditional = &ConditionalReference{Version: 1, Target: "site", IntentID: "intent", ReleaseID: "release", Generation: 1, DueDigest: publication.Hash([]byte("due")), ManifestDigest: publication.Hash(nil)}
			r.Publication.OperationKey = r.Conditional.IntentID
			v := dispatchTarget(*r.Conditional, r.SourceSHA)
			v.Active.Attempts[0].RunID = 100
			if err := publication.Restore(ctx, targets, publication.Backup{Version: 1, Owner: e.ID, Targets: []publication.State{v}}, e.ID); err != nil {
				t.Fatal(err)
			}
			v, err := targets.Get(ctx, v.Target.Key())
			if err != nil {
				t.Fatal(err)
			}
			save := func() {
				if err := targets.Save(ctx, &v); err != nil {
					t.Fatal(err)
				}
			}
			gh.incoming = []Request{r}
			tick(t, e)
			if _, err = q.Get(ctx, r.Key()); !errors.Is(err, ErrNotFound) {
				t.Fatal("admitted during restore", err)
			}
			gh.incoming = nil
			r.Preflight = &PreflightRetry{Version: 1, AttemptID: "selected", Failures: 1, NotBefore: now.Add(time.Minute)}
			if err = q.Save(ctx, &r); err != nil {
				t.Fatal(err)
			}
			*now = now.Add(2 * time.Minute)
			for _, mode := range []string{"restore", "paused", "dry-run"} {
				v.Target.Enabled = mode != "paused"
				v.RestoreRequired = mode == "restore"
				v.Target.DryRun = mode == "dry-run"
				save()
				tick(t, e)
				got, err := q.Get(ctx, r.Key())
				if err != nil || got.Version != r.Version || got.Attempt != nil || got.Preflight.Failures != 1 || len(adapter.phases) != 0 {
					t.Fatal(mode, got, err)
				}
				if err := (&PublicationProvider{Store: targets}).admission(ctx, RequestFile{Conditional: r.Conditional}, workflowRun{Repository: repoName{ID: 7}}); !errors.Is(err, errConditionalHeld) {
					t.Fatal(mode, err)
				}
			}
			v.Target.DryRun = false
			save()
			stale := v.Revision
			adapter.pause = func() { v.Target.Enabled = false; save() }
			tick(t, e)
			got, err := q.Get(ctx, r.Key())
			if err != nil || got.Attempt != nil || got.State != "queued" || got.Preflight.Failures != 1 || adapter.posts != 0 {
				t.Fatal("pause lost", got, err)
			}
			if err := q.saveConditional(ctx, &got, stale); !errors.Is(err, errConditionalHeld) {
				t.Fatal("stale target revision allowed", err)
			}
			tick(t, e)
			v.Target.Enabled = true
			save()
			restarted := &Engine{Store: q, GitHub: adapter, ID: e.ID, Now: e.Now, Publications: e.Publications}
			tick(t, restarted)
			tick(t, restarted)
			got, err = q.Get(ctx, r.Key())
			if err != nil || adapter.posts != 1 || got.Attempt == nil || got.Attempt.RunID != 501 || got.Attempt.Phase != phasePostPossible || *got.Conditional != *r.Conditional {
				t.Fatal("expected one resumed dispatch", got, err)
			}
			v.Target.Enabled = false
			save()
			tick(t, restarted)
			got, err = q.Get(ctx, r.Key())
			if err != nil || got.Attempt == nil || got.Attempt.RunID != 501 || adapter.posts != 1 {
				t.Fatal("lost assigned worker", got, err)
			}
		})
	}
}

// Keep the real coordinator/queue observation and substitute only the prior
// authenticated inventory and the current source lookup.
type guardCoverage struct {
	publication.Provider
	evidence  publication.Evidence
	inventory []byte
}

func (g guardCoverage) Current(context.Context, publication.Target) (string, error) {
	return g.evidence.SourceSHA, nil
}
func (g guardCoverage) ReconcileLive(context.Context, publication.Target, *publication.State) (*publication.Evidence, []byte, error) {
	return &g.evidence, g.inventory, nil
}

func TestRestoredWorkerNeedsLiveCoverageAndExplicitEnable(t *testing.T) {
	for _, gap := range []string{"accepted", "before-build", "before-publisher"} {
		t.Run(gap, func(t *testing.T) { testRestoredWorker(t, gap) })
	}
}
func testRestoredWorker(t *testing.T, gap string) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			q, targets := guardStores(t, kind)
			peer, m, file := peerFixture(t)
			peer.Store = q
			target := conditionalTarget()
			source := file.SourceSHA
			now := peer.now()
			prior := now.Add(-time.Hour)
			manifest := publication.Manifest{SchemaVersion: 1, Repository: target.Repository, RepositoryID: 7, Ref: "main", Target: "site", SourceSHA: source, Timezone: target.Timezone, GeneratedAt: prior, Generator: publication.Generator{AdapterVersion: "1", HugoVersion: target.HugoVersion, TimezoneDataVersion: target.TimezoneDataVersion, TimezoneProbes: []publication.TimezoneProbe{{At: prior, Offset: "+00:00"}, {At: prior.Add(183 * 24 * time.Hour), Offset: "+00:00"}}}, Complete: true, Entries: []publication.Entry{}}
			raw, _ := json.Marshal(manifest)
			ref := ConditionalReference{Version: 1, Target: "site", IntentID: "intent", ReleaseID: "release", Generation: 1, DueDigest: publication.Hash([]byte("due")), ManifestDigest: publication.Hash(raw)}
			state := dispatchTarget(ref, source)
			state.Generation = 1
			state.Snapshot = &publication.Snapshot{Manifest: manifest, Raw: raw, Digest: ref.ManifestDigest}
			i := &state.Active.Attempts[0]
			i.Kind, i.RunID, i.CreatedAt = "release", 101, now
			if err := publication.Restore(ctx, targets, publication.Backup{Version: 1, Owner: "test", Targets: []publication.State{state}}, "test"); err != nil {
				t.Fatal(err)
			}
			old := m.call
			m.call = func(method, path string, body any) (any, error) {
				if path == "/repos/o/r/actions/runs/101" {
					return map[string]any{"id": 101, "run_attempt": 1, "workflow_id": 4, "path": ".github/workflows/ci.yml", "event": "workflow_dispatch", "head_sha": source, "head_branch": "main", "created_at": now, "display_title": intentTitle(*i), "repository": map[string]any{"id": 7, "full_name": "o/r", "private": true}, "head_repository": map[string]string{"full_name": "o/r"}, "actor": map[string]int64{"id": target.AutomationActorID}, "status": "completed", "conclusion": "success"}, nil
				}
				return old(method, path, body)
			}
			build := Request{ID: "upstream", ParentWorkflow: "ci.yml", CheckID: 28, CheckSHA: source, RepositoryID: 7, Repository: "o/r", ParentID: 101, ParentAttempt: 1, Kind: "site", Ref: "main", SourceSHA: source, WorkflowSHA: source, Conditional: &ref, State: "completed", Conclusion: "success", CallbackSent: true, Attempt: &Attempt{RunID: 42}}
			if gap != "before-build" {
				if err := q.Save(ctx, &build); err != nil {
					t.Fatal(err)
				}
			}
			r := publicationRequest("one", source, request("one", High, now))
			r.Repository, r.Ref, r.WorkflowSHA, r.Conditional = "o/r", "main", source, &ref
			r.Publication.OperationKey = i.ID
			r.Publication.Upstream = &UpstreamBuild{Key: build.Key(), ID: build.ID, WorkerRunID: 42}
			r.Preflight = &PreflightRetry{Version: 1, Failures: 1, AttemptID: "selected", NotBefore: now.Add(-time.Minute)}
			if gap == "accepted" {
				if err := q.Save(ctx, &r); err != nil {
					t.Fatal(err)
				}
			}
			inventory, _ := json.Marshal(publication.Inventory{SchemaVersion: 1, RepositoryID: 7, Target: "site", SourceSHA: source, RenderedAt: prior, Entries: []publication.Entry{}})
			g := &guardCoverage{Provider: &PublicationProvider{Peer: peer, Store: targets}, evidence: publication.Evidence{Version: 2, Target: "site", SourceSHA: source, WorkflowSHA: source, LiveRevision: source, WorkerRunID: 88, ArtifactID: 89, ArtifactDigest: publication.Hash(nil), RenderedAt: prior, InventoryDigest: publication.Hash(inventory)}}
			service := &publication.Service{Store: targets, Owner: "test", Provider: g, Now: peer.Now}
			get := func() publication.State {
				v, err := targets.Get(ctx, target.Key())
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			v := get()
			if gap != "accepted" {
				g.inventory = inventory
				if err := service.Reconcile(ctx, target.Key(), v.Revision); !errors.Is(err, publication.ErrNeedsReconcile) {
					t.Fatal("absence must not clear restore", err)
				}
				g.inventory = nil
				reserveFixture(t, gap, peer, m, file, q, service, v, ref)
			}
			if err := service.Reconcile(ctx, target.Key(), v.Revision); err == nil || !get().RestoreRequired {
				t.Fatal("missing live inventory cleared hold")
			}
			g.inventory = inventory
			if err := service.Reconcile(ctx, target.Key(), v.Revision); err != nil {
				t.Fatal(err)
			}
			v = get()
			if v.RestoreRequired || v.Target.Enabled || v.NextWakeAt != nil || v.Active == nil || v.Active.Attempts[0].ID != i.ID || len(v.Recent) != 0 {
				t.Fatal("reconciliation changed intent or revived execution", v)
			}
			if err := service.Reconcile(ctx, target.Key(), v.Revision-1); !errors.Is(err, publication.ErrConflict) {
				t.Fatal(err)
			}
			e, _, gh, _ := fixture()
			adapter := &livePreflightGitHub{fakeGitHub: gh}
			e.GitHub, e.Publications, e.Store = adapter, service, q
			tick(t, e)
			if adapter.posts != 0 {
				t.Fatal("reconcile alone dispatched")
			}
			v.Target.Enabled = true
			if _, err := service.SaveTarget(ctx, v.Target, v.Revision); err != nil {
				t.Fatal(err)
			}
			tick(t, e)
			restarted := &Engine{ID: e.ID, Store: q, Publications: service, GitHub: adapter, Now: e.Now}
			tick(t, restarted)
			if adapter.posts != 1 {
				t.Fatal("expected exactly one resumed worker", adapter.posts)
			}
			for _, phase := range []string{"", phasePostPossible, phasePreflight} {
				r.Attempt = &Attempt{Protocol: dispatchProtocol, Phase: phase, RunID: 42}
				r.State = "dispatching"
				if heldWorker(target, state.Active, *i, r) {
					t.Fatal("assigned worker considered held")
				}
				r.Attempt.RunID = 0
				if heldWorker(target, state.Active, *i, r) != (phase == phasePreflight) {
					t.Fatal("incorrect ambiguity classification", phase)
				}
			}
		})
	}
}
