package awsspot

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
	"sluicework/internal/spot"
)

type scopedGrantAPI struct {
	grantAPI
	now, parentEnd time.Time
	input          *sts.GetScopedCredentialsInput
	calls          int
	offset         time.Duration
	failure        bool
}

func (f *scopedGrantAPI) GetScopedCredentials(_ context.Context, in *sts.GetScopedCredentialsInput, _ ...func(*sts.Options)) (*sts.GetScopedCredentialsOutput, error) {
	f.calls++
	f.input = in
	end := f.now.Add(time.Duration(*in.DurationSeconds) * time.Second)
	if f.failure || end.After(f.parentEnd) {
		return nil, errors.New("synthetic-provider-private-response")
	}
	end = end.Add(f.offset)
	token := f.token
	if token == "" {
		token = "synthetic-session-token"
	}
	return &sts.GetScopedCredentialsOutput{ScopedPoliciesCount: aws.Int32(1), Credentials: &ststypes.Credentials{AccessKeyId: aws.String("synthetic-access-key"), SecretAccessKey: aws.String("synthetic-secret-key"), SessionToken: aws.String(token), Expiration: &end}}, nil
}
func scopedSpec(now time.Time, minutes int) spot.LaunchSpec {
	s := hookGrantSpec()
	s.Job.Policy.RuntimeMinutes = minutes
	s.Expires = now.Add(time.Duration(minutes) * time.Minute)
	s.HookDelivery = &spot.HookDeliveryConfig{CredentialMode: spot.ScopedSessionDelivery, LogGroupARN: s.HookDelivery.LogGroupARN}
	return s
}
func TestFullLifetimeScopedCredentialsCoverEntireSupportedRange(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, minutes := range []int{15, 54, 55, 56, 59, 60, 90, 120, 180} {
		t.Run(strconv.Itoa(minutes)+"m", func(t *testing.T) {
			s := scopedSpec(now, minutes)
			f := &scopedGrantAPI{now: now, parentEnd: now.Add(4 * time.Hour)}
			c := &EC2Cloud{BackendID: s.BackendID, AccountID: "123456789012", HookGrantIssuer: &HookGrantIssuer{Logs: f, Scoped: f, Now: func() time.Time { return now }}}
			grant, err := c.PrepareHookGrant(context.Background(), s)
			if err != nil || grant == nil || !grant.Valid(s) {
				t.Fatal("full-lifetime request failed", minutes, err)
			}
			if *f.input.DurationSeconds != int32(minutes*60+120) || !grant.BoundUntil.Equal(s.Expires.Add(spot.HookDeliveryMargin)) || !grant.Expires.Equal(grant.BoundUntil) {
				t.Fatal("runtime or delivery deadline changed")
			}
			var policy struct {
				Statement []struct {
					Action, Resource string
					Condition        map[string]map[string]string
				}
			}
			if json.Unmarshal([]byte(*f.input.Policy), &policy) != nil || len(policy.Statement) != 1 || policy.Statement[0].Action != "logs:PutLogEvents" || policy.Statement[0].Resource != s.HookDelivery.LogGroupARN+":log-stream:"+grant.Stream || policy.Statement[0].Condition["DateLessThan"]["aws:CurrentTime"] != grant.BoundUntil.Format(time.RFC3339) {
				t.Fatal("grant was not least-privilege and absolute-deadline bound")
			}
			s.HookGrant = grant
			script, err := RenderBootstrap(s)
			if err != nil || !strings.Contains(script, `"hookContext"`) || !strings.Contains(script, `"binding":"`+spot.HookBinding(s)) {
				t.Fatal("missing private binding", err)
			}
			for _, mutate := range []func(*spot.LaunchSpec){func(v *spot.LaunchSpec) { v.Expires = v.Expires.Add(time.Nanosecond) }, func(v *spot.LaunchSpec) { v.Expires = v.Expires.Add(time.Second) }, func(v *spot.LaunchSpec) { v.ImageID = "ami-00000000000000009" }, func(v *spot.LaunchSpec) { v.ClientToken = strings.Repeat("f", 64) }, func(v *spot.LaunchSpec) { v.ImageVersion = spot.LegacyContainerImageVersion }} {
				changed := s
				mutate(&changed)
				if grant.Valid(changed) {
					t.Fatal("replayed grant accepted for changed allocation/image/deadline")
				}
			}
		})
	}
}
func TestScopedGrantRejectsUnsupportedSessionsBeforeStreamCreation(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, mode := range []string{"expired source", "short source", "denied", "short result", "extended result", "expired allocation"} {
		t.Run(mode, func(t *testing.T) {
			s := scopedSpec(now, 180)
			f := &scopedGrantAPI{now: now, parentEnd: now.Add(4 * time.Hour)}
			switch mode {
			case "expired source":
				f.parentEnd = now.Add(-time.Second)
			case "short source":
				f.parentEnd = s.Expires
			case "denied":
				f.failure = true
			case "short result":
				f.offset = -time.Second
			case "extended result":
				f.offset = 5 * time.Minute
			case "expired allocation":
				s.Expires = now.Add(-time.Second)
			}
			c := &EC2Cloud{BackendID: s.BackendID, AccountID: "123456789012", HookGrantIssuer: &HookGrantIssuer{Logs: f, Scoped: f, Now: func() time.Time { return now }}}
			grant, err := c.PrepareHookGrant(context.Background(), s)
			if err == nil || grant != nil || f.log != nil || strings.Contains(err.Error(), "synthetic-provider") {
				t.Fatal("bad session allocated resources or exposed provider body", err)
			}
		})
	}
}
func TestScopedGrantCeilingCoversSubsecondDeadlineAndMaximumBootstrap(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 123456789, time.UTC)
	s := scopedSpec(now, 180)
	rng := rand.New(rand.NewPCG(1, 2))
	randomString := func(n int) string {
		const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[rng.IntN(len(alphabet))]
		}
		return string(b)
	}
	s.JIT = randomString(8192)
	s.BackendID = strings.Repeat("b", 100)
	s.HookDelivery.LogGroupARN = "arn:aws:logs:us-east-1:123456789012:log-group:" + strings.Repeat("g", 512)
	f := &scopedGrantAPI{now: now, parentEnd: now.Add(4 * time.Hour)}
	f.token = randomString(4096)
	c := &EC2Cloud{BackendID: s.BackendID, AccountID: "123456789012", HookGrantIssuer: &HookGrantIssuer{Logs: f, Scoped: f, Now: func() time.Time { return now }}}
	g, err := c.PrepareHookGrant(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	s.HookGrant = g
	if *f.input.DurationSeconds > 182*60 || !g.Valid(s) {
		t.Fatal("fractional clock broke bound")
	}
	script, err := RenderBootstrap(s)
	if err != nil {
		t.Fatal("grant exceeded bootstrap limits", err)
	}
	if data, err := bootstrapUserData(script); err != nil || len(data) > 16384 {
		t.Fatal("full-size private payload exceeded EC2 limits", err)
	}
}
func TestScopedSTSIsRegionalAndNeverLogsBodies(t *testing.T) {
	issuer := newHookGrantIssuer(aws.Config{Region: "us-east-1", ClientLogMode: aws.LogResponseWithBody | aws.LogRequestWithBody})
	opts := issuer.Scoped.(*sts.Client).Options()
	if opts.ClientLogMode != 0 || aws.ToString(opts.BaseEndpoint) != "https://sts.us-east-1.amazonaws.com" {
		t.Fatal("scoped STS inherited logging or global endpoint")
	}
}

