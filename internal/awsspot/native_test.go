package awsspot

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sluicework/internal/spot"
)

func unpackNativeBootstrap(t *testing.T, script string) string {
	t.Helper()
	if !strings.HasPrefix(script, "\x1f\x8b") {
		return script
	}
	reader, err := gzip.NewReader(strings.NewReader(script))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	decoded, err := io.ReadAll(io.LimitReader(reader, 256<<10))
	if err != nil || len(decoded) >= 256<<10 {
		t.Fatal("invalid native bootstrap compression", err)
	}
	return string(decoded)
}

func TestNativeBootstrapShipsReviewedAssetsAndFitsEC2(t *testing.T) {
	for _, delivery := range []bool{false, true} {
		s := nativeX64Spec()
		s.NativeLifecycleVersion = spot.NativeLifecycleVersion
		s.Job.Kind = "build__NATIVE_ASSETS__"
		if delivery {
			granted := hookGrantSpec()
			s.Job.Policy.RuntimeMinutes = 55
			s.Expires = time.Now().Add(55 * time.Minute)
			s.HookDelivery = granted.HookDelivery
			api := &grantAPI{expiration: s.Expires.Add(time.Minute)}
			cloud := &EC2Cloud{BackendID: s.BackendID, AccountID: "123456789012", HookGrantIssuer: &HookGrantIssuer{Logs: api, STS: api}}
			grant, err := cloud.PrepareHookGrant(context.Background(), s)
			if err != nil {
				t.Fatal(err)
			}
			s.HookGrant = grant
			// Model realistic high-entropy grants rather than passing the size
			// check only because synthetic repeated characters compress well.
			entropy := rand.New(rand.NewSource(1))
			value := func(count int) string {
				raw := make([]byte, count)
				_, _ = entropy.Read(raw)
				return base64.StdEncoding.EncodeToString(raw)
			}
			s.JIT = value(2304)
			s.HookGrant.SessionToken = value(1152)
		}
		script, err := RenderBootstrap(s)
		if err != nil || len(script) > 16384 {
			t.Fatal("native bootstrap does not fit EC2", delivery, len(script), err)
		}
		t.Log("private native bootstrap bytes", delivery, len(script))
		expanded := unpackNativeBootstrap(t, script)
		if !strings.Contains(expanded, `"kind":"build__NATIVE_ASSETS__"`) {
			t.Fatal("private job data was interpreted as a template")
		}
		file := filepath.Join(t.TempDir(), "bootstrap.sh")
		if err = os.WriteFile(file, []byte(expanded), 0600); err != nil {
			t.Fatal(err)
		}
		if output, err := exec.Command("bash", "-n", file).CombinedOutput(); err != nil {
			t.Fatal("invalid expanded native bootstrap", err, string(output))
		}
		if !strings.Contains(expanded, "KillMode=mixed") || !strings.Contains(expanded, "TimeoutStopSec=8s") || !strings.Contains(expanded, "NoNewPrivileges=yes") {
			t.Fatal("supervisor/uploader lifecycle is not isolated")
		}
		assets, err := nativeRuntimeAssets(delivery)
		if err != nil || (assets["ack_delivery.py"] != "") != delivery {
			t.Fatal("unrequested uploader was included", err)
		}
		original := []byte(previousNativeLifecycle)
		for _, prefix := range []string{"def validate(", "    def record("} {
			before, e := pythonDefinition(string(original), prefix)
			after, err := pythonDefinition(assets["lifecycle.py"], prefix)
			if e != nil || err != nil || strings.TrimSpace(before) != strings.TrimSpace(after) {
				t.Fatal("native lifecycle schema/writer diverged", prefix, e, err)
			}
		}
		if delivery {
			original := []byte(previousNativeAck)
			for _, prefix := range []string{"class Outbox:", "class Buffer:", "class CloudWatch:", "def accepted_indices(", "def private_config(", "def run("} {
				before, e := pythonDefinition(string(original), prefix)
				after, err := pythonDefinition(assets["ack_delivery.py"], prefix)
				if e != nil || err != nil || strings.TrimSpace(before) != strings.TrimSpace(after) {
					t.Fatal("private delivery transport differs from reviewed runtime", e, err)
				}
			}
			if !strings.Contains(assets["collect.py"], "def sanitize(_): return None") || strings.Contains(assets["collect.py"], "def collect(") {
				t.Fatal("native uploader admits Actions hook records")
			}
		}
	}
}

