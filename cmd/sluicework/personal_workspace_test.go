package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sluicework/internal/personalworkspace"
)

func TestPersonalWorkspaceCLIStartsPausedAndPreparationCannotApprove(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("private workspaces deliberately refuse root")
	}
	dir := filepath.Join(t.TempDir(), "workspace")
	var out bytes.Buffer
	call := func(args ...string) error {
		out.Reset()
		return execute(context.Background(), append([]string{"personal-agent", "workspace"}, args...), strings.NewReader(""), &out)
	}
	if err := call("status", "--dir", dir); err != nil {
		t.Fatal(err)
	}
	var status struct {
		Paused bool  `json:"paused"`
		Tasks  []any `json:"tasks"`
	}
	if json.Unmarshal(out.Bytes(), &status) != nil || !status.Paused || len(status.Tasks) != 0 {
		t.Fatal("new workspace was enabled", out.String())
	}
	task := personalworkspace.Task{ID: "fixture-review", Name: "Synthetic review", Account: "personal", Repository: "example-org/site", Branch: "main", Prompt: "Review only approved synthetic fixtures.", Cron: "0 6 * * *", Timezone: "UTC", Expires: time.Now().Add(24 * time.Hour), TimeoutMinutes: 30}
	definition := filepath.Join(t.TempDir(), "task.json")
	raw, _ := json.Marshal(task)
	if err := os.WriteFile(definition, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := call("prepare", "--dir", dir, "--file", definition); err != nil {
		t.Fatal(err)
	}
	if err := call("approve", "--dir", dir, "--task", task.ID); err == nil || !strings.Contains(err.Error(), "interactive terminal") {
		t.Fatal("piped input approved subscription automation", err)
	}
	if err := call("status", "--dir", dir); err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(out.Bytes(), &status) != nil || !status.Paused || len(status.Tasks) != 0 {
		t.Fatal("preparation or denied consent enabled a task")
	}
}

func TestPublicationPreviewCannotPublishThroughPipedConsent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("private workspaces deliberately refuse root")
	}
	dir := filepath.Join(t.TempDir(), "workspace")
	w, err := personalworkspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := w.Profile("personal")
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"https://auth.openai.com","sub":"fixture-user"}`))
	write := func(path string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(profile, "auth.json"), map[string]any{"auth_mode": "chatgpt", "tokens": map[string]string{"id_token": "header." + payload + ".signature", "account_id": "fixture-account"}})
	if err := w.Register("personal"); err != nil {
		t.Fatal(err)
	}
	task := personalworkspace.Task{ID: "fixture-review", Name: "Fixture review", Account: "personal", Repository: "example-org/site", Branch: "main", Prompt: "Review only synthetic fixture facts.", Cron: "0 6 * * *", Timezone: "UTC", Expires: time.Now().Add(time.Hour), TimeoutMinutes: 30, AllowPR: true}
	if err := w.Prepare(task); err != nil {
		t.Fatal(err)
	}
	if err := w.Approve(task.ID, personalworkspace.Digest(task)); err != nil {
		t.Fatal(err)
	}
	s, _ := w.State()
	run := filepath.Join(dir, "runs", "fixture-run")
	if err := os.Mkdir(run, 0700); err != nil {
		t.Fatal(err)
	}
	patch := []byte("Retained synthetic patch for preview only.\n")
	sum := sha256.Sum256(patch)
	if err := os.WriteFile(filepath.Join(run, "publication.patch"), patch, 0600); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(run, "run.json"), map[string]any{"taskId": task.ID, "taskDigest": personalworkspace.Digest(task), "state": "publication_pending"})
	p := personalworkspace.Publication{Version: 1, ID: strings.Repeat("a", 32), Repository: task.Repository, SourceSHA: strings.Repeat("b", 40), TaskDigest: personalworkspace.Digest(task), AccountIdentity: s.Accounts["personal"].Identity, PatchSHA256: hex.EncodeToString(sum[:]), Title: "Correct fixture facts", Body: "Fixture validation is incomplete.", Phase: "prepared"}
	write(filepath.Join(run, "publication.json"), p)
	var out bytes.Buffer
	args := []string{"personal-agent", "workspace", "retry-publication", "--dir", dir, "--run", "fixture-run"}
	if err := execute(context.Background(), args, strings.NewReader(""), &out); err != nil || !strings.Contains(out.String(), "previewHash") {
		t.Fatal(out.String(), err)
	}
	out.Reset()
	if err := execute(context.Background(), append(args, "--apply"), strings.NewReader("publish\n"), &out); err == nil || !strings.Contains(err.Error(), "interactive terminal") {
		t.Fatal("piped input authorized publication", err)
	}
	raw, err := os.ReadFile(filepath.Join(run, "publication.json"))
	if err != nil {
		t.Fatal(err)
	}
	var after personalworkspace.Publication
	if json.Unmarshal(raw, &after) != nil || after.Phase != "prepared" || after.Commit != "" {
		t.Fatal("preview or rejected consent mutated publication")
	}
}
