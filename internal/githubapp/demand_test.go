package githubapp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPersonalSchedulerOnlySelectsQueuedJobsTargetingTheMachine(t *testing.T) {
	for _, variant := range []string{"matching", "generic", "other-machine", "assigned", "completed", "wrong-architecture", "too-many"} {
		t.Run(variant, func(t *testing.T) {
			created := time.Now().UTC().Truncate(time.Second)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/runs") {
					total := 1
					if variant == "too-many" {
						total = 21
					}
					json.NewEncoder(w).Encode(map[string]any{"total_count": total, "workflow_runs": []map[string]any{{"id": 1, "created_at": created}}})
					return
				}
				labels := []string{"self-hosted", "macOS", "ARM64", "sluicework-mac-01"}
				status := "queued"
				id := int64(0)
				switch variant {
				case "generic":
					labels = labels[:3]
				case "other-machine":
					labels[3] = "sluicework-other"
				case "wrong-architecture":
					labels[2] = "X64"
				case "assigned":
					id = 42
				case "completed":
					status = "completed"
				}
				json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []workflowJob{{Status: status, RunnerID: id, Labels: labels}}})
			}))
			defer server.Close()
			c := &Client{config: Config{Repository: "example/application"}, origin: server.URL, http: server.Client(), actionsToken: "synthetic-token", actionsExpires: time.Now().Add(time.Hour)}
			demand, err := c.WorkstationDemand(context.Background(), []string{"macOS", "ARM64", "sluicework-mac-01"})
			if variant == "too-many" {
				if err == nil {
					t.Fatal("unbounded discovery accepted")
				}
				return
			}
			if err != nil || (!demand.IsZero()) != (variant == "matching") {
				t.Fatal(demand, err)
			}
		})
	}
}
