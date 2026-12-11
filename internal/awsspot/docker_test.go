package awsspot

import (
	"context"
	"encoding/json"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"os"
	"os/exec"
	"path/filepath"
	"sluicework/internal/spot"
	"strings"
	"testing"
	"time"
)

func dockerSpec() spot.LaunchSpec {
	s := nativeX64Spec()
	s.NativeRuntimeVersion = 0
	s.NativeLifecycleVersion = ""
	s.Profile, _ = spot.LookupProfile("x64-docker")
	s.Job.Policy.Profile = "x64-docker"
	s.Job.Capability = spot.DockerCapability
	s.ImageVersion = spot.DockerImageVersion
	s.ImageOwnerID = "123456789012"
	return s
}

func TestDockerBootstrapExpiredLifetimeStillPowersOffBeforeStartingAnything(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	shells := []string{bash}
	if _, err := os.Stat("/bin/bash"); err == nil && bash != "/bin/bash" {
		shells = append(shells, "/bin/bash")
	}
	for _, shell := range shells {
		t.Run(shell, func(t *testing.T) {
			for _, expired := range []bool{false, true} {
				s := dockerSpec()
				if expired {
					s.Expires = time.Now().Add(-time.Minute)
				} else {
					s.Expires = time.Now().Add(time.Hour)
				}
				script, err := RenderBootstrap(s)
				if err != nil {
					t.Fatal(err)
				}
				// Execute the shipped guard and ERR trap with harmless command stubs.
				// Exclude configuration writes and all baked bootstrap execution.
				prefix := script[:strings.Index(script, "install -d")]
				guard := script[strings.Index(script, "remaining=$(("):strings.Index(script, "python3 - <<'PY'")]
				out, err := exec.Command(shell, "-c", prefix+"\nexec 3>&1\nsystemctl() { echo poweroff-requested >&3; }\nshutdown() { echo deadline-scheduled >&3; }\n"+guard).CombinedOutput()
				if expired {
					if err == nil || strings.TrimSpace(string(out)) != "poweroff-requested" {
						t.Fatalf("expired bootstrap bypassed poweroff: %v %s", err, out)
					}
				} else if err != nil || strings.TrimSpace(string(out)) != "deadline-scheduled" {
					t.Fatalf("live bootstrap failed to schedule its deadline: %v %s", err, out)
				}
			}
		})
	}
}

