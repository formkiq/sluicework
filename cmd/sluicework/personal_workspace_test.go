package main

import (
	"bytes"
	"context"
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
