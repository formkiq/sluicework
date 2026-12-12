package awsspot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"sluicework/internal/spot"
)

type workerLogsAPI interface {
	GetLogEvents(context.Context, *cloudwatchlogs.GetLogEventsInput, ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.GetLogEventsOutput, error)
}

func (c *EC2Cloud) WorkerEvidence(ctx context.Context, a spot.Allocation) (*spot.WorkerExit, error) {
	if c.HookGrantIssuer == nil || a.Spec.BackendID != c.BackendID || a.Spec.HookDelivery == nil || a.Spec.HookGrant == nil || !a.Spec.HookGrant.Valid(a.Spec) {
		return nil, nil
	}
	reader, ok := c.HookGrantIssuer.Logs.(workerLogsAPI)
	if !ok {
		return nil, nil
	}
	grant := a.Spec.HookGrant
	group, stream := grant.LogGroup, grant.Stream
	var next *string
	var selected *spot.WorkerExit
	for range 3 {
		out, err := reader.GetLogEvents(ctx, &cloudwatchlogs.GetLogEventsInput{LogGroupName: &group, LogStreamName: &stream, StartFromHead: aws.Bool(true), Limit: aws.Int32(400), NextToken: next})
		if err != nil || out == nil {
			return nil, errors.New("private worker evidence unavailable")
		}
		for _, event := range out.Events {
			v := parseWorkerEnvelope(aws.ToString(event.Message), grant.AllocationID)
			if v != nil && (selected == nil || v.KernelOOM != nil && *v.KernelOOM || (selected.KernelOOM == nil || !*selected.KernelOOM) && v.At > selected.At) {
				selected = v
			}
		}
		if out.NextForwardToken == nil || next != nil && *next == *out.NextForwardToken || len(out.Events) == 0 {
			return selected, nil
		}
		next = out.NextForwardToken
	}
	// A truncated stream cannot prove that no later OOM/failure veto exists.
	return nil, errors.New("private worker evidence exceeds bounded read")
}

func parseWorkerEnvelope(message, allocation string) *spot.WorkerExit {
	if len(message) > 2048 {
		return nil
	}
	keys := json.NewDecoder(strings.NewReader(message))
	if token, err := keys.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	seen := map[string]bool{}
	for keys.More() {
		token, err := keys.Token()
		if err != nil {
			return nil
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return nil
		}
		seen[key] = true
		if key != "version" && key != "allocationId" && key != "recordId" && key != "kind" && key != "record" {
			return nil
		}
		var value json.RawMessage
		if keys.Decode(&value) != nil {
			return nil
		}
	}
	if len(seen) != 5 {
		return nil
	}
	var envelope struct {
		Version      int             `json:"version"`
		AllocationID string          `json:"allocationId"`
		RecordID     string          `json:"recordId"`
		Kind         string          `json:"kind"`
		Record       json.RawMessage `json:"record"`
	}
	d := json.NewDecoder(strings.NewReader(message))
	d.DisallowUnknownFields()
	if d.Decode(&envelope) != nil || envelope.Version != 1 || envelope.AllocationID != allocation || envelope.Kind != "lifecycle" {
		return nil
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil
	}
	v, err := spot.ParseWorkerExit(envelope.Record)
	if err != nil {
		return nil
	}
	// The uploader fingerprints canonical sorted-key JSON. Only fixed ASCII
	// scalar fields survive parsing; no credentials or raw command output.
	var fields map[string]any
	canonical := json.NewDecoder(bytes.NewReader(envelope.Record))
	canonical.UseNumber()
	if canonical.Decode(&fields) != nil {
		return nil
	}
	raw, _ := json.Marshal(fields)
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != envelope.RecordID {
		return nil
	}
	return &v
}

func (f *Fleet) FailureEvidence(ctx context.Context, id string) (*spot.WorkerExit, error) {
	return f.Controller.FailureEvidence(ctx, id)
}
