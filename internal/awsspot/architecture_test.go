package awsspot

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"os"
	"os/exec"
	"path/filepath"
	"sluicework/internal/spot"
	"strings"
	"testing"
)

func nativeX64Spec() spot.LaunchSpec {
	s := spec()
	s.Profile, _ = spot.LookupProfile("x64-standard")
	s.Job.Platform = "linux-x64"
	s.Job.Policy.Platform = "linux-x64"
	s.Job.Policy.Profile = "x64-standard"
	s.ImageOwnerID = "099720109477"
	s.Package.URL = strings.Replace(s.Package.URL, "linux-arm64-", "linux-x64-", 1)
	return s
}
func TestImageValidationRejectsWrongOwnerArchitectureStateAndRootBeforeLaunch(t *testing.T) {
	for _, variant := range []string{"valid", "owner", "architecture", "state", "root", "device-type", "id", "unavailable"} {
		t.Run(variant, func(t *testing.T) {
			image := types.Image{ImageId: aws.String("ami-00000000000000001"), Architecture: types.ArchitectureValuesX8664, State: types.ImageStateAvailable, RootDeviceName: aws.String("/dev/sda1"), RootDeviceType: types.DeviceTypeEbs, OwnerId: aws.String("099720109477")}
			switch variant {
			case "owner":
				image.OwnerId = aws.String("123456789012")
			case "architecture":
				image.Architecture = types.ArchitectureValuesArm64
			case "state":
				image.State = types.ImageStatePending
			case "root":
				image.RootDeviceName = aws.String("/dev/xvda")
			case "device-type":
				image.RootDeviceType = types.DeviceTypeInstanceStore
			case "id":
				image.ImageId = aws.String("ami-00000000000000002")
			}
			f := &fakeEC2{images: []types.Image{image}}
			if variant == "unavailable" {
				f.images = []types.Image{}
			}
			_, err := (&EC2Cloud{Client: f, BackendID: "test", AccountID: "123456789012"}).Launch(context.Background(), nativeX64Spec())
			if variant == "valid" {
				if err != nil || f.launch == nil || f.launch.InstanceType != types.InstanceTypeC6iLarge {
					t.Fatal(err)
				}
			} else if !errors.Is(err, spot.ErrLaunchRejected) || f.launch != nil {
				t.Fatal("bad AMI reached RunInstances", err)
			}
		})
	}
}
func TestStartGateChecksActualHostAndRequestedAllocationArchitecture(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	file := filepath.Join(t.TempDir(), "gate.py")
	os.WriteFile(file, []byte(jobStartHook), 0600)
	test := `import runpy,copy,sys
f=runpy.run_path(sys.argv[1])['authorized']
for p,m in [('linux-x64','x86_64'),('linux-arm64','aarch64')]:
 e={'platform':p,'label':'spot-one','job':{'platform':p,'policy':{'platform':p},'repository':'team/site','workflowRef':'team/site/.github/workflows/sluicework-build.yml@refs/heads/main','workflowSha':'abc','sourceSha':'def','requestId':'123-local','kind':'site','artifactTarget':'native-target'}}
 env={'GITHUB_REPOSITORY':'team/site','GITHUB_WORKFLOW_REF':e['job']['workflowRef'],'GITHUB_SHA':'abc','GITHUB_EVENT_NAME':'workflow_dispatch'}
 event={'inputs':{'request_id':'123-local','source_sha':'def','build_kind':'site','host':'local','local_platform':p,'machine_label':'spot-one','artifact_target':'native-target'}}
 assert f(env,event,e,'Linux',m)
 assert not f(env,event,e,'Darwin',m)
 assert not f(env,event,e,'Linux','aarch64' if m=='x86_64' else 'x86_64')
 bad=copy.deepcopy(event);bad['inputs']['local_platform']='linux-arm64' if p=='linux-x64' else 'linux-x64';assert not f(env,bad,e,'Linux',m)
 bad=copy.deepcopy(event);bad['inputs']['artifact_target']='wrong-target';assert not f(env,bad,e,'Linux',m)
`
	if out, err := exec.Command(python, "-c", test, file).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
}