func TestScopedGrantResponseDelayDoesNotExtendAbsoluteAuthorization(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, delay := range []time.Duration{2 * time.Second, spot.HookGrantResponseTolerance, spot.HookGrantResponseTolerance + time.Second} {
		s := scopedSpec(now, 180)
		f := &scopedGrantAPI{now: now, parentEnd: now.Add(4 * time.Hour), offset: delay}
		c := &EC2Cloud{BackendID: s.BackendID, AccountID: "123456789012", HookGrantIssuer: &HookGrantIssuer{Logs: f, Scoped: f, Now: func() time.Time { return now }}}
		g, err := c.PrepareHookGrant(context.Background(), s)
		if delay > spot.HookGrantResponseTolerance {
			if err == nil || g != nil || f.log != nil {
				t.Fatal("overlong result accepted")
			}
			continue
		}
		if err != nil || !g.BoundUntil.Equal(s.Expires.Add(spot.HookDeliveryMargin)) || !strings.Contains(*f.input.Policy, g.BoundUntil.Format(time.RFC3339)) {
			t.Fatal("request delay changed authorization deadline", err)
		}
	}
}

func TestFullLifetimeGrantUsesVersionedNativeAndDockerRuntimes(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, p := range spot.Profiles() {
		t.Run(p.ID, func(t *testing.T) {
			s := scopedSpec(now, 180)
			s.Profile, s.ImageVersion = p, p.ImageVersion
			s.Job.Policy.Profile = p.ID
			s.Job.Policy.Platform = p.ExecutionPlatform()
			s.Job.Platform = p.ExecutionPlatform()
			s.Job.Capability, s.Job.ContainerModes = p.Capability, ""
			if p.ID == spot.ContainerProfile {
				s.Job.ContainerModes = "docker-job-v1,docker-action-v1"
			}
			if p.Capability == "" {
				s.NativeLifecycleVersion = spot.NativeScopedLifecycleVersion
				s.ImageVersion, s.Profile.ImageVersion, s.ImageOwnerID = spot.NativeScopedImageVersion, spot.NativeScopedImageVersion, "123456789012"
			}
			s.Package.URL = "https://github.com/actions/runner/releases/download/v2.338.2/actions-runner-linux-" + spot.RunnerArch(p.ExecutionPlatform()) + "-2.338.2.tar.gz"
			f := &scopedGrantAPI{now: now, parentEnd: now.Add(4 * time.Hour)}
			c := &EC2Cloud{BackendID: s.BackendID, AccountID: "123456789012", HookGrantIssuer: &HookGrantIssuer{Logs: f, Scoped: f, Now: func() time.Time { return now }}}
			g, err := c.PrepareHookGrant(context.Background(), s)
			if err != nil {
				t.Fatal(err)
			}
			s.HookGrant = g
			if _, err := RenderBootstrap(s); err != nil {
				t.Fatal("profile cannot bootstrap full-lifetime grant", err)
			}
		})
	}
}
