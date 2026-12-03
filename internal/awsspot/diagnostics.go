package awsspot

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"sluicework/internal/spot"
)

type consoleEC2API interface {
	GetConsoleOutput(context.Context, *ec2.GetConsoleOutputInput, ...func(*ec2.Options)) (*ec2.GetConsoleOutputOutput, error)
}

func (c *EC2Cloud) HookSnapshot(ctx context.Context, id string) (spot.HookSnapshot, error) {
	instance, err := c.Inspect(ctx, id)
	if err != nil || !instance.Owned || instance.ID != id {
		return spot.HookSnapshot{}, errors.New("private hook console ownership could not be confirmed")
	}
	api, ok := c.Client.(consoleEC2API)
	if !ok {
		return spot.HookSnapshot{}, errors.New("private hook console retrieval unavailable")
	}
	result, err := api.GetConsoleOutput(ctx, &ec2.GetConsoleOutputInput{InstanceId: aws.String(id), Latest: aws.Bool(true)})
	if err != nil || result == nil || aws.ToString(result.InstanceId) != id || len(aws.ToString(result.Output)) > 256*1024 {
		return spot.HookSnapshot{}, errors.New("private hook console retrieval unavailable")
	}
	decoded, err := base64.StdEncoding.DecodeString(aws.ToString(result.Output))
	if err != nil {
		return spot.HookSnapshot{}, errors.New("private hook console encoding invalid")
	}
	truncated := len(decoded) > 128*1024
	if truncated {
		decoded = decoded[len(decoded)-128*1024:]
	}
	var updated *int64
	if result.Timestamp != nil {
		value := result.Timestamp.Unix()
		if value >= 0 {
			updated = &value
		}
	}
	return spot.HookSnapshot{Records: spot.ParseHookDiagnostics(decoded), Deliveries: spot.ParseHookDeliveries(decoded), Bytes: len(decoded), UpdatedAt: updated, HookFrames: bytes.Count(decoded, []byte(spot.HookDiagnosticPrefix)), DeliveryFrames: bytes.Count(decoded, []byte(spot.HookDeliveryPrefix)), Truncated: truncated}, nil
}

// Preserve the existing bounded record-only interface for ordinary callers.
func (c *EC2Cloud) HookDiagnostics(ctx context.Context, id string) ([]spot.HookDiagnostic, error) {
	snapshot, err := c.HookSnapshot(ctx, id)
	return snapshot.Records, err
}

// NewHookDiagnosticsCollector uses only fleet state, EC2 and STS. It never
// loads the GitHub App key or performs GitHub discovery/registration.
func NewHookDiagnosticsCollector(ctx context.Context, infra spot.Infrastructure, backend string, approved []string, cloud aws.Config, store spot.Store) (*spot.Controller, error) {
	if err := infra.Validate(approved); err != nil {
		return nil, err
	}
	if cloud.Region != infra.Region {
		return nil, errors.New("diagnostic region differs from fleet")
	}
	identity, err := sts.NewFromConfig(cloud).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil || identity == nil || aws.ToString(identity.Account) != infra.AccountID {
		return nil, errors.New("diagnostic execution identity differs from fleet account")
	}
	controller := &spot.Controller{BackendID: backend, Infrastructure: infra, Store: store, Cloud: &EC2Cloud{Client: ec2.NewFromConfig(cloud), BackendID: backend, AccountID: infra.AccountID}}
	configurePrivateHookLogging(controller)
	return controller, nil
}
