package awsspot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	lt "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	et "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"sluicework/internal/spot"
	"strings"
	"testing"
	"time"
)

type timestampEC2 struct {
	*fakeEC2
	request et.SpotInstanceRequest
}

func (f timestampEC2) DescribeSpotInstanceRequests(_ context.Context, in *ec2.DescribeSpotInstanceRequestsInput, _ ...func(*ec2.Options)) (*ec2.DescribeSpotInstanceRequestsOutput, error) {
	return &ec2.DescribeSpotInstanceRequestsOutput{SpotInstanceRequests: []et.SpotInstanceRequest{f.request}}, nil
}
func TestInterruptionTimestampIsProviderAndInstanceBound(t *testing.T) {
	when := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, kind := range []string{"valid", "other-instance", "other-request", "user-shutdown", "missing-time"} {
		t.Run(kind, func(t *testing.T) {
			id, sir := "i-00000000000000001", "sir-00000000000000001"
			f := timestampEC2{fakeEC2: &fakeEC2{instances: []et.Instance{{InstanceId: &id, SpotInstanceRequestId: &sir, State: &et.InstanceState{Name: et.InstanceStateNameTerminated}, StateReason: &et.StateReason{Code: aws.String("Server.SpotInstanceTermination")}, Tags: []et.Tag{{Key: aws.String(tagBackend), Value: aws.String("backend")}}}}}, request: et.SpotInstanceRequest{InstanceId: &id, SpotInstanceRequestId: &sir, Status: &et.SpotInstanceStatus{Code: aws.String("instance-terminated-no-capacity"), UpdateTime: &when}}}
			switch kind {
			case "other-instance":
				f.request.InstanceId = aws.String("i-00000000000000002")
			case "other-request":
				f.request.SpotInstanceRequestId = aws.String("sir-00000000000000002")
			case "user-shutdown":
				f.request.Status.Code = aws.String("instance-terminated-by-user")
			case "missing-time":
				f.request.Status.UpdateTime = nil
			}
			cloud := EC2Cloud{Client: f, BackendID: "backend"}
			v, err := cloud.Inspect(context.Background(), id)
			if err != nil || (kind == "valid") != v.InterruptedAt.Equal(when) || v.Reason != "Server.SpotInstanceTermination" {
				t.Fatal("untrusted timestamp accepted or reason lost", v, err)
			}
		})
	}
}

type evidenceLogs struct {
	grantAPI
	event string
	input *cloudwatchlogs.GetLogEventsInput
}

func (f *evidenceLogs) GetLogEvents(_ context.Context, in *cloudwatchlogs.GetLogEventsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.GetLogEventsOutput, error) {
	f.input = in
	return &cloudwatchlogs.GetLogEventsOutput{Events: []lt.OutputLogEvent{{Message: &f.event}}}, nil
}
func TestRootEvidenceReadIsExactStreamBoundAndFingerprintChecked(t *testing.T) {
	allocation := strings.Repeat("a", 64)
	fields := map[string]any{"version": 2, "phase": "listener_exit", "at": int64(1796126400000), "category": "runner_lost", "kernelOom": false, "exitCode": nil, "signal": 9}
	raw, _ := json.Marshal(fields)
	hash := sha256.Sum256(raw)
	envelope := map[string]any{"version": 1, "allocationId": allocation, "recordId": hex.EncodeToString(hash[:]), "kind": "lifecycle", "record": fields}
	data, _ := json.Marshal(envelope)
	if parseWorkerEnvelope(string(data), allocation) == nil {
		t.Fatal("valid root envelope rejected")
	}
	for _, bad := range []string{strings.Replace(string(data), `"kernelOom":false`, `"kernelOom":false,"kernelOom":true`, 1), strings.Replace(string(data), `"category":"runner_lost"`, `"category":"private-output"`, 1)} {
		if parseWorkerEnvelope(bad, allocation) != nil {
			t.Fatal("malformed evidence accepted")
		}
	}
	if parseWorkerEnvelope(string(data), strings.Repeat("b", 64)) != nil {
		t.Fatal("another allocation authorized evidence")
	}
	s := hookGrantSpec()
	s.ClientToken = allocation
	s.HookGrant = &spot.HookGrant{Region: "us-east-1", LogGroup: "/example/private", Stream: "sluicework-hooks/" + s.BackendID + "/" + allocation, AllocationID: allocation, AccessKey: strings.Repeat("a", 20), SecretKey: strings.Repeat("b", 20), SessionToken: strings.Repeat("c", 20), Expires: s.Expires.Add(time.Minute)}
	logs := &evidenceLogs{event: string(data)}
	cloud := &EC2Cloud{BackendID: s.BackendID, HookGrantIssuer: &HookGrantIssuer{Logs: logs}}
	value, err := cloud.WorkerEvidence(context.Background(), spot.Allocation{Spec: s, InstanceID: "i-00000000000000001"})
	if err != nil || value == nil || aws.ToString(logs.input.LogStreamName) != s.HookGrant.Stream || aws.ToString(logs.input.LogGroupName) != s.HookGrant.LogGroup {
		t.Fatal("evidence read escaped the allocation stream", value, err)
	}
}
