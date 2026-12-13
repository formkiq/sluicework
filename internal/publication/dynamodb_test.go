package publication

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type dynamoFixture struct {
	mu        sync.Mutex
	items     map[string]map[string]types.AttributeValue
	failChunk bool
	loseHead  bool
	maxItem   int
}

func (d *dynamoFixture) GetItem(_ context.Context, in *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if in.ConsistentRead == nil || !*in.ConsistentRead {
		return nil, errors.New("weak read")
	}
	return &dynamodb.GetItemOutput{Item: d.items[in.Key["id"].(*types.AttributeValueMemberS).Value]}, nil
}
func (d *dynamoFixture) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := in.Item["id"].(*types.AttributeValueMemberS).Value
	size := len(id)
	for _, v := range in.Item {
		switch v := v.(type) {
		case *types.AttributeValueMemberS:
			size += len(v.Value)
		case *types.AttributeValueMemberB:
			size += len(v.Value)
		}
	}
	if size > d.maxItem {
		d.maxItem = size
	}
	if size > 400000 {
		return nil, errors.New("item exceeds limit")
	}
	if in.Item["expiresAt"] != nil {
		return nil, errors.New("durable publication state has a TTL")
	}
	if d.failChunk && strings.HasPrefix(id, "publication-chunk:") {
		return nil, errors.New("synthetic unavailable storage")
	}
	if in.ConditionExpression != nil {
		old := d.items[id]
		if *in.ConditionExpression == "attribute_not_exists(id)" && old != nil {
			return nil, &types.ConditionalCheckFailedException{}
		}
		if *in.ConditionExpression == "#version = :version" && (old == nil || old["version"].(*types.AttributeValueMemberN).Value != in.ExpressionAttributeValues[":version"].(*types.AttributeValueMemberN).Value) {
			return nil, &types.ConditionalCheckFailedException{}
		}
	}
	d.items[id] = in.Item
	if d.loseHead && strings.HasPrefix(id, "publication:") {
		d.loseHead = false
		return nil, context.DeadlineExceeded
	}
	return &dynamodb.PutItemOutput{}, nil
}
func (d *dynamoFixture) DeleteItem(_ context.Context, in *dynamodb.DeleteItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.items, in.Key["id"].(*types.AttributeValueMemberS).Value)
	return &dynamodb.DeleteItemOutput{}, nil
}
func (d *dynamoFixture) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := &dynamodb.QueryOutput{}
	want := in.ExpressionAttributeValues[":active"].(*types.AttributeValueMemberS).Value
	ids := []string{}
	for id, item := range d.items {
		active, ok := item["active"].(*types.AttributeValueMemberS)
		if !ok || active.Value != want {
			continue
		}
		created := item["created"].(*types.AttributeValueMemberS).Value
		if cutoff, ok := in.ExpressionAttributeValues[":cutoff"].(*types.AttributeValueMemberS); ok && created >= cutoff.Value {
			continue
		}
		if start, ok := in.ExclusiveStartKey["created"].(*types.AttributeValueMemberS); ok && created <= start.Value {
			continue
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		return d.items[ids[i]]["created"].(*types.AttributeValueMemberS).Value < d.items[ids[j]]["created"].(*types.AttributeValueMemberS).Value
	})
	more := false
	if in.Limit != nil && len(ids) > int(*in.Limit) {
		ids = ids[:int(*in.Limit)]
		more = true
	}
	for _, id := range ids {
		item := d.items[id]
		out.Items = append(out.Items, map[string]types.AttributeValue{"id": item["id"], "active": item["active"], "created": item["created"]})
	}
	if more {
		last := out.Items[len(out.Items)-1]
		out.LastEvaluatedKey = last
	}
	return out, nil
}
func TestDynamoLargeSnapshotAtomicHeadAndDurableRetention(t *testing.T) {
	client := &dynamoFixture{items: map[string]map[string]types.AttributeValue{}}
	store := &DynamoStore{Client: client, Table: "synthetic-publication-state"}
	v := State{Target: target(), Occurrences: map[string]Occurrence{}, Status: "idle"}
	m := manifest(v.Target, []Entry{}, instant("2030-06-09T00:00:00Z"))
	for index := range 4000 {
		entry := futureEntry()
		entry.ContentID = "entry-" + strconv.Itoa(index)
		entry.CanonicalPath = "/articles/" + strings.Repeat("x", 180) + fmt.Sprint(index) + "/"
		m.Entries = append(m.Entries, entry)
		v.Occurrences[entry.Key(v.Target)] = Occurrence{Entry: entry, Current: true}
	}
	m.EntryCount = len(m.Entries)
	for _, entry := range m.Entries {
		m.Generator.TimezoneProbes = append(m.Generator.TimezoneProbes, TimezoneProbe{At: entry.PublishAt, Offset: "+00:00"})
	}
	if len(raw(m)) > MaxManifestBytes {
		t.Fatal("fixture exceeds accepted input bound")
	}
	v.Snapshot = &Snapshot{Manifest: m, Raw: raw(m), Digest: Hash(raw(m)), Generation: 1}
	evidence, _ := coverage(v, m.GeneratedAt)
	evidence.OperationKey = "00000000-0000-4000-8000-000000000001"
	v.LastPublication = &evidence
	if e := store.Save(ctx, &v); e != nil {
		t.Fatal(e)
	}
	read, e := store.Get(ctx, v.Target.Key())
	if e != nil || len(read.Occurrences) != 4000 || read.Snapshot.Digest != v.Snapshot.Digest {
		t.Fatal("large snapshot did not round trip", e)
	}
	if client.maxItem > 300000 {
		t.Fatal("publication item approached provider limit", client.maxItem)
	}
	stale := read
	v.Status = "due"
	if e = store.Save(ctx, &v); e != nil {
		t.Fatal(e)
	}
	if e = store.Save(ctx, &stale); !errors.Is(e, ErrConflict) {
		t.Fatal("stale writer replaced state", e)
	}
	client.failChunk = true
	v.Status = "failed"
	if e = store.Save(ctx, &v); e == nil {
		t.Fatal("partial upload succeeded")
	}
	client.failChunk = false
	read, e = store.Get(ctx, v.Target.Key())
	if e != nil || read.Status != "due" {
		t.Fatal("partial snapshot replaced committed head", e)
	}
	client.loseHead = true
	v.Status = "idle"
	if e = store.Save(ctx, &v); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	read, e = store.Get(ctx, v.Target.Key())
	if e != nil || read.Status != "idle" {
		t.Fatal("lost head acknowledgment deleted committed chunks", e)
	}
	backup, e := Export(ctx, store, v.Target.Owner, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	empty := &DynamoStore{Client: &dynamoFixture{items: map[string]map[string]types.AttributeValue{}}, Table: "restored-synthetic-state"}
	if e = Restore(ctx, empty, backup, v.Target.Owner); e != nil {
		t.Fatal(e)
	}
	restored, e := empty.Get(ctx, v.Target.Key())
	if e != nil || !restored.RestoreRequired || restored.Target.Enabled || len(restored.Occurrences) != 4000 || restored.LastPublication == nil || *restored.LastPublication != evidence {
		t.Fatal("serverless restore lost durable ledger or resumed work", e)
	}
}

func TestOrphanCollectionNeverExpiresCommittedOrPreviousChunks(t *testing.T) {
	client := &dynamoFixture{items: map[string]map[string]types.AttributeValue{}}
	store := &DynamoStore{Client: client, Table: "synthetic-state"}
	v := State{Target: target(), Occurrences: map[string]Occurrence{}, Status: "idle"}
	if e := store.Save(ctx, &v); e != nil {
		t.Fatal(e)
	}
	v.Status = "due"
	if e := store.Save(ctx, &v); e != nil {
		t.Fatal(e)
	}
	old := time.Now().UTC().Add(-48 * time.Hour).Format("2006-01-02T15:04:05.000000000Z")
	for id, item := range client.items {
		if strings.HasPrefix(id, "publication-chunk:") {
			item["created"] = attr(old + ":" + id)
		}
	}
	orphan := "publication-chunk:" + v.Target.Key() + ":00000000-0000-4000-8000-000000000001:0"
	client.items[orphan] = map[string]types.AttributeValue{"id": attr(orphan), "body": &types.AttributeValueMemberB{Value: []byte("abandoned upload")}, "active": attr("publication-chunk"), "created": attr(old + ":" + orphan)}
	for range 4 {
		if e := store.CollectOrphans(ctx); e != nil {
			t.Fatal(e)
		}
	}
	if client.items[orphan] != nil {
		t.Fatal("uncommitted chunk retained indefinitely")
	}
	read, e := store.Get(ctx, v.Target.Key())
	if e != nil || read.Status != "due" {
		t.Fatal("collector removed committed data", e)
	}
	h, e := store.readHead(ctx, v.Target.Key())
	if e != nil {
		t.Fatal(e)
	}
	for _, generation := range h.Previous {
		for _, id := range generation {
			if client.items[id] == nil {
				t.Fatal("collector removed retained revision")
			}
		}
	}
}
