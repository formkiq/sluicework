package awsspot

import (
	"crypto/sha256"
	"encoding/hex"
	"sluicework/internal/spot"
	"strings"
	"testing"
	"time"
)

// Fingerprints generated from the exact requested PR #21 base, with synthetic
// IDs/credentials and a fixed expiry. Includes native and both old Docker AMIs.
func TestLegacyLifecycleBootstrapBytesMatchPR21(t *testing.T) {
	for _, kind := range []string{"native-v0", "native-v1", "native-private-v1", "docker-v10", "actions-v19"} {
		s := hookGrantSpec()
		s.Expires = time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		if strings.HasPrefix(kind, "native") {
			s.Profile, _ = spot.LookupProfile("x64-memory")
			s.NativeRuntimeVersion = 1
			s.ImageVersion = ""
			s.Job.Capability = ""
			s.Job.ContainerModes = ""
			s.Job.ServiceNames = ""
			s.Job.Policy.Profile = "x64-memory"
			if kind == "native-v0" {
				s.NativeRuntimeVersion = 0
				s.HookDelivery = nil
			}
			if kind == "native-v1" {
				s.HookDelivery = nil
			}
		} else {
			name, version := "x64-docker", "ubuntu24.04-docker29.10.1-v10"
			if kind == "actions-v19" {
				name = spot.ContainerProfile
				version = "ubuntu24.04-docker29.10.1-actions-v19"
			} else {
				s.Job.ContainerModes = ""
				s.Job.ServiceNames = ""
			}
			s.Profile, _ = spot.LookupProfile(name)
			s.Profile.ImageVersion = version
			s.ImageVersion = version
			s.Job.Policy.Profile = name
		}
		if s.HookDelivery != nil {
			s.HookGrant = &spot.HookGrant{Region: "us-east-1", LogGroup: "/example/private", Stream: "sluicework-hooks/" + s.BackendID + "/" + s.ClientToken, AllocationID: s.ClientToken, AccessKey: strings.Repeat("a", 20), SecretKey: strings.Repeat("b", 20), SessionToken: strings.Repeat("c", 20), Expires: s.Expires.Add(time.Minute)}
		}
		output, err := RenderBootstrap(s)
		if err != nil {
			t.Fatal(kind, err)
		}
		sum := sha256.Sum256([]byte(output))
		expected := map[string]string{"native-v0": "fa32bc3d21210ef6e30d2d9482657cf583af4efe6454c2978d27744a18fd2e67", "native-v1": "b5907a29f504ad944986fcd628cf4d5aecfeada444535751ba6acc69faf33afc", "native-private-v1": "83e3da54ddc59cc365e7a5794c19b4794b63f0570527ffebbdbb95a63f6cf2d3", "docker-v10": "11ee2d504b280768e914e418b06c9add77bc1c3a813c4950c22a31035ca5b4b3", "actions-v19": "05df35324ede958126cc56c8b5362c54ca4029c956e50e7f61c2c5bb677def84"}
		if hex.EncodeToString(sum[:]) != expected[kind] {
			t.Fatal("already-accepted bootstrap changed", kind, hex.EncodeToString(sum[:]))
		}
	}
}
