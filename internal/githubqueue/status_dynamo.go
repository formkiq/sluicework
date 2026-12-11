package githubqueue

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// StatusDynamoAPI deliberately has no write, lease, dispatch or fleet operations.
type StatusDynamoAPI interface {
	Query(context.Context, *dynamodb.QueryInput, ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
	BatchGetItem(context.Context, *dynamodb.BatchGetItemInput, ...func(*dynamodb.Options)) (*dynamodb.BatchGetItemOutput, error)
}
type StatusDynamoReader struct {
	Client StatusDynamoAPI
	Table  string
}

// Active is a bounded read of the request index, followed by strongly consistent
// reads. GSI lag and concurrent transitions can make any status view momentary.
func (s StatusDynamoReader) Active(ctx context.Context) ([]Request, bool, error) {
	keys := []map[string]types.AttributeValue{}
	seen := map[string]bool{}
	var start map[string]types.AttributeValue
	partial := false
	for {
		limit := int32(100)
		page, err := s.Client.Query(ctx, &dynamodb.QueryInput{TableName: &s.Table, IndexName: pointer("active-requests"), KeyConditionExpression: pointer("#active = :active"), ExpressionAttributeNames: map[string]string{"#active": "active"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": textAttribute("active")}, ExclusiveStartKey: start, Limit: &limit})
		if err != nil {
			return nil, true, err
		}
		for _, item := range page.Items {
			id, ok := item["id"].(*types.AttributeValueMemberS)
			if !ok || !strings.HasPrefix(id.Value, "request:") || seen[id.Value] {
				return nil, true, errors.New("invalid status index")
			}
			seen[id.Value] = true
			keys = append(keys, map[string]types.AttributeValue{"id": textAttribute(id.Value)})
		}
		if len(keys) >= 1000 {
			partial = len(page.LastEvaluatedKey) > 0
			break
		}
		if len(page.LastEvaluatedKey) == 0 {
			break
		}
		if len(page.Items) == 0 {
			return nil, true, errors.New("incomplete status index")
		}
		start = page.LastEvaluatedKey
	}
	rows := []Request{}
	got := map[string]bool{}
	for offset := 0; offset < len(keys); offset += 100 {
		end := min(offset+100, len(keys))
		yes := true
		batch, err := s.Client.BatchGetItem(ctx, &dynamodb.BatchGetItemInput{RequestItems: map[string]types.KeysAndAttributes{s.Table: {Keys: keys[offset:end], ConsistentRead: &yes}}})
		if err != nil {
			return nil, true, err
		}
		if len(batch.UnprocessedKeys) > 0 {
			partial = true
		}
		for _, item := range batch.Responses[s.Table] {
			id, ok := item["id"].(*types.AttributeValueMemberS)
			body, valid := item["body"].(*types.AttributeValueMemberS)
			var r Request
			if !ok || !valid || !seen[id.Value] || got[id.Value] || len(body.Value) > 300000 || json.Unmarshal([]byte(body.Value), &r) != nil || id.Value != "request:"+r.Key() {
				return nil, true, errors.New("invalid status request")
			}
			got[id.Value] = true
			if r.Active() {
				rows = append(rows, r)
			}
		}
	}
	return rows, partial || len(got) != len(keys), nil
}
