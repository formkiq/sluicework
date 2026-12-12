package githubqueue

import (
	"context"
	"database/sql"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"path/filepath"
	"testing"
)

func TestRunnerLossDecisionSurvivesSQLiteReopenBeforeRetirement(t *testing.T) {
	e, s, g, _, _, r := lossFixture(t)
	tick(t, e)
	r = s.rows[r.ID]
	decision := *r.RunnerLossRetry
	path := filepath.Join(t.TempDir(), "queue.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	r.Version = 0
	if err = store.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err = NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	e.Store, e.ID = store, "sqlite-retry-restart"
	tick(t, e)
	tick(t, e)
	loaded, err := store.Get(context.Background(), r.Key())
	if err != nil || loaded.RunnerLossRetry.Stage != "placing" || !loaded.RunnerLossRetry.PlacementDeadline.Equal(decision.PlacementDeadline) || len(loaded.History) != 1 || len(g.dispatches) != 2 {
		t.Fatal("SQLite restart lost the single replacement decision", loaded, err)
	}
}

func TestRunnerLossDecisionAndAssignmentSurviveDynamoReaderRestart(t *testing.T) {
	e, s, _, _, _, r := lossFixture(t)
	tick(t, e)
	r = s.rows[r.ID]
	var item map[string]types.AttributeValue
	client := dynamoMock{put: func(in *dynamodb.PutItemInput) error { item = in.Item; return nil }, get: func(*dynamodb.GetItemInput) *dynamodb.GetItemOutput { return &dynamodb.GetItemOutput{Item: item} }}
	r.Version = 0
	store := &DynamoStore{Client: client, Table: "test"}
	if err := store.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	restarted := &DynamoStore{Client: client, Table: "test"}
	loaded, err := restarted.Get(context.Background(), r.Key())
	if err != nil || loaded.RunnerLossRetry == nil || *loaded.RunnerLossRetry != *r.RunnerLossRetry || validateRunnerLossRetry(loaded) != nil || loaded.Policy.Execution.RunnerLossRetry.SpotQueueMinutes != 3 {
		t.Fatal("Dynamo lost retry identity/window", loaded, err)
	}
}