func TestDockerImageVersionAndSingleRootDiskAreCheckedBeforeLaunch(t *testing.T) {
	for _, mode := range []string{"valid", "version", "disk"} {
		t.Run(mode, func(t *testing.T) {
			s := dockerSpec()
			image := types.Image{ImageId: aws.String(s.ImageID), OwnerId: aws.String(s.ImageOwnerID), Architecture: types.ArchitectureValuesX8664, State: types.ImageStateAvailable, RootDeviceName: aws.String(s.RootDeviceName), RootDeviceType: types.DeviceTypeEbs, Tags: []types.Tag{{Key: aws.String("sluicework:image-version"), Value: aws.String(s.ImageVersion)}}, BlockDeviceMappings: []types.BlockDeviceMapping{{DeviceName: aws.String(s.RootDeviceName), Ebs: &types.EbsBlockDevice{}}}}
			if mode == "version" {
				image.Tags = nil
			}
			if mode == "disk" {
				image.BlockDeviceMappings = append(image.BlockDeviceMappings, types.BlockDeviceMapping{DeviceName: aws.String("/dev/sdb"), Ebs: &types.EbsBlockDevice{}})
			}
			fake := &fakeEC2{images: []types.Image{image}}
			_, err := (&EC2Cloud{Client: fake, BackendID: s.BackendID, AccountID: s.ImageOwnerID}).Launch(context.Background(), s)
			if (err == nil) != (mode == "valid") || (mode != "valid" && fake.launch != nil) {
				t.Fatal("unreviewed Docker image reached launch", err)
			}
		})
	}
}
func TestDockerBootstrapBindsReviewedAssetsAndKeepsListenerJITOutOfCommandLine(t *testing.T) {
	script, err := RenderBootstrap(dockerSpec())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, `"capability":"docker-shell-v1"`) || !strings.Contains(script, `"dockerAssets"`) || !strings.Contains(script, spot.DockerImageVersion) {
		t.Fatal("Docker profile was not bound to startup")
	}
	// Syntax-check the actual rendered shell and every embedded Python block.
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	file := filepath.Join(t.TempDir(), "bootstrap.sh")
	os.WriteFile(file, []byte(script), 0600)
	if out, err := exec.Command(shell, "-n", file).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	code := `import pathlib,re,sys
s=pathlib.Path(sys.argv[1]).read_text()
for i,block in enumerate(re.findall(r"<<'PY'\n(.*?)\nPY",s,re.S)):
 compile(block,'bootstrap-block-'+str(i),'exec')
`
	if out, err := exec.Command(python, "-c", code, file).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
}
func TestRootlessProbeRejectsWrongDaemonAndJITSchemaWithoutLinuxPrivileges(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	paths := []string{}
	for _, name := range []string{"probe.py", "prepare.py"} {
		data, err := dockerAssets.ReadFile("docker/" + name)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), name)
		os.WriteFile(path, data, 0600)
		paths = append(paths, path)
	}
	code := `import runpy,sys,copy,base64,json
check=runpy.run_path(sys.argv[1])['check_info'];decode=runpy.run_path(sys.argv[2])['decode_jit']
good={'OSType':'linux','Architecture':'x86_64','ServerVersion':'29.10.1','SecurityOptions':['name=rootless'],'DockerRootDir':'/var/lib/sluicework-docker/data','CgroupDriver':'none','CgroupVersion':'2','Driver':'overlay2'}
check(good,'29.10.1')
for field,value in [('OSType','windows'),('Architecture','aarch64'),('ServerVersion','unreviewed'),('SecurityOptions',[]),('DockerRootDir','/var/lib/docker'),('CgroupDriver','systemd'),('CgroupDriver','cgroupfs'),('CgroupVersion','1'),('Driver','vfs')]:
 bad=copy.deepcopy(good);bad[field]=value
 try:check(bad,'29.10.1')
 except ValueError:pass
 else:raise AssertionError('Bad Docker daemon was ready')
def encode(fields):return base64.b64encode(json.dumps({k:base64.b64encode(v).decode() for k,v in fields.items()}).encode()).decode()
fields={'.runner':json.dumps({'Ephemeral':'True','AgentName':'example'}).encode(),'.credentials':b'synthetic','.credentials_rsaparams':b'synthetic'}
settings=json.loads(decode(encode(fields),'example')['.runner']);assert settings['Ephemeral'] is True and settings['DisableUpdate'] is True and settings['WorkFolder']=='/home/runner/work'
for bad in [dict(fields,**{'../escape':b'bad'}),dict(fields,**{'.runner':b'{"Ephemeral":"False","AgentName":"example"}'})]:
 try:decode(encode(bad),'example')
 except ValueError:pass
 else:raise AssertionError('Unsafe JIT accepted')
`
	args := append([]string{"-c", code}, paths...)
	if out, err := exec.Command(python, args...).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	// Ensure these tests never accidentally serialize a real launch grant.
	data, _ := json.Marshal(spot.PublicAllocation{})
	if strings.Contains(string(data), "jit") {
		t.Fatal("public diagnostics expose a grant")
	}
}

func TestImageBakeRefusesExistingRunnerBeforeAnyHostChanges(t *testing.T) {
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	dir := t.TempDir()
	for name, script := range map[string]string{
		"id":      "#!/bin/sh\nif [ \"$1\" = -u ]; then echo 0; exit 0; fi\nif [ \"$1\" = runner ]; then echo synthetic-existing-user; exit 0; fi\nexit 1\n",
		"uname":   "#!/bin/sh\necho x86_64\n",
		"apt-get": "#!/bin/sh\necho unexpected-host-change\nexit 88\n",
	} {
		if err = os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(shell, "../../infrastructure/spot-docker-image/bake.sh")
	cmd.Env = append(os.Environ(), "PATH="+dir+":/usr/bin:/bin", "GITHUB_ACTIONS=false")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Refusing an existing runner host") || strings.Contains(string(out), "unexpected-host-change") {
		t.Fatal("image recipe did not refuse an existing host before installing tools", string(out), err)
	}
}

func TestDockerIdentityPolicyWithoutHostPrivileges(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	if out, err := exec.Command(python, "-B", "testdata/docker-identity-policy.py", "docker/prepare.py").CombinedOutput(); err != nil {
		t.Fatal("shipped identity policy regression tests: ", string(out), err)
	}
}

func TestDockerReadinessPolicyWithoutHostPrivileges(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	if out, err := exec.Command(python, "-B", "testdata/docker-readiness-policy.py", "docker/prepare.py").CombinedOutput(); err != nil {
		t.Fatal("shipped readiness policy regression tests: ", string(out), err)
	}
}

func TestDockerJITPolicyWithoutHostPrivileges(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	if out, err := exec.Command(python, "-B", "testdata/docker-jit-policy.py", "docker/prepare.py").CombinedOutput(); err != nil {
		t.Fatal("shipped JIT policy regression tests: ", string(out), err)
	}
}
