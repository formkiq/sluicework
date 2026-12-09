package githubqueue

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestProviderBackoffPersistsInBothProductionStores(t *testing.T) {
	ctx := context.Background()
	until := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			var store backoffStore
			var restart func() backoffStore
			if kind == "sqlite" {
				path := filepath.Join(t.TempDir(), "queue.db")
				open := func() *SQLiteStore {
					db, err := sql.Open("sqlite", path)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { db.Close() })
					s, err := NewSQLiteStore(db)
					if err != nil {
						t.Fatal(err)
					}
					return s
				}
				store = open()
				restart = func() backoffStore { return open() }
			} else {
				var item map[string]types.AttributeValue
				client := dynamoMock{get: func(in *dynamodb.GetItemInput) *dynamodb.GetItemOutput {
					if in.ConsistentRead == nil || !*in.ConsistentRead || in.Key["id"].(*types.AttributeValueMemberS).Value != "provider-backoff" {
						t.Fatal("provider backoff must use its strongly consistent control record")
					}
					return &dynamodb.GetItemOutput{Item: item}
				}, put: func(in *dynamodb.PutItemInput) error {
					item = in.Item
					return nil
				}}
				store = &DynamoStore{Client: client, Table: "synthetic-queue"}
				restart = func() backoffStore { return &DynamoStore{Client: client, Table: "synthetic-queue"} }
			}
			if got, err := store.Backoff(ctx); err != nil || !got.IsZero() {
				t.Fatal(got, err)
			}
			if err := store.SaveBackoff(ctx, until); err != nil {
				t.Fatal(err)
			}
			if got, err := restart().Backoff(ctx); err != nil || !got.Equal(until) {
				t.Fatal("restart lost the provider pause", got, err)
			}
		})
	}
}
