package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"sluicework/internal/githubqueue"
	"strings"
	"testing"
	"time"
)

func TestQueueReconciliationInspectionUsesExistingPrivateStoreWithoutAppKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "queue.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := githubqueue.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 40)
	now := time.Now().UTC()
	cfg := githubqueue.Config{BackendID: "test", AppID: 55, InstallationID: 66, StateFile: path, PrivateKeyFile: filepath.Join(dir, "does-not-exist.pem"), Since: now.Add(-time.Hour), Primary: githubqueue.Target{Platform: "linux-x64", Host: "local", Label: "pool"}, Fallback: githubqueue.Target{Platform: "macos-arm64", Host: "local", Label: "mac"}, FallbackMinutes: 2, Repositories: []githubqueue.Repository{{Name: "example-org/site", ID: 7, Branch: "main", HeartbeatSHA: sha, Priority: githubqueue.High, CloudPlatform: "linux-x64", Coordinators: []githubqueue.Coordinator{{File: "ci.yml", Kind: "publish", Check: "Publication", WorkerWorkflow: "publish.yml", Publication: &githubqueue.PublicationRule{Targets: map[string]string{"direct": "website"}}}}}}}
	configFile := filepath.Join(dir, "dispatcher.json")
	raw, _ := json.Marshal(cfg)
	if err = os.WriteFile(configFile, raw, 0600); err != nil {
		t.Fatal(err)
	}
	r := githubqueue.Request{ID: "00000000-0000-4000-8000-000000000001", Repository: cfg.Repositories[0].Name, RepositoryID: 7, SourceSHA: sha, WorkflowSHA: sha, State: "blocked", Publication: &githubqueue.Publication{Target: "website"}, Attempt: &githubqueue.Attempt{RequestID: "selected", RunID: 42, Started: now}}
	if err = store.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err = execute(context.Background(), []string{"github-queue-reconcile", "--config", configFile, "--request-key", r.Key()}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	var plan githubqueue.ResolutionPlan
	if json.Unmarshal(out.Bytes(), &plan) != nil || plan.Binding.RequestID != r.ID || plan.ExpectedVersion != r.Version || plan.Binding.SourceSHA != sha || plan.Binding.Digest == "" {
		t.Fatal("invalid inspection")
	}
	loaded, err := store.Get(context.Background(), r.Key())
	if err != nil || loaded.Version != r.Version || len(loaded.Resolutions) > 0 {
		t.Fatal("inspection changed queue state")
	}
	os.Chmod(configFile, 0644)
	if err = execute(context.Background(), []string{"github-queue-reconcile", "--config", configFile, "--request-key", r.Key()}, strings.NewReader(""), &out); err == nil {
		t.Fatal("publicly readable config accepted")
	}
}
func TestQueueReconciliationRequiresExplicitApplyAndBoundPlan(t *testing.T) {
	for _, args := range [][]string{{"--reserve-handoff", "--request-key", "target"}, {"--reserve-handoff", "--apply", "--resolution", "plan.json", "--request-key", "target"}, {"--apply"}, {"--resolution", "proposal.json"}, {"--table", "queue", "--request-key", "key"}, {"--region", "us-east-1", "--request-key", "key"}} {
		if err := reconcileGitHubQueueCommand(context.Background(), args, &bytes.Buffer{}); err == nil {
			t.Fatal("unsafe argument set accepted", args)
		}
	}
}
