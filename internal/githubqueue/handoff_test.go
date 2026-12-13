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

	"sluicework/internal/publication"
)

func reserveFixture(t *testing.T, gap string, peer *Peer, m *mockRepository, file *RequestFile, q guardedStore, service *publication.Service, v publication.State, ref ConditionalReference) {
	t.Helper()
	ctx := context.Background()
	peer.Conditional = &PublicationProvider{Store: service.Store, Peer: peer}
	repo := &peer.Config.Repositories[0]
	repo.Coordinators[0].Deploy = true
	repo.Coordinators = append(repo.Coordinators, Coordinator{File: "publish.yml", Kind: "publish", Check: "publish", WorkerWorkflow: "publisher.yml", Publication: &PublicationRule{Targets: map[string]string{"site": "site"}}})
	file.Version, file.Conditional, file.Placement = 5, &ref, "cloud-only"
	file.ParentID = 101
	if gap == "before-publisher" {
		file.ParentID, file.Kind, file.OperationKey = 1, "publish", ref.IntentID
		file.Upstream = &BuildReference{ParentID: 101, ParentAttempt: 1, Kind: "site"}
	}
	m.artifact, _ = json.Marshal(file)
	digest := "sha256:" + strings.Repeat("d", 64)
	h := HandoffPlan{Version: 1, Store: "test-store", Backend: "test", TargetKey: v.Target.Key(), Revision: v.Revision, ReleaseID: ref.ReleaseID, IntentID: ref.IntentID, SourceSHA: file.SourceSHA, ParentID: file.ParentID, RequestID: file.ID, ArtifactID: 44, Digest: digest, NeverDispatched: true, DispatchEvidence: "review-1", WritersFenced: "review-2", EffectsReviewed: "review-3"}
	if gap == "before-publisher" {
		h.CompletionID, h.CompletionDispatch = 55, "completion-receipt"
	}
	target := v.Target
	old := m.call
	fault := ""
	m.call = func(method, path string, body any) (any, error) {
		if method != "GET" {
			t.Fatal("reservation wrote to GitHub", method, path)
		}
		switch {
		case path == "/repos/o/r":
			return map[string]any{"id": 7, "private": true, "default_branch": "main"}, nil
		case strings.Contains(path, "sluicework-publication.json"):
			policy := map[string]any{"schemaVersion": 1, "targets": []any{map[string]any{"target": "site", "ref": "main", "timezone": target.Timezone, "hugoVersion": target.HugoVersion, "timezoneDataVersion": target.TimezoneDataVersion, "origin": target.Origin, "inventoryPath": target.InventoryPath, "buildWorkflow": "ci.yml", "manifestWorkflow": "index.yml", "stableIdParam": "publicationId", "sections": []string{"blog"}}}}
			raw, _ := json.Marshal(policy)
			return map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString(raw)}, nil
		case strings.HasSuffix(path, "/actions/runs/101") && fault == "wrong-root":
			data, err := old(method, path, nil)
			data.(map[string]any)["actor"] = map[string]any{"type": "Bot", "login": "github-actions[bot]", "id": 41898282}
			return data, err
		case strings.HasSuffix(path, "/actions/workflows/sluicework-complete.yml"):
			return map[string]int{"id": 6}, nil
		case strings.HasSuffix(path, "/actions/runs/55"):
			data, err := old(method, "/repos/o/r/actions/runs/101", nil)
			run := data.(map[string]any)
			run["id"], run["workflow_id"], run["path"], run["updated_at"] = 55, 6, ".github/workflows/sluicework-complete.yml", peer.now()
			switch fault {
			case "wrong-completion":
				run["workflow_id"] = 8
			case "wrong-caller":
				run["actor"] = map[string]int{"id": 41898282}
			case "wrong-source":
				run["head_sha"] = strings.Repeat("b", 40)
			case "late":
				run["created_at"] = peer.now().Add(time.Minute)
			}
			return run, err
		case strings.HasSuffix(path, "/actions/runs/1"):
			data, err := old(method, "/repos/o/r/actions/runs/101", nil)
			parent := data.(map[string]any)
			parent["id"], parent["path"], parent["workflow_id"] = 1, ".github/workflows/publish.yml", 5
			parent["actor"] = map[string]any{"type": "Bot", "login": "github-actions[bot]", "id": 41898282}
			if fault == "wrong-bot" {
				parent["actor"].(map[string]any)["id"] = 123
			}
			if fault == "wrong-workflow" {
				parent["workflow_id"] = 6
			}
			return parent, err
		case strings.HasSuffix(path, "/actions/workflows/publish.yml"):
			return map[string]int{"id": 5}, nil
		case strings.Contains(path, "/artifacts?"):
			items := []any{}
			names := []string{"sluicework-request-1"}
			if gap == "before-publisher" {
				names = append(names, "sluicework-publication-context-1")
			}
			for index, name := range names {
				items = append(items, map[string]any{"id": 44 + index, "name": name, "size_in_bytes": 400, "digest": digest, "created_at": peer.now(), "workflow_run": map[string]any{"id": file.ParentID, "head_sha": file.SourceSHA}})
			}
			return map[string]any{"total_count": len(items), "artifacts": items}, nil
		case strings.HasSuffix(path, "/check-runs/28"):
			return map[string]any{"id": 28, "head_sha": file.SourceSHA, "status": "completed", "conclusion": "success", "app": map[string]string{"slug": "github-actions"}, "external_id": "sluicework-v3:101:1:upstream"}, nil
		case strings.HasSuffix(path, "/check-runs/8"):
			check := "build"
			if gap == "before-publisher" {
				check = "publish"
			}
			if fault == "check" {
				check = "other"
			}
			return map[string]any{"id": 8, "head_sha": file.SourceSHA, "name": check, "status": "in_progress", "app": map[string]string{"slug": "github-actions"}, "external_id": fmt.Sprintf("sluicework-v3:%d:1:%s", file.ParentID, file.ID)}, nil
		case strings.Contains(path, "check_name=Sluicework+queue"):
			if fault == "other-parent" {
				old := Request{ID: "other", ParentID: 3, ParentAttempt: 1, RepositoryID: 7, CheckSHA: file.CheckSHA, SourceSHA: file.SourceSHA, Publication: &Publication{Target: "site", OperationKey: ref.IntentID}}
				raw, _ := json.Marshal(Receipt{Version: 3, BackendID: "test", Request: old})
				return map[string]any{"total_count": 1, "check_runs": []any{map[string]any{"id": 88, "app": map[string]int64{"id": peer.Config.AppID}, "name": "Sluicework queue", "external_id": old.ExternalID(), "output": map[string]string{"text": string(raw)}}}}, nil
			}
			if fault == "receipt" {
				return map[string]any{"total_count": 1, "check_runs": []any{map[string]any{"id": 77, "external_id": fmt.Sprintf("sluicework-queue-v3:%d:1:%s", file.ParentID, file.ID)}}}, nil
			}
			return map[string]int{"total_count": 0}, nil
		case strings.Contains(path, "/runs?event="):
			if fault == "worker" {
				return map[string]any{"total_count": 1, "workflow_runs": []any{map[string]any{"id": 73, "display_title": fmt.Sprintf("Sluicework build %d-1-%s-cloud @ %s", file.ParentID, file.ID, file.SourceSHA)}}}, nil
			}
			if fault == "partial" {
				return map[string]int{"total_count": 1}, nil
			}
			return map[string]int{"total_count": 0}, nil
		}
		return old(method, path, body)
	}
	e := &Engine{ID: "test", Publications: service, GitHub: peer, Store: q, Now: peer.Now}
	reserve := func(plan HandoffPlan) (string, error) { return e.ReserveHandoff(ctx, "test-store", "operator", plan) }
	faults := []string{"wrong-root", "no-proof", "no-fence", "store", "stale", "digest", "check", "receipt", "other-parent", "worker", "partial"}
	if gap == "before-publisher" {
		faults = append(faults, "wrong-completion", "wrong-caller", "wrong-source", "late", "wrong-bot", "wrong-workflow", "no-link")
	} else {
		faults = append(faults, "extra-link")
	}
	for _, fault = range faults {
		bad := h
		switch fault {
		case "no-link":
			bad.CompletionDispatch = ""
		case "extra-link":
			bad.CompletionID = 55
		case "store":
			bad.Store = "other"
		case "no-proof":
			bad.NeverDispatched = false
		case "no-fence":
			bad.WritersFenced = ""
		case "stale":
			bad.Revision++
		case "digest":
			bad.Digest = publication.Hash(nil)
		}
		if _, err := reserve(bad); err == nil {
			t.Fatal("reserved invalid handoff", fault)
		}
	}
	fault = ""
	writer := blockedPublication(peer.now())
	writer.Repository, writer.SourceSHA = target.Repository, strings.Repeat("b", 40)
	if err := q.Save(ctx, &writer); err != nil {
		t.Fatal(err)
	}
	if _, err := reserve(h); !errors.Is(err, ErrConflict) {
		t.Fatal("ignored unresolved writer", err)
	}
	writer.State, writer.CallbackSent, writer.Conclusion = "completed", true, "success"
	if err := q.Save(ctx, &writer); err != nil {
		t.Fatal(err)
	}
	audit, err := reserve(h)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := q.Active(ctx)
	if err != nil || len(rows) != 1 || rows[0].Attempt != nil || rows[0].State != "queued" || audit == "" || rows[0].HandoffAudit != audit || *rows[0].Conditional != ref {
		t.Fatal("expected one private held request", rows, err)
	}
	if _, err := reserve(h); !errors.Is(err, ErrConflict) {
		t.Fatal("duplicate recovery", err)
	}
	current, err := service.Store.Get(ctx, v.Target.Key())
	if err != nil || current.Revision != v.Revision || !current.RestoreRequired || current.Target.Enabled {
		t.Fatal("changed execution authority", err)
	}
}
