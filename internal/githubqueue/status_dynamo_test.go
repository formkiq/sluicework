package githubqueue

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type statusDB struct {
	rows    []Request
	missing bool
	badKey  bool
}

func (s *statusDB) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	if *in.IndexName != "active-requests" || *in.Limit != 100 {
		panic("unbounded or incorrect status query")
	}
	out := &dynamodb.QueryOutput{}
	for _, r := range s.rows {
		out.Items = append(out.Items, map[string]types.AttributeValue{"id": textAttribute("request:" + r.Key())})
	}
	if s.badKey {
		out.Items = append(out.Items, map[string]types.AttributeValue{"id": textAttribute("spot-fleet:private")})
	}
	return out, nil
}
func (s *statusDB) BatchGetItem(_ context.Context, in *dynamodb.BatchGetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.BatchGetItemOutput, error) {
	keys := in.RequestItems["table"]
	if keys.ConsistentRead == nil || !*keys.ConsistentRead {
		panic("status body is not strongly read")
	}
	out := &dynamodb.BatchGetItemOutput{Responses: map[string][]map[string]types.AttributeValue{}}
	if s.missing {
		return out, nil
	}
	for _, r := range s.rows {
		raw, _ := json.Marshal(r)
		out.Responses["table"] = append(out.Responses["table"], map[string]types.AttributeValue{"id": textAttribute("request:" + r.Key()), "body": textAttribute(string(raw))})
	}
	return out, nil
}
func TestStatusReaderIsBoundedAndReportsMissingRecords(t *testing.T) {
	db := &statusDB{rows: []Request{request("job", High, time.Now())}}
	reader := StatusDynamoReader{Client: db, Table: "table"}
	rows, partial, err := reader.Active(context.Background())
	if err != nil || partial || len(rows) != 1 {
		t.Fatal(rows, partial, err)
	}
	db.missing = true
	_, partial, err = reader.Active(context.Background())
	if err != nil || !partial {
		t.Fatal("missing body presented as complete")
	}
	db.badKey = true
	if _, _, err = reader.Active(context.Background()); err == nil {
		t.Fatal("reader accepted fleet credentials key")
	}
}
