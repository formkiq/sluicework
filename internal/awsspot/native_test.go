package awsspot

import (
	"bytes"
	"compress/gzip"
	"io"
	"sluicework/internal/spot"
	"strings"
	"testing"
	"time"
)

func TestNativeRuntimePreservesLegacyLaunchAndBoundsNewDeliveryPayload(t *testing.T) {
	s := spec()
	s.NativeRuntimeVersion = 0
	legacy, err := RenderBootstrap(s)
	if err != nil || strings.Contains(legacy, "sluicework-native") || !strings.Contains(legacy, "subprocess.run(['runuser'") {
		t.Fatal("already-reserved native launch changed", err)
	}
	s.NativeRuntimeVersion = 1
	modern, err := RenderBootstrap(s)
	if err != nil || !strings.Contains(modern, "worker_status") || !strings.Contains(modern, "/proc/vmstat") {
		t.Fatal("native root diagnostics missing", err)
	}
	first, err := bootstrapUserData(modern)
	if err != nil || len(first) > 16384 {
		t.Fatal(err)
	}
	second, _ := RenderBootstrap(s)
	again, _ := bootstrapUserData(second)
	if !bytes.Equal(first, again) {
		t.Fatal("idempotent native launch bytes changed")
	}
	if bytes.HasPrefix(first, []byte{0x1f, 0x8b}) {
		reader, _ := gzip.NewReader(bytes.NewReader(first))
		data, _ := io.ReadAll(reader)
		reader.Close()
		if string(data) != modern {
			t.Fatal("cloud-init cannot recover reviewed native script")
		}
	}
	// A native opt-in uses the same reviewed allocation-only uploader. No
	// Docker AMI/capability is smuggled into its bootstrap.
	delivery := hookGrantSpec()
	delivery.Profile, _ = spot.LookupProfile("x64-memory")
	delivery.NativeRuntimeVersion = 1
	delivery.ImageVersion = ""
	delivery.Job.Capability = ""
	delivery.Job.ContainerModes = ""
	delivery.Job.Policy.Profile = "x64-memory"
	delivery.Job.ServiceNames = ""
	delivery.HookGrant = &spot.HookGrant{Region: "us-east-1", LogGroup: "/example/private", Stream: "sluicework-hooks/" + delivery.BackendID + "/" + delivery.ClientToken, AllocationID: delivery.ClientToken, AccessKey: strings.Repeat("a", 20), SecretKey: strings.Repeat("b", 20), SessionToken: strings.Repeat("c", 20), Expires: delivery.Expires.Add(time.Minute)}
	private, err := RenderBootstrap(delivery)
	if err != nil || !strings.Contains(private, "class CloudWatch") || !strings.Contains(private, "outbox.seal") {
		t.Fatal("native memory profile rejected private delivery setup", err)
	}
	if encoded, err := bootstrapUserData(private); err != nil || len(encoded) > 16384 {
		t.Fatal("private native bootstrap exceeds EC2 bounds", err)
	}
}
