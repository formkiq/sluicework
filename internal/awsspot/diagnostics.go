package awsspot

import (
	"context"
	"encoding/base64"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"sluicework/internal/spot"
)

type consoleEC2API interface {
	GetConsoleOutput(context.Context, *ec2.GetConsoleOutputInput, ...func(*ec2.Options)) (*ec2.GetConsoleOutputOutput, error)
}

func (c *EC2Cloud) HookDiagnostics(ctx context.Context, id string) ([]spot.HookDiagnostic, error) {
	instance, err := c.Inspect(ctx, id)
	if err != nil || !instance.Owned || instance.ID != id {
		return nil, errors.New("private hook console ownership could not be confirmed")
	}
	api, ok := c.Client.(consoleEC2API)
	if !ok {
		return nil, errors.New("private hook console retrieval unavailable")
	}
	result, err := api.GetConsoleOutput(ctx, &ec2.GetConsoleOutputInput{InstanceId: aws.String(id), Latest: aws.Bool(true)})
	if err != nil || result == nil || aws.ToString(result.InstanceId) != id || len(aws.ToString(result.Output)) > 256*1024 {
		return nil, errors.New("private hook console retrieval unavailable")
	}
	decoded, err := base64.StdEncoding.DecodeString(aws.ToString(result.Output))
	if err != nil {
		return nil, errors.New("private hook console encoding invalid")
	}
	return spot.ParseHookDiagnostics(decoded), nil
}