func TestLegacyNativeBootstrapRemainsByteIdenticalAcrossUpgrade(t *testing.T) {
	s := nativeX64Spec()
	s.NativeLifecycleVersion = ""
	script, err := RenderBootstrap(s)
	if err != nil {
		t.Fatal(err)
	}
	baseline := strings.ReplaceAll(strings.ReplaceAll(legacyBootstrap, "__EXPIRES_EPOCH__", fmt.Sprint(s.Expires.Unix())), "__JOB_START_HOOK__", jobStartHook)
	start := strings.Index(script, "cat > /run/sluicework-spot/config.json <<'SLUICEWORK_PRIVATE_CONFIG'\n")
	if start < 0 {
		t.Fatal("legacy configuration missing")
	}
	config := strings.SplitN(script[start+len("cat > /run/sluicework-spot/config.json <<'SLUICEWORK_PRIVATE_CONFIG'\n"):], "\nSLUICEWORK_PRIVATE_CONFIG\n", 2)[0]
	if script != strings.ReplaceAll(baseline, "__PRIVATE_CONFIG__", config) {
		t.Fatal("old uncertain allocation received different bootstrap code")
	}
	s.NativeLifecycleVersion = spot.NativeLifecycleVersion
	if fresh, err := RenderBootstrap(s); err != nil || !strings.HasPrefix(fresh, "\x1f\x8b") {
		t.Fatal("new native supervisor revision was not bound", err)
	}
	s.NativeLifecycleVersion = "unreviewed"
	if _, err := RenderBootstrap(s); err == nil {
		t.Fatal("unreviewed native revision accepted")
	}
}

func TestPreviousNativeStatusWrappersStayFrozenForAcceptedAllocations(t *testing.T) {
	// An uncertain EC2 launch must retain its byte-identical accepted user data.
	for _, previous := range []struct{ version, script, digest string }{
		{spot.NativeLifecycleV1, nativeSupervisorV1, "49e8c86f5a36aa07972695492d07ecf133aed35aa5a88c71d58a32bbb11296f4"},
		{spot.NativeLifecycleV2, nativeSupervisorV2, "9d9e9ade0cdc5f5ae9ccc99040c80bd7fa7106ca79fd2db5f66328313b976a3e"},
	} {
		if fmt.Sprintf("%x", sha256.Sum256([]byte(previous.script))) != previous.digest {
			t.Fatal("accepted supervisor changed", previous.version)
		}
		for _, delivery := range []bool{false, true} {
			s := nativeX64Spec()
			s.NativeLifecycleVersion = previous.version
			if delivery {
				s.HookDelivery = hookGrantSpec().HookDelivery
				s.Job.Policy.RuntimeMinutes = 55
			}
			old, err := RenderBootstrap(s)
			if err != nil {
				t.Fatal("cannot reconcile accepted native revision", err)
			}
			assets, err := nativeRuntimeAssetsVersion(previous.version, delivery)
			if err != nil || assets["supervise.py"] != previous.script {
				t.Fatal("allocation received different status semantics", err)
			}
			s.NativeLifecycleVersion = spot.NativeLifecycleVersion
			fresh, err := RenderBootstrap(s)
			if err != nil || fresh == old {
				t.Fatal("new allocation did not bind listener recovery", err)
			}
		}
	}
}

func TestNativeSupervisorFixturesWithoutHostPrivileges(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	for _, version := range []string{spot.NativeLifecycleVersion, spot.NativeWorkerLifecycleVersion, spot.NativeScopedLifecycleVersion} {
		t.Run(version, func(t *testing.T) {
			dir := t.TempDir()
			assets, err := nativeRuntimeAssetsVersion(version, true)
			if err != nil {
				t.Fatal(err)
			}
			for name, data := range assets {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if output, err := exec.Command(python, "-B", "testdata/native-lifecycle.py", dir).CombinedOutput(); err != nil {
				t.Fatalf("native lifecycle regression: %v\n%s", err, output)
			}
		})
	}
}
