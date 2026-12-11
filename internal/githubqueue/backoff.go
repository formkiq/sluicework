package githubqueue

import (
	"context"
	"database/sql"
	"errors"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"strconv"
	"time"
)

// Provider backoff survives a serverless cold start. Access is under the queue
// lease; reads never touch GitHub and do not scan the active request index.
type backoffStore interface {
	Backoff(context.Context) (time.Time, error)
	SaveBackoff(context.Context, time.Time) error
}

func (s *SQLiteStore) Backoff(ctx context.Context) (time.Time, error) {
	var value int64
	err := s.DB.QueryRowContext(ctx, "SELECT until_ms FROM github_queue_control WHERE id=1").Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.UnixMilli(value), nil
}
func (s *SQLiteStore) SaveBackoff(ctx context.Context, until time.Time) error {
	_, err := s.DB.ExecContext(ctx, "INSERT INTO github_queue_control(id,until_ms) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET until_ms=MAX(until_ms,excluded.until_ms)", until.UnixMilli())
	return err
}
func (s *DynamoStore) Backoff(ctx context.Context) (time.Time, error) {
	yes := true
	out, err := s.Client.GetItem(ctx, &dynamodb.GetItemInput{TableName: &s.Table, ConsistentRead: &yes, Key: map[string]types.AttributeValue{"id": textAttribute("provider-backoff")}})
	if err != nil {
		return time.Time{}, err
	}
	if len(out.Item) == 0 {
		return time.Time{}, nil
	}
	value, ok := out.Item["until_ms"].(*types.AttributeValueMemberN)
	if !ok {
		return time.Time{}, errors.New("invalid provider backoff record")
	}
	ms, err := strconv.ParseInt(value.Value, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.UnixMilli(ms), nil
}
func (s *DynamoStore) SaveBackoff(ctx context.Context, until time.Time) error {
	_, err := s.Client.PutItem(ctx, &dynamodb.PutItemInput{TableName: &s.Table, Item: map[string]types.AttributeValue{"id": textAttribute("provider-backoff"), "until_ms": numberAttribute(until.UnixMilli()), "expiresAt": numberAttribute(until.Add(24 * time.Hour).Unix())}})
	return err
}
