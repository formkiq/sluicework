package awsspot

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sluicework/internal/spot"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Native Docker compatibility regression for the generated scratch image. The
// CI daemon is not the production rootless daemon; the live shell fixture and
// startup gate separately run the full shipped probe as the rootless job UID.
func TestUbuntuBootstrapDockerProbeExecutable(t *testing.T) {
	if os.Getenv("SLUICEWORK_TEST_SPOT_BOOTSTRAP") != "1" {
		t.Skip("requires disposable Linux Docker host")
	}
	if runtime.GOOS != "linux" {
		t.Fatal("scratch execution fixture requires native Linux")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "compiled-probe")
	if out, err := exec.Command("cc", "-static", "-O2", "-Wall", "-Wextra", "-Werror", "docker/probe.c", "-o", binary).CombinedOutput(); err != nil {
		t.Fatalf("compile native static probe: %v\n%s", err, out)
	}
	code := `import pathlib,runpy,sys
p=pathlib.Path(sys.argv[1]);write=runpy.run_path('docker/probe.py')['write_probe_context']
write(p,pathlib.Path(sys.argv[2]).read_bytes())
assert not (p/'probe').stat().st_mode & 0o111, 'Source fixture must remain non-executable'
`
	if out, err := exec.Command("python3", "-B", "-c", code, dir, binary).CombinedOutput(); err != nil {
		t.Fatalf("generate actual readiness context: %v\n%s", err, out)
	}
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0777); err != nil {
		t.Fatal(err)
	}
	// Only a synthetic bind-proof directory is shared with the non-root
	// container. No credentials, host sockets or network are mounted.
	if err := os.Chmod(work, 0777); err != nil {
		t.Fatal(err)
	}
	generated, err := os.ReadFile(filepath.Join(dir, "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"generated", "old-copy-negative-control"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			image := "sluicework-scratch-executable-test:" + strconv.Itoa(os.Getpid()) + "-" + mode
			container := "sluicework-scratch-executable-" + strconv.Itoa(os.Getpid()) + "-" + mode
			t.Cleanup(func() {
				cleanup, done := context.WithTimeout(context.Background(), 20*time.Second)
				defer done()
				_ = exec.CommandContext(cleanup, "docker", "rm", "--force", container).Run()
				_ = exec.CommandContext(cleanup, "docker", "image", "rm", "--force", image).Run()
			})
			contents := string(generated)
			if mode != "generated" {
				contents = strings.Replace(contents, "COPY --chmod=0555 probe /probe", "COPY probe /probe", 1)
				if contents == string(generated) {
					t.Fatal("negative control did not remove executable mode")
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.CommandContext(ctx, "docker", "build", "--network=none", "--tag", image, dir).CombinedOutput(); err != nil {
				t.Fatalf("scratch build must succeed in both cases: %v\n%s", err, out)
			}
			out, err := exec.CommandContext(ctx, "docker", "run", "--rm", "--name", container, "--network=none", "--user", "65534:65534", "--cap-drop=ALL", "--security-opt", "no-new-privileges", "--mount", "type=bind,src="+work+",dst=/work", image).CombinedOutput()
			if mode != "generated" {
				if err == nil || !strings.Contains(strings.ToLower(string(out)), "permission denied") {
					t.Fatalf("old COPY must reproduce exec permission failure: %v\n%s", err, out)
				}
				return
			}
			if err != nil || strings.TrimSpace(string(out)) != "sluicework-docker-ready" {
				t.Fatalf("built probe must execute as non-root: %v\n%s", err, out)
			}
			proof, err := os.ReadFile(filepath.Join(work, "bind-proof"))
			if err != nil || string(proof) != "workspace bind mount works\n" {
				t.Fatal("executed probe did not write its workspace proof", err)
			}
		})
	}
}

