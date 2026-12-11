package awsspot

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"sluicework/internal/spot"
	"strings"
	"testing"
)

func TestContainerOverlayMatchesImageRecipeAndPreservesShellAssets(t *testing.T) {
	shell, _ := spot.LookupProfile("x64-docker")
	base, err := runtimeAssets(shell)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range base {
		old, e := dockerAssets.ReadFile("docker/" + name)
		if e != nil && (name == "collect.py" || name == "ack_delivery.py") {
			old, _ = containerAssets.ReadFile("containers/" + name)
		}
		if !bytes.Equal(old, data) {
			t.Fatal("shell-only asset changed", name)
		}
	}
	profile, _ := spot.LookupProfile(spot.ContainerProfile)
	assets, err := runtimeAssets(profile)
	if err != nil {
		t.Fatal(err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	directory := t.TempDir()
	if out, err := exec.Command(python, "../../infrastructure/spot-docker-image/install-container-overlay.py", "--output", directory).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	for _, name := range []string{"engine.mjs", "policy.mjs", "deny-containers.js", "preflight.mjs", "probe.py", "shell-probe.py", "worker-launch.c", "diagnostics.mjs", "collect.py", "ack_delivery.py", "listen.py", "supervise.py", "lifecycle.py"} {
		installed, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil || !bytes.Equal(installed, assets[name]) {
			t.Fatal("image and dispatcher asset digests differ", name, err)
		}
	}
	s := dockerSpec()
	s.Profile = profile
	s.Job.Policy.Profile = profile.ID
	s.Job.ContainerModes = spot.ContainerModes
	s.Job.ServiceNames = "database"
	s.ImageVersion = spot.ContainerImageVersion
	script, err := RenderBootstrap(s)
	if err != nil || !strings.Contains(script, `"containerModes":"`+spot.ContainerModes+`"`) || !strings.Contains(script, `"engine.mjs"`) {
		t.Fatal("container contract was not bound to boot", err)
	}
	// Dispatcher still schedules the independent shutdown deadline for this image.
	if !strings.Contains(script, "shutdown -h") {
		t.Fatal("missing independent shutdown")
	}
}

func TestContainerDiagnosticCollectorWithoutHostPrivileges(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	if output, err := exec.Command(python, "-B", "testdata/container-diagnostics.py").CombinedOutput(); err != nil {
		t.Fatalf("private collector policy: %v\n%s", err, output)
	}
}

func TestAcknowledgedDeliveryPolicyWithoutAWSOrHostPrivileges(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	if output, err := exec.Command(python, "-B", "testdata/ack-delivery.py").CombinedOutput(); err != nil {
		t.Fatalf("acknowledged delivery policy: %v\n%s", err, output)
	}
}

func TestWorkerLifecyclePoliciesWithoutHostPrivileges(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	if out, err := exec.Command(python, "-B", "testdata/lifecycle.py").CombinedOutput(); err != nil {
		t.Fatalf("lifecycle policy: %v\n%s", err, out)
	}
}

func TestFullLifetimeDeliveryWithoutCredentialsOrAWS(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python unavailable")
	}
	if output, err := exec.Command(python, "-B", "testdata/lifetime-delivery.py").CombinedOutput(); err != nil {
		t.Fatalf("whole-lifetime private delivery policy: %v\n%s", err, output)
	}
}
