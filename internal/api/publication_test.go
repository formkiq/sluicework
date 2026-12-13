package api_test

import (
	"sluicework/internal/publication"
	"testing"
)

func TestPublicationAdministrationPermissionsAndEnrollment(t *testing.T) {
	c := setup(t)
	store, e := publication.NewSQLite(c.api.State.DB)
	if e != nil {
		t.Fatal(e)
	}
	c.api.Publications = &publication.Service{Store: store, Owner: "example-backend"}
	target := publication.Target{Repository: "example-org/site", RepositoryID: 100001, Name: "site", Branch: "main", Owner: "example-backend", Timezone: "Etc/UTC", HugoVersion: "0.170.1", TimezoneDataVersion: "utc", Origin: "https://example.test", InventoryPath: "/publication-inventory.json", BuildWorkflow: "main.yml", ManifestWorkflow: "index.yml", AutomationActorID: 200001, DryRun: true}
	input := map[string]any{"target": target, "revision": 0}
	c.do("PUT", "/publication-targets", input, c.operator, 403, nil)
	worker := c.enroll("publication-test-worker")
	c.do("PUT", "/publication-targets", input, worker, 401, nil)
	var summary publication.Summary
	c.do("PUT", "/publication-targets", input, c.admin, 200, &summary)
	if summary.Revision != 1 || !summary.RestoreRequired || summary.Target.Enabled {
		t.Fatal("enrollment did not start paused", summary)
	}
	c.do("GET", "/publication-targets", nil, c.operator, 200, nil)
	target.Enabled = true
	c.do("PUT", "/publication-targets", map[string]any{"target": target, "revision": summary.Revision}, c.admin, 409, nil)
	c.do("POST", "/publication-targets/100001:site/pause", map[string]any{"revision": summary.Revision}, c.operator, 200, &summary)
	c.do("POST", "/publication-targets/100001:site/pause", map[string]any{"revision": 1}, c.operator, 409, nil)
	c.do("POST", "/publication-targets/100001:site/refresh", map[string]any{"revision": summary.Revision}, c.operator, 403, nil)
	c.do("POST", "/publication-targets/100001:site/reconcile", map[string]any{"revision": summary.Revision}, worker, 401, nil)
}
