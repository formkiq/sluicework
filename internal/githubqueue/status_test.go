package githubqueue

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestStatusUsesSchedulerPriorityAgeAndRecordedDeadlines(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	low := request("low", Low, now.Add(-time.Minute))
	high := request("high", High, now)
	running := request("running", High, now.Add(-time.Minute))
	running.State = "running"
	running.Attempt = &Attempt{RunID: 300, Target: running.Policy.Primary}
	rows := []Request{low, high, running}
	cfg := Config{}
	for i := range rows {
		rows[i].RepositoryID = int64(i + 1)
		rows[i].Error = "private command and credential"
		cfg.Repositories = append(cfg.Repositories, Repository{Name: rows[i].Repository, ID: rows[i].RepositoryID})
	}
	high = rows[1]
	q := DescribeQueue(cfg, rows, now)
	if len(q.Items) != 3 || q.Items[0].ID != "running" || q.Items[0].Order != 0 || q.Items[1].ID != "high" || q.Items[1].Order != 1 || q.Items[2].Order != 2 || q.Items[2].Ahead != 1 {
		t.Fatalf("wrong precedence: %+v", q.Items)
	}
	if q.Items[1].Deadline == nil || !q.Items[1].Deadline.Equal(high.PrimaryDeadline()) {
		t.Fatal("invented deadline")
	}
	raw, _ := json.Marshal(q)
	if strings.Contains(string(raw), "private command") {
		t.Fatal("raw error exported")
	}
	wrong := rows[1]
	wrong.RepositoryID = 12345
	q = DescribeQueue(cfg, []Request{wrong}, now)
	if len(q.Items) != 0 {
		t.Fatal("unapproved repository exposed")
	}
}
func TestStatusExplainsPRGateUnknownDispatchAndPublicationReservation(t *testing.T) {
	now := time.Now().UTC()
	publisher := request("publish", High, now)
	publisher.Repository = "example-org/site"
	publisher.RepositoryID = 1
	publisher.Publication = &Publication{Target: "preview"}
	publisher.State = "blocked"
	publisher.Attempt = &Attempt{RunID: 10, Target: publisher.Policy.Cloud, Tier: 3}
	waiting := publisher
	waiting.ID = "next"
	waiting.SourceSHA = strings.Repeat("b", 40)
	waiting.Created = now.Add(time.Minute)
	waiting.Attempt = nil
	waiting.State = "queued"
	cfg := Config{Repositories: []Repository{{Name: publisher.Repository, ID: 1}}}
	q := DescribeQueue(cfg, []Request{waiting, publisher}, now)
	if q.Items[0].ReasonCode != "reconciliation" || q.Items[1].ReasonCode != "publication_reserved" || len(q.Items[1].Blockers) != 1 {
		t.Fatal(q.Items)
	}
	pr := waiting
	pr.Publication = nil
	pr.PRNumber = 42
	pr.Attempt = &Attempt{RequestID: "uncertain", RunID: 0}
	q = DescribeQueue(cfg, []Request{pr}, now)
	if q.Items[0].ReasonCode != "dispatch_uncertain" || q.Items[0].DeploymentGate == "" {
		t.Fatal(q.Items)
	}
}
