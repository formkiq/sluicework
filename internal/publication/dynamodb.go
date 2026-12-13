package publication

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/google/uuid"
)

type DynamoAPI interface {
	GetItem(context.Context, *dynamodb.GetItemInput, ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	PutItem(context.Context, *dynamodb.PutItemInput, ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	DeleteItem(context.Context, *dynamodb.DeleteItemInput, ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
	Query(context.Context, *dynamodb.QueryInput, ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
}
type DynamoStore struct {
	Client DynamoAPI
	Table  string
}
type head struct {
	Revision int64      `json:"revision"`
	Digest   string     `json:"digest"`
	Chunks   []string   `json:"chunks"`
	Previous [][]string `json:"previous"`
	Summary  Summary    `json:"summary"`
}

func ptr(s string) *string               { return &s }
func attr(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }
func (s *DynamoStore) read(ctx context.Context, id string) (map[string]types.AttributeValue, error) {
	yes := true
	v, e := s.Client.GetItem(ctx, &dynamodb.GetItemInput{TableName: &s.Table, Key: map[string]types.AttributeValue{"id": attr(id)}, ConsistentRead: &yes})
	if e != nil {
		return nil, e
	}
	if len(v.Item) == 0 {
		return nil, ErrNotFound
	}
	return v.Item, nil
}
func (s *DynamoStore) readHead(ctx context.Context, key string) (head, error) {
	var h head
	item, e := s.read(ctx, "publication:"+key)
	if e != nil {
		return h, e
	}
	body, ok := item["body"].(*types.AttributeValueMemberS)
	if !ok {
		return h, ErrInvalid
	}
	e = json.Unmarshal([]byte(body.Value), &h)
	return h, e
}
func (s *DynamoStore) Get(ctx context.Context, key string) (State, error) {
	var out State
retry:
	for range 3 {
		h, e := s.readHead(ctx, key)
		if e != nil {
			return out, e
		}
		if len(h.Chunks) == 0 || len(h.Chunks) > 64 {
			return out, ErrInvalid
		}
		raw := []byte{}
		for _, id := range h.Chunks {
			if !strings.HasPrefix(id, "publication-chunk:"+key+":") {
				return out, ErrInvalid
			}
			item, e := s.read(ctx, id)
			if e != nil {
				if errors.Is(e, ErrNotFound) {
					fresh, readErr := s.readHead(ctx, key)
					if readErr == nil && fresh.Revision != h.Revision {
						continue retry
					}
				}
				return out, e
			}
			part, ok := item["body"].(*types.AttributeValueMemberB)
			if !ok {
				return out, ErrInvalid
			}
			raw = append(raw, part.Value...)
			if len(raw) > maxStateBytes {
				return out, ErrInvalid
			}
		}
		if Hash(raw) != h.Digest {
			return out, ErrInvalid
		}
		if e = json.Unmarshal(raw, &out); e != nil {
			return out, e
		}
		if out.Target.Key() != key || out.Revision != h.Revision {
			return out, ErrInvalid
		}
		return out, nil
	}
	return out, ErrConflict
}

// Immutable chunks are written first. A single conditional head swap makes the
// complete revision visible atomically; no partially ingested manifest is live.
// Retain three revisions so readers that already hold an old head can finish.
func (s *DynamoStore) Save(ctx context.Context, v *State) error {
	previous, e := s.readHead(ctx, v.Target.Key())
	if e != nil && !errors.Is(e, ErrNotFound) {
		return e
	}
	if (errors.Is(e, ErrNotFound) && v.Revision != 0) || (e == nil && previous.Revision != v.Revision) {
		return ErrConflict
	}
	next := *v
	next.Revision++
	raw, e := json.Marshal(next)
	if e != nil {
		return e
	}
	if len(raw) > maxStateBytes {
		return errors.New("publication history requires archival before further admissions")
	}
	h := head{Revision: next.Revision, Digest: Hash(raw), Summary: next.Summary(), Previous: [][]string{}}
	if previous.Revision != 0 {
		h.Previous = append(h.Previous, previous.Chunks)
		h.Previous = append(h.Previous, previous.Previous...)
		if len(h.Previous) > 2 {
			h.Previous = h.Previous[:2]
		}
	}
	allocation := uuid.NewString()
	for offset := 0; offset < len(raw); offset += 240000 {
		id := fmt.Sprintf("publication-chunk:%s:%s:%d", v.Target.Key(), allocation, offset/240000)
		_, e = s.Client.PutItem(ctx, &dynamodb.PutItemInput{TableName: &s.Table, Item: map[string]types.AttributeValue{"id": attr(id), "body": &types.AttributeValueMemberB{Value: raw[offset:min(offset+240000, len(raw))]}, "active": attr("publication-chunk"), "created": attr(time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z") + ":" + id)}, ConditionExpression: ptr("attribute_not_exists(id)")})
		if e != nil {
			s.remove(ctx, h.Chunks)
			return e
		}
		h.Chunks = append(h.Chunks, id)
	}
	body, e := json.Marshal(h)
	if e != nil {
		return e
	}
	if len(body) > 300000 {
		s.remove(ctx, h.Chunks)
		return ErrInvalid
	}
	condition := "attribute_not_exists(id)"
	input := &dynamodb.PutItemInput{TableName: &s.Table, Item: map[string]types.AttributeValue{"id": attr("publication:" + v.Target.Key()), "version": &types.AttributeValueMemberN{Value: fmt.Sprint(next.Revision)}, "body": attr(string(body)), "active": attr("publication-target"), "created": attr(v.Target.Key())}, ConditionExpression: &condition}
	if v.Revision != 0 {
		condition = "#version = :version"
		input.ExpressionAttributeNames = map[string]string{"#version": "version"}
		input.ExpressionAttributeValues = map[string]types.AttributeValue{":version": &types.AttributeValueMemberN{Value: fmt.Sprint(v.Revision)}}
	}
	_, e = s.Client.PutItem(ctx, input)
	if e != nil {
		var conflict *types.ConditionalCheckFailedException
		if errors.As(e, &conflict) {
			s.remove(ctx, h.Chunks)
			return ErrConflict
		}
		return e /* A lost response can mean the head committed; retain the chunks. */
	}
	v.Revision = next.Revision
	for _, old := range previous.Previous[min(1, len(previous.Previous)):] {
		s.remove(ctx, old)
	}
	return nil
}
func (s *DynamoStore) remove(ctx context.Context, ids []string) {
	for _, id := range ids {
		_, _ = s.Client.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &s.Table, Key: map[string]types.AttributeValue{"id": attr(id)}})
	}
}
func (s *DynamoStore) List(ctx context.Context) ([]Summary, error) {
	out := []Summary{}
	var start map[string]types.AttributeValue
	for {
		r, e := s.Client.Query(ctx, &dynamodb.QueryInput{TableName: &s.Table, IndexName: ptr("active-requests"), KeyConditionExpression: ptr("#active = :active"), ExpressionAttributeNames: map[string]string{"#active": "active"}, ExpressionAttributeValues: map[string]types.AttributeValue{":active": attr("publication-target")}, ExclusiveStartKey: start})
		if e != nil {
			return nil, e
		}
		for _, item := range r.Items {
			id, ok := item["id"].(*types.AttributeValueMemberS)
			if !ok || !strings.HasPrefix(id.Value, "publication:") {
				return nil, ErrInvalid
			}
			h, e := s.readHead(ctx, strings.TrimPrefix(id.Value, "publication:"))
			if e != nil {
				return nil, e
			}
			out = append(out, h.Summary)
			if len(out) > 128 {
				return nil, ErrInvalid
			}
		}
		if len(r.LastEvaluatedKey) == 0 {
			return out, nil
		}
		start = r.LastEvaluatedKey
	}
}
