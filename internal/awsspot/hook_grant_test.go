package awsspot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	logtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
	"sluicework/internal/spot"
)

type grantAPI struct {
	log            *cloudwatchlogs.CreateLogStreamInput
	assume         *sts.AssumeRoleInput
	expiration     time.Time
	logErr, stsErr error
	token          string
}

func (f *grantAPI) CreateLogStream(_ context.Context, in *cloudwatchlogs.CreateLogStreamInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.CreateLogStreamOutput, error) {
	f.log = in
	return &cloudwatchlogs.CreateLogStreamOutput{}, f.logErr
}
func (f *grantAPI) AssumeRole(_ context.Context, in *sts.AssumeRoleInput, _ ...func(*sts.Options)) (*sts.AssumeRoleOutput, error) {
	f.assume = in
	if f.token == "" {
		f.token = "synthetic-session-token"
	}
	return &sts.AssumeRoleOutput{Credentials: &ststypes.Credentials{AccessKeyId: aws.String("synthetic-access-key"), SecretAccessKey: aws.String("synthetic-secret-key"), SessionToken: aws.String(f.token), Expiration: &f.expiration}}, f.stsErr
}
func hookGrantSpec() spot.LaunchSpec {
	s := dockerSpec()
	p, _ := spot.LookupProfile(spot.ContainerProfile)
	s.Profile = p
	s.ImageVersion = spot.ContainerImageVersion
	s.Job.Policy.Profile = p.ID
	s.Job.Policy.RuntimeMinutes = 30
	s.Job.ContainerModes = "docker-job-v1,docker-action-v1"
	s.Expires = time.Now().UTC().Add(30 * time.Minute)
	s.HookDelivery = &spot.HookDeliveryConfig{RoleARN: "arn:aws:iam::123456789012:role/example-hook-writer", LogGroupARN: "arn:aws:logs:us-east-1:123456789012:log-group:/example/private"}
	return s
}
func TestHookGrantIsScopedToOneExistingPrivateStream(t *testing.T) {
	for _, mode := range []string{"normal", "existing stream", "stream error", "sts error", "short grant", "maximum bootstrap"} {
		t.Run(mode, func(t *testing.T) {
			s := hookGrantSpec()
			f := &grantAPI{expiration: s.Expires.Add(2 * time.Minute)}
			switch mode {
			case "existing stream":
				f.logErr = &logtypes.ResourceAlreadyExistsException{}
			case "stream error":
				f.logErr = errors.New("synthetic-secret")
			case "sts error":
				f.stsErr = errors.New("synthetic-secret")
			case "short grant":
				f.expiration = s.Expires.Add(-time.Minute)
			case "maximum bootstrap":
				// Linux clocks can emit all nine fractional digits; Darwin often
				// emits fewer. Exercise the longest valid JSON timestamp everywhere.
				s.Expires = s.Expires.Truncate(time.Second).Add(999999999 * time.Nanosecond)
				f.expiration = s.Expires.Add(2 * time.Minute)
				s.JIT = strings.Repeat("A", 8192)
				f.token = strings.Repeat("x", 4096)
				s.BackendID = strings.Repeat("b", 100)
				s.HookDelivery.LogGroupARN = "arn:aws:logs:us-east-1:123456789012:log-group:" + strings.Repeat("g", 512)
			}
			c := &EC2Cloud{BackendID: s.BackendID, AccountID: "123456789012", HookGrantIssuer: &HookGrantIssuer{Logs: f, STS: f}}
			grant, err := c.PrepareHookGrant(context.Background(), s)
			if mode == "normal" || mode == "existing stream" || mode == "maximum bootstrap" {
				if err != nil || grant == nil || !grant.Valid(s) {
					t.Fatal("valid stream grant failed", err)
				}
				var policy struct {
					Statement []struct{ Action, Resource string }
				}
				if json.Unmarshal([]byte(*f.assume.Policy), &policy) != nil || len(policy.Statement) != 1 || policy.Statement[0].Action != "logs:PutLogEvents" || policy.Statement[0].Resource != s.HookDelivery.LogGroupARN+":log-stream:"+grant.Stream {
					t.Fatal("grant was not stream scoped")
				}
				if *f.log.LogGroupName != strings.Split(s.HookDelivery.LogGroupARN, ":")[6] || *f.assume.DurationSeconds > 3600 || *f.assume.DurationSeconds < 900 {
					t.Fatal("invalid destination or duration")
				}
				s.HookGrant = grant
				script, err := RenderBootstrap(s)
				if err != nil || len(script) > 16384 || !strings.Contains(script, `"hookGrant"`) || !strings.Contains(script, "umask 077") || !strings.Contains(script, "install -d -m 0700 /run/sluicework-spot") {
					t.Fatal("grant not confined to private bootstrap", err)
				}
			} else {
				if err == nil || grant != nil || strings.Contains(err.Error(), "synthetic-secret") {
					t.Fatal("invalid setup accepted or secrets logged", err)
				}
			}
		})
	}
}
func TestMalformedGrantFailsBeforeBootstrapWithoutPanic(t *testing.T) {
	s := hookGrantSpec()
	for _, arn := range []string{"*", "arn:aws:logs:us-east-1:123456789012:log-stream:name", s.HookDelivery.LogGroupARN + ":*"} {
		s.HookDelivery.LogGroupARN = arn
		s.HookGrant = &spot.HookGrant{}
		if _, err := RenderBootstrap(s); err == nil {
			t.Fatal("invalid grant accepted")
		}
	}
}

