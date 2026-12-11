package awsspot

import (
	"crypto/sha256"
	"encoding/hex"
	"sluicework/internal/spot"
	"strings"
	"testing"
	"time"
)

// Fingerprints computed from unchanged public main at e98cd46, using only synthetic fixtures.
func TestAcceptedMainBootstrapBytesSurviveMemoryRetryUpgrade(t *testing.T) {
	expected := map[string]string{"native-lifecycle-v1/false": "e4b5fb062fab3e92b67f6d04a4c75e13f07049c73a8fca6fd66e20a5ad92258a", "native-lifecycle-v1/true": "9ea282f3d8122d6b86002f007afade78db39b6ded771f9700af68b6a6f2bd335", "native-lifecycle-v2/false": "ab36bbb40c97671cdf3d02a162d2e40b0014da77f4c1e0d1f568e4f91c78a86a", "native-lifecycle-v2/true": "10002f0ba133aff4ca99cff8329f33aa26a368ab51c45deaf5b03b2c88f0429b", "native-lifecycle-v3/false": "57afc96f644e4e795618c496bffe3dbd49f785f96722f5361c8d703310273251", "native-lifecycle-v3/true": "8b1731af9890641ff2473a68e5b0547a1f16384558cc0b950602c8c01573c60e", "docker-v9/false": "fcbb818ead969b10d98c82965b7bef1235c04ee31e3e21fe2e8f19c5046f621d", "docker-v9/true": "1d5f8a3829000fffff7894dca6e1c7af78f8abc369bd1e88a9367231280ae8d4", "actions-v18/false": "e940e7dd3d6a520ccae2b596e74a9a7e80e5d7f9f9bae9337b13376b878c2f36", "actions-v18/true": "b5aff7ffce536732dfd711f2ca2fd92a6e3297f95d055b6997baf56d34386a40"}
	for _, kind := range []string{"native-lifecycle-v1", "native-lifecycle-v2", "native-lifecycle-v3", "docker-v9", "actions-v18"} {
		for _, delivery := range []bool{false, true} {
			s := nativeX64Spec()
			s.NativeLifecycleVersion = kind
			s.Expires = time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
			s.Job.Policy.RuntimeMinutes = 30
			if strings.HasPrefix(kind, "docker") || strings.HasPrefix(kind, "actions") {
				s = hookGrantSpec()
				s.Expires = time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
				s.Job.Policy.RuntimeMinutes = 30
				s.NativeLifecycleVersion = ""
				name, version := "x64-docker", "ubuntu24.04-docker29.10.1-v9"
				s.Job.ContainerModes = ""
				if kind == "actions-v18" {
					name = spot.ContainerProfile
					version = "ubuntu24.04-docker29.10.1-actions-v18"
					s.Job.ContainerModes = "docker-job-v1,docker-action-v1"
				}
				s.Profile, _ = spot.LookupProfile(name)
				s.Profile.ImageVersion = version
				s.ImageVersion = version
				s.Job.Policy.Profile = name
			}
			s.HookDelivery = nil
			s.HookGrant = nil
			if delivery {
				s.HookDelivery = hookGrantSpec().HookDelivery
				s.HookGrant = &spot.HookGrant{Region: "us-east-1", LogGroup: "/example/private", Stream: "sluicework-hooks/" + s.BackendID + "/" + s.ClientToken, AllocationID: s.ClientToken, AccessKey: strings.Repeat("a", 20), SecretKey: strings.Repeat("b", 20), SessionToken: strings.Repeat("c", 20), Expires: s.Expires.Add(time.Minute)}
			}
			script, err := RenderBootstrap(s)
			if err != nil {
				t.Fatal(kind, err)
			}
			key := kind + "/false"
			if delivery {
				key = kind + "/true"
			}
			sum := sha256.Sum256([]byte(script))
			actual := strings.ToLower(hex.EncodeToString(sum[:]))
			if actual != expected[key] {
				t.Fatal("accepted main allocation changed", key, actual)
			}
		}
	}

}
