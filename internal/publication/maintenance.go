package publication

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// CollectOrphans reclaims failed pre-commit uploads without giving committed
// timetable/ledger chunks a TTL. A durable cursor prevents a cold-start loop
// over old retained chunks. Every deletion checks the authoritative head.
func (s *DynamoStore) CollectOrphans(ctx context.Context) error {
	var cursor map[string]string
	item, e := s.read(ctx, "publication-gc")
	if e != nil && !errors.Is(e, ErrNotFound) {
		return e
	}
	if body, ok := item["body"].(*types.AttributeValueMemberS); ok {
		if e = json.Unmarshal([]byte(body.Value), &cursor); e != nil {
			return ErrInvalid
		}
	}
	start := map[string]types.AttributeValue{}
	for k, v := range cursor {
		if k != "id" && k != "active" && k != "created" {
			return ErrInvalid
		}
		start[k] = attr(v)
	}
	if len(start) == 0 {
		start = nil
	}
	limit := int32(3)
	cutoff := time.Now().UTC().Add(-24 * time.Hour).Format("2006-01-02T15:04:05.000000000Z")
	result, e := s.Client.Query(ctx, &dynamodb.QueryInput{TableName: &s.Table, IndexName: ptr("active-requests"), KeyConditionExpression: ptr("#active = :active AND #created < :cutoff"), ExpressionAttributeNames: map[string]string{"#active": "active", "#created": "created"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": attr("publication-chunk"), ":cutoff": attr(cutoff)}, ExclusiveStartKey: start, Limit: &limit})
	if e != nil {
		return e
	}
	for _, item := range result.Items {
		value, ok := item["id"].(*types.AttributeValueMemberS)
		if !ok || !strings.HasPrefix(value.Value, "publication-chunk:") {
			return ErrInvalid
		}
		parts := strings.Split(strings.TrimPrefix(value.Value, "publication-chunk:"), ":")
		if len(parts) != 4 || !name.MatchString(parts[1]) {
			return ErrInvalid
		}
		h, e := s.readHead(ctx, parts[0]+":"+parts[1])
		if e != nil && !errors.Is(e, ErrNotFound) {
			return e
		}
		retained := false
		for _, id := range h.Chunks {
			retained = retained || id == value.Value
		}
		for _, generation := range h.Previous {
			for _, id := range generation {
				retained = retained || id == value.Value
			}
		}
		if !retained {
			_, e = s.Client.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &s.Table, Key: map[string]types.AttributeValue{"id": attr(value.Value)}})
			if e != nil {
				return e
			}
		}
	}
	cursor = map[string]string{}
	for key, value := range result.LastEvaluatedKey {
		field, ok := value.(*types.AttributeValueMemberS)
		if !ok {
			return ErrInvalid
		}
		cursor[key] = field.Value
	}
	body, _ := json.Marshal(cursor)
	_, e = s.Client.PutItem(ctx, &dynamodb.PutItemInput{TableName: &s.Table, Item: map[string]types.AttributeValue{"id": attr("publication-gc"), "body": attr(string(body))}})
	return e
}
