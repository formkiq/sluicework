package awsspot

import (
	"context"
	"encoding/base64"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"sluicework/internal/spot"
	"testing"
)

type consoleFakeEC2 struct {
	fakeEC2
	reads  int
	input  *ec2.GetConsoleOutputInput
	output string
}

func (f *consoleFakeEC2) GetConsoleOutput(_ context.Context, in *ec2.GetConsoleOutputInput, _ ...func(*ec2.Options)) (*ec2.GetConsoleOutputOutput, error) {
	f.reads++
	f.input = in
	return &ec2.GetConsoleOutputOutput{InstanceId: in.InstanceId, Output: aws.String(f.output)}, nil
}
func TestPrivateConsoleReadChecksOwnershipAndNeverReturnsRawOutput(t *testing.T) {
	id := "i-00000000000000001"
	f := &consoleFakeEC2{output: base64.StdEncoding.EncodeToString([]byte("synthetic-secret boot output"))}
	f.instances = []types.Instance{{InstanceId: aws.String(id), Tags: []types.Tag{{Key: aws.String(tagBackend), Value: aws.String("other")}}}}
	cloud := &EC2Cloud{Client: f, BackendID: "test"}
	if _, err := cloud.HookDiagnostics(context.Background(), id); err == nil || f.reads != 0 {
		t.Fatal("unowned console read")
	}
	f.instances[0].Tags[0].Value = aws.String("test")
	records, err := cloud.HookDiagnostics(context.Background(), id)
	if err != nil || len(records) != 0 || !aws.ToBool(f.input.Latest) {
		t.Fatal("console output leaked or latest not requested", err)
	}
	f.output = "not-base64"
	if _, err = cloud.HookDiagnostics(context.Background(), id); err == nil {
		t.Fatal("unvalidated console accepted")
	}
	f.output = base64.StdEncoding.EncodeToString([]byte("synthetic-secret boot output\n" + spot.HookDiagnosticPrefix + "{partial\n" + spot.HookDeliveryPrefix + "{partial\n"))
	snapshot, err := cloud.HookSnapshot(context.Background(), id)
	if err != nil || snapshot.Bytes == 0 || snapshot.HookFrames != 1 || snapshot.DeliveryFrames != 1 || len(snapshot.Records) != 0 || len(snapshot.Deliveries) != 0 {
		t.Fatal("framed but invalid console data was confused with valid records", err)
	}
}
