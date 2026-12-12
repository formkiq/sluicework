package backup

import (
	"context"
	"os"
	"path/filepath"
	"sluicework/internal/auth"
	"sluicework/internal/publication"
	"sluicework/internal/state"
	"testing"
)

func TestPublicationStateIsBackedUpAndRestoredWithoutExecutionAuthority(t *testing.T) {
	root := t.TempDir()
	db, e := state.Open(filepath.Join(root, "state.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if e = (&state.Store{DB: db}).Init(); e != nil {
		t.Fatal(e)
	}
	if _, e = auth.New(db); e != nil {
		t.Fatal(e)
	}
	store, e := publication.NewSQLite(db)
	if e != nil {
		t.Fatal(e)
	}
	v := publication.State{Target: publication.Target{Repository: "example-org/site", RepositoryID: 100001, Name: "site", Branch: "main", Owner: "example-backend", Timezone: "Etc/UTC", HugoVersion: "0.170.1", TimezoneDataVersion: "utc", Origin: "https://example.test", InventoryPath: "/inventory.json", BuildWorkflow: "main.yml", ManifestWorkflow: "index.yml", AutomationActorID: 200001, Enabled: true}, Status: "idle", Occurrences: map[string]publication.Occurrence{}}
	if e = store.Save(context.Background(), &v); e != nil {
		t.Fatal(e)
	}
	config := filepath.Join(root, "server.json")
	if e = os.WriteFile(config, []byte(`{"dataDir":"unused"}`), 0600); e != nil {
		t.Fatal(e)
	}
	snapshot := filepath.Join(root, "backup")
	payload := []byte(`{"version":1,"owner":"example-backend","targets":[]}`)
	if e = CreateWithPublication(db, config, snapshot, payload); e != nil {
		t.Fatal(e)
	}
	restored := filepath.Join(root, "restored")
	if e = Restore(snapshot, restored); e != nil {
		t.Fatal(e)
	}
	other, e := state.Open(filepath.Join(restored, "state.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	copy, e := publication.NewSQLite(other)
	if e != nil {
		t.Fatal(e)
	}
	row, e := copy.Get(context.Background(), v.Target.Key())
	if e != nil || row.Target.Enabled || !row.RestoreRequired || row.Revision != v.Revision+1 {
		t.Fatal("restored publication was enabled or inconsistent", e)
	}
	saved, e := os.ReadFile(filepath.Join(restored, "publication-state.restore.json"))
	if e != nil || string(saved) != string(payload) {
		t.Fatal("external publication state was not staged privately", e)
	}
	if e = os.WriteFile(filepath.Join(snapshot, "publication-state.json"), []byte("tampered"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = Restore(snapshot, filepath.Join(root, "invalid")); e == nil {
		t.Fatal("tampered publication backup accepted")
	}
}
