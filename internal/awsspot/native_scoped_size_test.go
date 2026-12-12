package awsspot

import (
	"context"
	"encoding/base64"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"sluicework/internal/spot"
)

func nativeScopedEntropySpec(t *testing.T) spot.LaunchSpec {
	t.Helper()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	s := nativeX64Spec()
	s.NativeLifecycleVersion = spot.NativeScopedLifecycleVersion
	s.ImageVersion, s.Profile.ImageVersion = spot.NativeScopedImageVersion, spot.NativeScopedImageVersion
	s.ImageOwnerID = "123456789012"
	s.Job.Policy.RuntimeMinutes, s.Expires = 120, now.Add(120*time.Minute)
	s.HookDelivery = &spot.HookDeliveryConfig{CredentialMode: spot.ScopedSessionDelivery, LogGroupARN: hookGrantSpec().HookDelivery.LogGroupARN}
	entropy := rand.New(rand.NewSource(1))
	value := func(n int) string {
		data := make([]byte, n)
		_, _ = entropy.Read(data)
		return base64.StdEncoding.EncodeToString(data)
	}
	s.JIT = value(2304)
	f := &scopedGrantAPI{now: now, parentEnd: now.Add(4 * time.Hour)}
	f.token = value(1152)
	c := &EC2Cloud{BackendID: s.BackendID, AccountID: "123456789012", HookGrantIssuer: &HookGrantIssuer{Logs: f, Scoped: f, Now: func() time.Time { return now }}}
	grant, err := c.PrepareHookGrant(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	s.HookGrant = grant
	return s
}

func TestNativeScopedBootstrapFitsEC2(t *testing.T) {
	for _, profile := range []string{"standard", "x64-standard", "x64-memory"} {
		for _, minutes := range []int{15, 55, 56, 120, 180} {
			for _, maximum := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%dm/max=%v", profile, minutes, maximum), func(t *testing.T) {
					s := nativeScopedEntropySpec(t)
					s.Profile, _ = spot.ProfileForVersion(profile, spot.NativeScopedImageVersion)
					s.Job.Platform, s.Job.Policy.Platform, s.Job.Policy.Profile = s.Profile.ExecutionPlatform(), s.Profile.ExecutionPlatform(), profile
					s.Package.URL = strings.Replace(s.Package.URL, "linux-x64-", "linux-"+spot.RunnerArch(s.Job.ExecutionPlatform())+"-", 1)
					s.Expires = s.Expires.Add(time.Duration(minutes-120)*time.Minute + 123456789)
					s.Job.Policy.RuntimeMinutes = minutes
					if maximum {
						entropy := rand.New(rand.NewSource(2))
						value := func(n int) string {
							data := make([]byte, n)
							_, _ = entropy.Read(data)
							return base64.StdEncoding.EncodeToString(data)
						}
						s.JIT = value(6144)
						s.HookGrant.SessionToken = value(3072)
						s.BackendID = strings.Repeat("b", 100)
						s.HookGrant.LogGroup = strings.Repeat("g", 512)
						s.HookDelivery.LogGroupARN = "arn:aws:logs:us-east-1:123456789012:log-group:" + s.HookGrant.LogGroup
						s.HookGrant.Stream = "sluicework-hooks/" + s.BackendID + "/" + s.ClientToken
					}
					s.HookGrant.Binding = spot.HookBinding(s)
					s.HookGrant.BoundUntil = s.Expires.Truncate(time.Second).Add(spot.HookDeliveryMargin)
					s.HookGrant.Expires = s.HookGrant.BoundUntil
					script, err := RenderBootstrap(s)
					if err != nil || len(script) > 16384 {
						t.Fatal("native scoped bootstrap exceeds EC2 limit", len(script), err)
					}
					data, err := bootstrapUserData(script)
					if err != nil || len(data) > 16384 {
						t.Fatal("wire payload exceeds EC2 limit", err)
					}
				})
			}
		}
	}
}