func TestPythonCloudWatchSignatureMatchesAWSSigner(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	code := `import json,sys
from pathlib import Path
from unittest import mock
sys.path.insert(0,str(Path('containers').resolve()))
sys.path.insert(0,str(Path('docker').resolve()))
from ack_delivery import CloudWatch
connection=mock.Mock()
connection.getresponse.return_value.status=200
connection.getresponse.return_value.read.return_value=b'{}'
g=dict(region='us-east-1',accessKey='synthetic-access',secretKey='synthetic-secret',sessionToken='synthetic-session',logGroup='/example/private',stream='one')
with mock.patch('http.client.HTTPSConnection',return_value=connection):
 CloudWatch(g)([dict(message='synthetic',timestamp=1)],0.5)
_,values=connection.request.call_args
values['body']=values['body'].decode()
print(json.dumps(values))
`
	output, err := exec.Command(python, "-B", "-c", code).CombinedOutput()
	if err != nil {
		t.Fatal("signing fixture failed", err)
	}
	var captured struct {
		Body    string
		Headers map[string]string
	}
	if json.Unmarshal(output, &captured) != nil {
		t.Fatal("invalid synthetic signing fixture")
	}
	request, err := http.NewRequest("POST", "https://logs.us-east-1.amazonaws.com/", strings.NewReader(captured.Body))
	if err != nil {
		t.Fatal(err)
	}
	request.ContentLength = -1 // Python signs the declared header set; Content-Length is transport-owned.
	for name, value := range captured.Headers {
		if name != "authorization" {
			request.Header.Set(name, value)
		}
	}
	date, err := time.Parse("20060102T150405Z", captured.Headers["x-amz-date"])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(captured.Body))
	credentials := aws.Credentials{AccessKeyID: "synthetic-access", SecretAccessKey: "synthetic-secret", SessionToken: "synthetic-session"}
	if err := v4.NewSigner().SignHTTP(context.Background(), credentials, request, hex.EncodeToString(digest[:]), "logs", "us-east-1", date); err != nil {
		t.Fatal(err)
	}
	if request.Header.Get("Authorization") != captured.Headers["authorization"] {
		t.Fatal("uploader signature differs from official AWS signing implementation")
	}
}

func TestGrantClientNeverInheritsResponseBodyLogging(t *testing.T) {
	issuer := newHookGrantIssuer(aws.Config{Region: "us-east-1", ClientLogMode: aws.LogRequestWithBody | aws.LogResponseWithBody})
	if issuer.STS.(*sts.Client).Options().ClientLogMode != 0 || issuer.Logs.(*cloudwatchlogs.Client).Options().ClientLogMode != 0 {
		t.Fatal("grant API inherited body logging")
	}
}
