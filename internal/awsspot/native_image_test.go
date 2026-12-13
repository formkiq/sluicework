package awsspot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sluicework/internal/spot"
)

func TestNativeImageInstallsExactReviewedAssets(t *testing.T) {
	bundle, err := NativeImageAssets()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	input := filepath.Join(root, "public-assets.json")
	if err = os.WriteFile(input, data, 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(root, "image")
	command := exec.Command("python3", "../../infrastructure/spot-native-image/install-runtime.py", "--bundle", input, "--output", output)
	if result, err := command.CombinedOutput(); err != nil {
		t.Fatal("native image installer failed", err, string(result))
	}
	for name, source := range bundle["assets"].(map[string]string) {
		installed, err := os.ReadFile(filepath.Join(output, name))
		if err != nil || string(installed) != source {
			t.Fatal("image/dispatcher asset mismatch", name, err)
		}
		info, err := os.Stat(filepath.Join(output, name))
		mode := os.FileMode(0500)
		if name == "job-start.py" {
			mode = 0555
		}
		if err != nil || info.Mode().Perm() != mode {
			t.Fatal("native image file permissions differ", name, err)
		}
	}
	// The installer must not overwrite even a previously installed public asset.
	if err = exec.Command("python3", "../../infrastructure/spot-native-image/install-runtime.py", "--bundle", input, "--output", output).Run(); err == nil {
		t.Fatal("existing image was overwritten")
	}
}

func TestNativeImageHashVerificationWithoutHostPrivileges(t *testing.T) {
	bundle, err := NativeImageAssets()
	if err != nil {
		t.Fatal(err)
	}
	s := nativeScopedEntropySpec(t)
	script, err := RenderBootstrap(s)
	if err != nil {
		t.Fatal(err)
	}
	expanded := unpackNativeBootstrap(t, script)
	if strings.Contains(expanded, "def private_config(") || !strings.Contains(expanded, "NoNewPrivileges=yes") || !strings.Contains(expanded, "169.254.169.254") {
		t.Fatal("native image changed launch isolation or still ships immutable code")
	}
	var payload map[string]any
	config := strings.SplitN(strings.SplitN(expanded, "<<'SLUICEWORK_PRIVATE_CONFIG'\n", 2)[1], "\nSLUICEWORK_PRIVATE_CONFIG", 2)[0]
	if err = json.Unmarshal([]byte(config), &payload); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"bundle": bundle, "config": payload, "verification": nativeImageVerification})
	command := exec.Command("python3", "-B", "testdata/native-image.py")
	command.Stdin = bytes.NewReader(data)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatal("native image hash/isolation fixture", err, string(output))
	}
}

func TestNativeBootstrapFailureIsRejectedBeforeEC2(t *testing.T) {
	s := nativeScopedEntropySpec(t)
	s.NativeLifecycleVersion = spot.LegacyNativeScopedLifecycleVersion
	s.ImageVersion, s.Profile.ImageVersion = "", ""
	s.HookGrant.Binding = spot.HookBinding(s)
	f := &fakeEC2{}
	c := &EC2Cloud{Client: f, BackendID: s.BackendID, AccountID: "123456789012"}
	_, err := c.Launch(context.Background(), s)
	if !errors.Is(err, spot.ErrLaunchRejected) || errors.Is(err, spot.ErrNoCapacity) || err.Error() != "Spot launch rejected (bootstrap_size)" || f.launch != nil || f.imageCalls != 0 {
		t.Fatal("size rejection lost its private classification", err)
	}
}

func TestNativeRuntimeImageChecksOwnerVersionArchitectureAndRoot(t *testing.T) {
	for _, mode := range []string{"valid", "owner", "version", "architecture", "encryption", "extra-disk"} {
		t.Run(mode, func(t *testing.T) {
			s := nativeScopedEntropySpec(t)
			image := types.Image{ImageId: aws.String(s.ImageID), OwnerId: aws.String(s.ImageOwnerID), Architecture: types.ArchitectureValuesX8664, State: types.ImageStateAvailable, RootDeviceName: aws.String(s.RootDeviceName), RootDeviceType: types.DeviceTypeEbs, Tags: []types.Tag{{Key: aws.String("sluicework:image-version"), Value: aws.String(s.ImageVersion)}}, BlockDeviceMappings: []types.BlockDeviceMapping{{DeviceName: aws.String(s.RootDeviceName), Ebs: &types.EbsBlockDevice{Encrypted: aws.Bool(true)}}}}
			switch mode {
			case "owner":
				image.OwnerId = aws.String("099720109477")
			case "version":
				image.Tags = nil
			case "architecture":
				image.Architecture = types.ArchitectureValuesArm64
			case "encryption":
				image.BlockDeviceMappings[0].Ebs.Encrypted = aws.Bool(false)
			case "extra-disk":
				image.BlockDeviceMappings = append(image.BlockDeviceMappings, types.BlockDeviceMapping{DeviceName: aws.String("/dev/sdb")})
			}
			f := &fakeEC2{images: []types.Image{image}}
			c := &EC2Cloud{Client: f, BackendID: s.BackendID, AccountID: s.ImageOwnerID}
			_, err := c.Launch(context.Background(), s)
			if mode == "valid" {
				if err != nil || f.launch == nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, spot.ErrLaunchRejected) || errors.Is(err, spot.ErrNoCapacity) || f.launch != nil || err.Error() != "Spot launch rejected (image_validation)" {
				t.Fatal("unreviewed native image reached launch", err)
			}
		})
	}
}

func TestLegacyNativeScopedBootstrapFingerprint(t *testing.T) {
	s := nativeScopedEntropySpec(t)
	s.NativeLifecycleVersion = spot.LegacyNativeScopedLifecycleVersion
	s.ImageVersion, s.Profile.ImageVersion = "", ""
	s.JIT = "T05FX0pPQl9TRUNSRVQ="
	s.HookGrant.SessionToken = "synthetic-session-token"
	s.HookGrant.Binding = spot.HookBinding(s)
	script, err := RenderBootstrap(s)
	if err != nil {
		t.Fatal(err)
	}
	// Compared against the exact 9d4df75 renderer with the same synthetic spec.
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(script))); got != "e85867c0a6a59f08c6ba24b6f10ec2be23c75223b70618f1fe422146da078db3" {
		t.Fatal("accepted native v5 payload changed", got)
	}
}
