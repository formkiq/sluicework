package awsspot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	logtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"sluicework/internal/spot"
)

type hookLogsAPI interface {
	CreateLogStream(context.Context, *cloudwatchlogs.CreateLogStreamInput, ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.CreateLogStreamOutput, error)
}
type hookSTSAPI interface {
	AssumeRole(context.Context, *sts.AssumeRoleInput, ...func(*sts.Options)) (*sts.AssumeRoleOutput, error)
}
type HookGrantIssuer struct {
	Logs   hookLogsAPI
	Scoped scopedSTSAPI
	STS    hookSTSAPI
	Now    func() time.Time
}

func newHookGrantIssuer(config aws.Config) *HookGrantIssuer {
	return &HookGrantIssuer{
		Logs: cloudwatchlogs.NewFromConfig(config, func(o *cloudwatchlogs.Options) { o.RetryMaxAttempts = 1; o.ClientLogMode = 0 }),
		Scoped: sts.NewFromConfig(config, func(o *sts.Options) {
			o.RetryMaxAttempts = 1
			o.ClientLogMode = 0
			o.BaseEndpoint = aws.String("https://sts." + config.Region + ".amazonaws.com")
		}),
		STS: sts.NewFromConfig(config, func(o *sts.Options) { o.RetryMaxAttempts = 1; o.ClientLogMode = 0 }),
	}
}
func (c *EC2Cloud) PrepareHookGrant(ctx context.Context, s spot.LaunchSpec) (*spot.HookGrant, error) {
	if s.HookDelivery != nil && s.HookDelivery.CredentialMode == spot.ScopedSessionDelivery {
		return c.prepareScopedHookGrant(ctx, s)
	}
	if c.HookGrantIssuer == nil || s.HookDelivery == nil || s.BackendID != c.BackendID || s.Validate() != nil {
		return nil, errors.New("hook grant setup unavailable")
	}
	cfg := s.HookDelivery
	parts := strings.Split(cfg.LogGroupARN, ":")
	if cfg.Validate(c.AccountID, parts[3]) != nil {
		return nil, errors.New("hook grant destination differs from fleet")
	}
	now := time.Now().UTC()
	if c.HookGrantIssuer.Now != nil {
		now = c.HookGrantIssuer.Now()
	}
	seconds := int32(s.Expires.Sub(now).Seconds()) + 120
	if seconds < 900 {
		seconds = 900
	}
	if seconds > 3600 || !now.Before(s.Expires) {
		return nil, errors.New("hook grant lifetime unsupported")
	}
	group := parts[6]
	stream := "sluicework-hooks/" + s.BackendID + "/" + s.ClientToken
	if err := c.createHookStream(ctx, group, stream); err != nil {
		return nil, err
	}

	// Session policy intersects the role policy. No create, read, list, wildcard,
	// GitHub, EC2 or deployment access reaches the VM.
	policy, _ := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{"Effect": "Allow", "Action": "logs:PutLogEvents", "Resource": cfg.LogGroupARN + ":log-stream:" + stream}}})
	out, err := c.HookGrantIssuer.STS.AssumeRole(ctx, &sts.AssumeRoleInput{RoleArn: &cfg.RoleARN, RoleSessionName: aws.String("sw-hooks-" + s.ClientToken[:32]), DurationSeconds: &seconds, Policy: aws.String(string(policy))})
	if err != nil || out == nil || out.Credentials == nil {
		return nil, errors.New("private hook grant unavailable")
	}
	v := out.Credentials
	if v.Expiration == nil {
		return nil, errors.New("private hook grant missing expiration")
	}
	grant := &spot.HookGrant{Region: parts[3], LogGroup: group, Stream: stream, AllocationID: s.ClientToken,
		AccessKey: aws.ToString(v.AccessKeyId), SecretKey: aws.ToString(v.SecretAccessKey), SessionToken: aws.ToString(v.SessionToken), Expires: *v.Expiration}
	if !grant.Valid(s) {
		return nil, errors.New("private hook grant validation failed")
	}
	prepared := s
	prepared.HookGrant = grant
	if _, err := RenderBootstrap(prepared); err != nil {
		return nil, errors.New("optional hook grant exceeds private bootstrap limits")
	}
	return grant, nil
}

func (c *EC2Cloud) createHookStream(ctx context.Context, group, stream string) error {
	_, err := c.HookGrantIssuer.Logs.CreateLogStream(ctx, &cloudwatchlogs.CreateLogStreamInput{LogGroupName: &group, LogStreamName: &stream})
	var exists *logtypes.ResourceAlreadyExistsException
	if err != nil && !errors.As(err, &exists) {
		return errors.New("private hook stream unavailable")
	}
	return nil
}
