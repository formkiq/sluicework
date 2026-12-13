package awsspot

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"sluicework/internal/spot"
)

type scopedSTSAPI interface {
	GetScopedCredentials(context.Context, *sts.GetScopedCredentialsInput, ...func(*sts.Options)) (*sts.GetScopedCredentialsOutput, error)
}

// The source session must already cover this entire deadline. STS enforces that
// invariant; this operation narrows existing permissions and cannot extend them.
// No IAM user key, role chaining workaround, refresh endpoint or worker IAM role.
func (c *EC2Cloud) prepareScopedHookGrant(ctx context.Context, s spot.LaunchSpec) (*spot.HookGrant, error) {
	if c.HookGrantIssuer == nil || s.HookDelivery == nil || s.BackendID != c.BackendID || s.ValidateIdentity() != nil {
		return nil, errors.New("invalid full-lifetime diagnostic allocation")
	}
	cfg := s.HookDelivery
	parts := strings.Split(cfg.LogGroupARN, ":")
	if len(parts) != 7 || cfg.Validate(c.AccountID, parts[3]) != nil {
		return nil, errors.New("full-lifetime destination differs from fleet")
	}
	client := c.HookGrantIssuer.Scoped
	if client == nil {
		client, _ = c.HookGrantIssuer.STS.(scopedSTSAPI)
	}
	if client == nil {
		return nil, errors.New("regional scoped credential API is unavailable")
	}
	now := time.Now().UTC()
	if c.HookGrantIssuer.Now != nil {
		now = c.HookGrantIssuer.Now()
	}
	bound := s.Expires.Truncate(time.Second).Add(spot.HookDeliveryMargin)
	seconds := int32(math.Ceil(bound.Sub(now).Seconds()))
	if !now.Before(s.Expires) || seconds < 1 || seconds > 182*60 {
		return nil, errors.New("unsupported full-lifetime diagnostic deadline")
	}
	stream := "sluicework-hooks/" + s.BackendID + "/" + s.ClientToken
	policy, _ := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{"Effect": "Allow", "Action": "logs:PutLogEvents", "Resource": cfg.LogGroupARN + ":log-stream:" + stream, "Condition": map[string]any{"DateLessThan": map[string]string{"aws:CurrentTime": bound.Format(time.RFC3339)}}}}})
	// Obtain and validate lifetime before creating even the log stream. A short
	// caller session, denied API, unsupported region or malformed response must
	// not produce a GitHub registration or paid worker.
	out, err := client.GetScopedCredentials(ctx, &sts.GetScopedCredentialsInput{DurationSeconds: aws.Int32(seconds), Policy: aws.String(string(policy)), ScopedSessionDescription: aws.String("sw-lifecycle-" + s.ClientToken)})
	if err != nil || out == nil || out.Credentials == nil || out.Credentials.Expiration == nil || out.ScopedPoliciesCount == nil || *out.ScopedPoliciesCount < 1 {
		return nil, errors.New("full-lifetime diagnostic credentials unavailable; temporary caller session must cover runtime plus delivery margin")
	}
	v := out.Credentials
	grant := &spot.HookGrant{Version: 2, Binding: spot.HookBinding(s), IssuedAt: now, BoundUntil: bound, Region: parts[3], LogGroup: parts[6], Stream: stream, AllocationID: s.ClientToken, AccessKey: aws.ToString(v.AccessKeyId), SecretKey: aws.ToString(v.SecretAccessKey), SessionToken: aws.ToString(v.SessionToken), Expires: *v.Expiration}
	if !grant.Valid(s) {
		return nil, errors.New("full-lifetime diagnostic credential bounds are invalid")
	}
	if err := c.createHookStream(ctx, grant.LogGroup, stream); err != nil {
		return nil, err
	}
	return grant, nil
}