// This needs a disposable Linux Docker host, never a live Spot machine. The
// container has no external network, no real runner grant and no host services.
func TestUbuntuBootstrapPrivilegesAndMetadataFirewall(t *testing.T) {
	if os.Getenv("SLUICEWORK_TEST_SPOT_BOOTSTRAP") != "1" {
		t.Skip("set SLUICEWORK_TEST_SPOT_BOOTSTRAP=1 on a disposable Linux Docker host")
	}
	if runtime.GOOS != "linux" {
		t.Fatal("bootstrap integration requires Linux")
	}
	dir := t.TempDir()
	runner, e := os.ReadFile("testdata/fake-runner.sh")
	if e != nil {
		t.Fatal(e)
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	// Deliberately retain a status-masking shell wrapper as a negative control.
	// The reviewed supervisor must exec the listener, never this wrapper.
	wrapper := []byte("#!/bin/sh\n./bin/Runner.Listener run \"$@\"\nexit 0\n")
	if e = tw.WriteHeader(&tar.Header{Name: "run.sh", Mode: 0755, Size: int64(len(wrapper))}); e != nil {
		t.Fatal(e)
	}
	if _, e = tw.Write(wrapper); e != nil {
		t.Fatal(e)
	}
	if e = tw.WriteHeader(&tar.Header{Name: "bin/Runner.Listener", Mode: 0755, Size: int64(len(runner))}); e != nil {
		t.Fatal(e)
	}
	if _, e = tw.Write(runner); e != nil {
		t.Fatal(e)
	}
	if e = tw.Close(); e != nil {
		t.Fatal(e)
	}
	if e = gz.Close(); e != nil {
		t.Fatal(e)
	}
	s := spec()
	s.NativeLifecycleVersion = spot.NativeLifecycleVersion
	if runtime.GOARCH == "amd64" {
		s.Profile, _ = spot.LookupProfile("x64-standard")
		s.Job.Platform = "linux-x64"
		s.Job.Policy.Platform = "linux-x64"
		s.Job.Policy.Profile = "x64-standard"
		s.Package.URL = strings.Replace(s.Package.URL, "linux-arm64-", "linux-x64-", 1)
	}
	digest := sha256.Sum256(archive.Bytes())
	s.Package.SHA256 = hex.EncodeToString(digest[:])
	script, e := RenderBootstrap(s)
	if e != nil {
		t.Fatal(e)
	}
	for name, data := range map[string][]byte{"runner.tar.gz": archive.Bytes(), "bootstrap.sh": []byte(unpackNativeBootstrap(t, script))} {
		if e = os.WriteFile(filepath.Join(dir, name), data, 0600); e != nil {
			t.Fatal(e)
		}
	}
	image := "sluicework-bootstrap-test:" + strconv.Itoa(os.Getpid())
	if out, e := exec.Command("docker", "build", "--tag", image, "testdata").CombinedOutput(); e != nil {
		t.Fatalf("build disposable Ubuntu fixture: %v\n%s", e, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "image", "rm", "--force", image).Run() })
	for _, mode := range []string{"normal", "root-user", "firewall-failure"} {
		t.Run(mode, func(t *testing.T) {
			args := []string{"run", "--rm", "--network", "none", "--cap-add", "NET_ADMIN",
				"--sysctl", "net.ipv6.conf.all.disable_ipv6=0", "--sysctl", "net.ipv6.conf.default.disable_ipv6=0",
				"--mount", "type=bind,src=" + dir + ",dst=/fixture,readonly", image, mode}
			if out, e := exec.Command("docker", args...).CombinedOutput(); e != nil {
				t.Fatalf("isolated bootstrap %s: %v\n%s", mode, e, out)
			} else {
				t.Log(string(out))
			}
		})
	}
}

