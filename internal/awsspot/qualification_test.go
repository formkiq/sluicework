package awsspot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sluicework/internal/spot"
)

func qualifiedNativeSpec(t *testing.T) spot.LaunchSpec {
	s := nativeScopedEntropySpec(t)
	s.Job.ID = "11111111-1111-4111-8111-111111111111"
	s.Job.WorkerEvidence = true
	s.Job.NativeQualification = &spot.NativeQualification{Version: 1, Mode: "listener_loss", RequestID: s.Job.ID, ParentRunID: 41, SourceSHA: s.Job.SourceSHA, WorkflowSHA: s.Job.WorkflowSHA, Until: s.Expires.Add(-time.Hour).Truncate(time.Second), AfterReadySeconds: 10}
	s.ClientToken = spot.AllocationToken(s.BackendID, s.Job)
	s.Name, s.Label = "sluicework-spot-"+s.ClientToken[:24], "sluicework-spot-"+s.ClientToken[:24]
	s.HookGrant.AllocationID = s.ClientToken
	s.HookGrant.Stream = "sluicework-hooks/" + s.BackendID + "/" + s.ClientToken
	s.HookGrant.Binding = spot.HookBinding(s)
	return s
}

func TestNativeQualificationOverlayIsBoundedAndSeparateFromFrozenRuntime(t *testing.T) {
	s := qualifiedNativeSpec(t)
	script, err := RenderBootstrap(s)
	if err != nil || len(script) > 16384 {
		t.Fatal("qualified bootstrap does not fit", len(script), err)
	}
	text := unpackNativeBootstrap(t, script)
	if strings.Contains(text, nativeQualificationV1) || !strings.Contains(text, "/usr/local/libexec/sluicework-native-qualification/v1.py") || !strings.Contains(text, "Native qualification asset differs from reviewed version") || !strings.Contains(text, "\nexec /usr/bin/python3 /usr/local/libexec/sluicework-native/supervise.py") {
		t.Fatal("fixture changed supervisor or helper isolation")
	}
	plain, err := RenderBootstrap(nativeScopedEntropySpec(t))
	if err != nil || strings.Contains(unpackNativeBootstrap(t, plain), "native-qualification") {
		t.Fatal("default allocation gained qualification code")
	}
	for i, mutate := range []func(*spot.LaunchSpec){
		func(s *spot.LaunchSpec) { s.Job.NativeQualification.ParentRunID++ },
		func(s *spot.LaunchSpec) { s.Job.SourceSHA = strings.Repeat("e", 40) },
		func(s *spot.LaunchSpec) { s.Job.WorkerEvidence = false },
		func(s *spot.LaunchSpec) { s.NativeLifecycleVersion = spot.LegacyNativeScopedLifecycleVersion },
		func(s *spot.LaunchSpec) { s.HookDelivery = nil },
	} {
		changed := qualifiedNativeSpec(t)
		mutate(&changed)
		if _, err := RenderBootstrap(changed); err == nil {
			t.Fatal("mutated fixture identity accepted", i)
		}
	}
	config := strings.SplitN(strings.SplitN(text, "<<'SLUICEWORK_PRIVATE_CONFIG'\n", 2)[1], "\nSLUICEWORK_PRIVATE_CONFIG", 2)[0]
	bundle, _ := NativeImageAssets()
	payload, _ := json.Marshal(map[string]any{"bundle": bundle, "config": json.RawMessage(config), "qualificationVerification": nativeQualificationVerification()})
	cmd := exec.Command("python3", "-B", "testdata/native-qualification.py")
	cmd.Stdin = bytes.NewReader(payload)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatal("qualification fixtures", err, string(output))
	}
}

func TestNativeQualificationMaximumBootstrapFitsWithoutChangingImage(t *testing.T) {
	s := qualifiedNativeSpec(t)
	entropy := rand.New(rand.NewSource(42))
	value := func(n int) string {
		data := make([]byte, n)
		_, _ = entropy.Read(data)
		return base64.StdEncoding.EncodeToString(data)
	}
	s.JIT, s.HookGrant.SessionToken = value(6144), value(3072)
	script, err := RenderBootstrap(s)
	if err != nil || len(script) > 16384 {
		t.Fatal("maximum qualification payload exceeds EC2", len(script), err)
	}
}

func TestQualificationImageRequiresSeparateVersionAndRootOnlyAsset(t *testing.T) {
	s := qualifiedNativeSpec(t)
	image := types.Image{ImageId: aws.String(s.ImageID), OwnerId: aws.String(s.ImageOwnerID), Architecture: types.ArchitectureValuesX8664, State: types.ImageStateAvailable, RootDeviceName: aws.String(s.RootDeviceName), RootDeviceType: types.DeviceTypeEbs, Tags: []types.Tag{{Key: aws.String("sluicework:image-version"), Value: aws.String(s.ImageVersion)}}, BlockDeviceMappings: []types.BlockDeviceMapping{{DeviceName: aws.String(s.RootDeviceName), Ebs: &types.EbsBlockDevice{Encrypted: aws.Bool(true)}}}}
	for _, tagged := range []bool{false, true} {
		v := image
		if tagged {
			v.Tags = append(append([]types.Tag(nil), image.Tags...), types.Tag{Key: aws.String("sluicework:qualification-version"), Value: aws.String(spot.NativeQualificationVersion)})
		}
		f := &fakeEC2{images: []types.Image{v}}
		cloud := &EC2Cloud{Client: f, BackendID: s.BackendID, AccountID: s.ImageOwnerID}
		_, err := cloud.Launch(context.Background(), s)
		if tagged {
			if err != nil || f.launch == nil {
				t.Fatal("qualified image rejected", err)
			}
		} else if !errors.Is(err, spot.ErrLaunchRejected) || f.launch != nil {
			t.Fatal("ordinary image admitted qualification", err)
		}
	}
	data, _ := json.Marshal(NativeQualificationAssets())
	root := t.TempDir()
	input := filepath.Join(root, "bundle.json")
	output := filepath.Join(root, "qualification")
	if err := os.WriteFile(input, data, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", "../../infrastructure/spot-native-image/install-runtime.py", "--qualification", "--bundle", input, "--output", output)
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatal("qualification installer", err, string(raw))
	}
	asset := filepath.Join(output, "v1.py")
	info, err := os.Stat(asset)
	if err != nil || info.Mode().Perm() != 0500 {
		t.Fatal("qualification helper mode differs", err)
	}
	text, err := os.ReadFile(asset)
	if err != nil || string(text) != nativeQualificationV1 {
		t.Fatal("qualification helper differs from dispatcher", err)
	}
	if err := exec.Command("python3", "../../infrastructure/spot-native-image/install-runtime.py", "--qualification", "--bundle", input, "--output", output).Run(); err == nil {
		t.Fatal("qualification installer overwrote existing runtime")
	}
}