// This uses synthetic credentials and a fake worker in a disposable container.
// It exercises the actual setuid trampoline and kernel permissions, not mocks.
func TestUbuntuBootstrapWorkerCredentialIsolation(t *testing.T) {
	for _, profile := range []string{"x64-docker", spot.ContainerProfile} {
		t.Run(profile, func(t *testing.T) { testWorkerCredentialIsolation(t, profile) })
	}
}
func testWorkerCredentialIsolation(t *testing.T, profile string) {
	if os.Getenv("SLUICEWORK_TEST_SPOT_BOOTSTRAP") != "1" {
		t.Skip("requires disposable Linux Docker host")
	}
	dir := t.TempDir()
	for source, dest := range map[string]string{"testdata/worker-Dockerfile": "Dockerfile", "testdata/worker-boundary-probe.py": "worker-boundary-probe.py", "docker/worker-launch.c": "worker-launch.c", "docker/prepare.py": "prepare.py", "docker/lifecycle.py": "lifecycle.py"} {
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if dest == "worker-launch.c" {
			p, _ := spot.LookupProfile(profile)
			assets, e := runtimeAssets(p)
			if e != nil {
				t.Fatal(e)
			}
			data = assets["worker-launch.c"]
		}
		if dest == "worker-boundary-probe.py" {
			data = []byte(strings.Replace(string(data), "assert os.environ['DOCKER_HOST']", "assert os.environ['SLUICEWORK_RUNNER_PROFILE']=='"+profile+"'\nassert os.environ['DOCKER_HOST']", 1))
		}
		if err = os.WriteFile(filepath.Join(dir, dest), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	image := "sluicework-worker-boundary-test:" + profile + "-" + strconv.Itoa(os.Getpid())
	if out, err := exec.Command("docker", "build", "--tag", image, dir).CombinedOutput(); err != nil {
		t.Fatalf("build isolation fixture: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "image", "rm", "--force", image).Run() })
	if out, err := exec.Command("docker", "run", "--rm", "--network", "none", image).CombinedOutput(); err != nil {
		t.Fatalf("worker credential isolation: %v\n%s", err, out)
	} else {
		t.Log(string(out))
	}
}

// The shared bake/startup identity checks use real Ubuntu tools in a disposable
// container. No Docker daemon, runner registration or AWS resources inside it.
func TestUbuntuBootstrapDockerIdentityPolicy(t *testing.T) {
	if os.Getenv("SLUICEWORK_TEST_SPOT_BOOTSTRAP") != "1" {
		t.Skip("requires disposable Linux Docker host")
	}
	if runtime.GOOS != "linux" {
		t.Fatal("identity fixture requires Linux")
	}
	dir := t.TempDir()
	for source, dest := range map[string]string{
		"testdata/identity-Dockerfile": "Dockerfile", "testdata/identity-live.py": "identity-live.py",
		"docker/prepare.py": "prepare.py", "../../infrastructure/spot-docker-image/bake.sh": "bake.sh",
	} {
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, dest), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	image := "sluicework-identity-policy-test:" + strconv.Itoa(os.Getpid())
	if out, err := exec.Command("docker", "build", "--tag", image, dir).CombinedOutput(); err != nil {
		t.Fatalf("build identity fixture: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "image", "rm", "--force", image).Run() })
	if out, err := exec.Command("docker", "run", "--rm", "--network", "none", "--hostname", "sluicework-identity-fixture", "--add-host", "sluicework-identity-fixture:127.0.0.1", image).CombinedOutput(); err != nil {
		t.Fatalf("real Ubuntu identity policy: %v\n%s", err, out)
	} else {
		t.Log(string(out))
	}
}

// Install the actual standard bootstrap package commands into a minimal Ubuntu
// fixture, then load Chromium's runtime libraries as an unprivileged user.
func TestUbuntuBootstrapBrowserLibraries(t *testing.T) {
	if os.Getenv("SLUICEWORK_TEST_SPOT_BOOTSTRAP") != "1" {
		t.Skip("requires disposable Linux Docker host")
	}
	if runtime.GOOS != "linux" {
		t.Fatal("browser libraries require native Linux")
	}
	commands := []string{}
	for _, line := range strings.Split(bootstrap, "\n") {
		if strings.HasPrefix(line, "apt-get install ") {
			commands = append(commands, line)
		}
	}
	if len(commands) == 0 {
		t.Fatal("standard startup has no package provisioning")
	}
	dir := t.TempDir()
	dockerfile := "FROM ubuntu:24.04\nENV DEBIAN_FRONTEND=noninteractive\nRUN apt-get update -qq && " + strings.Join(commands, " && ") + " && rm -rf /var/lib/apt/lists/*\nUSER 65534:65534\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	image := "sluicework-browser-libraries-test:" + strconv.Itoa(os.Getpid())
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		_ = exec.CommandContext(cleanup, "docker", "image", "rm", "--force", image).Run()
	})
	if out, err := exec.CommandContext(ctx, "docker", "build", "--tag", image, dir).CombinedOutput(); err != nil {
		t.Fatalf("install actual standard runner packages: %v\n%s", err, out)
	}
	code := `import ctypes,os
assert os.geteuid() != 0
for library in ['libatk-1.0.so.0','libatk-bridge-2.0.so.0','libatspi.so.0','libnss3.so','libnspr4.so','libgbm.so.1','libdrm.so.2','libasound.so.2','libcups.so.2','libdbus-1.so.3','libpango-1.0.so.0','libcairo.so.2','libglib-2.0.so.0','libX11.so.6','libxcb.so.1','libXcomposite.so.1','libXdamage.so.1','libXext.so.6','libXfixes.so.3','libxkbcommon.so.0','libXrandr.so.2']:
 ctypes.CDLL(library)
print('standard-browser-libraries-ready')
`
	out, err := exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", image, "python3", "-B", "-c", code).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "standard-browser-libraries-ready" {
		t.Fatalf("unprivileged browser library loading: %v\n%s", err, out)
	}
}
