package awsspot

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sluicework/internal/spot"
	"sort"
	"strconv"
	"strings"
)

//go:embed bootstrap.sh
var bootstrap string

// Preserve the exact startup bytes of already-reserved legacy native launches.
//
//go:embed bootstrap-legacy.sh
var legacyBootstrap string

//go:embed docker/prepare.py docker/probe.py docker/daemon.sh docker/deny-containers.js docker/worker-launch.c docker/probe.c docker/bootstrap.py docker/listen.py docker/supervise.py docker/lifecycle.py
var dockerAssets embed.FS

//go:embed containers/engine.mjs containers/policy.mjs containers/preflight.mjs containers/deny-containers.js containers/probe.py containers/diagnostics.mjs containers/collect.py containers/ack_delivery.py containers/ack_delivery_legacy.py containers/listen.py
var containerAssets embed.FS

//go:embed job-start.py
var jobStartHook string

//go:embed native.py
var nativeSupervisor string

// Cloud-init accepts gzip user data. The EC2 raw payload limit still applies;
// compression never permits an oversized launch or changes its persisted spec.
func bootstrapUserData(script string) ([]byte, error) {
	data := []byte(script)
	if len(data) <= 16384 {
		return data, nil
	}
	if len(data) > 128*1024 {
		return nil, errors.New("runner bootstrap exceeds limits")
	}
	var compressed bytes.Buffer
	writer, _ := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
	_, _ = writer.Write(data)
	_ = writer.Close()
	if compressed.Len() > 16384 {
		return nil, errors.New("runner bootstrap exceeds EC2 limits")
	}
	return compressed.Bytes(), nil
}

func nativeRuntimeAssets(delivery bool, version int) (string, error) {
	assets := map[string][]byte{"native.py": []byte(nativeSupervisor)}
	for _, name := range []string{"lifecycle.py"} {
		data, err := dockerAssets.ReadFile("docker/" + name)
		if err != nil {
			return "", err
		}
		assets[name] = data
	}
	if delivery {
		for _, name := range []string{"collect.py", "ack_delivery.py"} {
			source := name
			if name == "ack_delivery.py" && version < 2 {
				source = "ack_delivery_legacy.py"
			}
			data, err := containerAssets.ReadFile("containers/" + source)
			if err != nil {
				return "", err
			}
			assets[name] = data
		}
		data, err := dockerAssets.ReadFile("docker/supervise.py")
		if err != nil {
			return "", err
		}
		assets["supervise.py"] = data
	}
	result := "install -d -m 0755 /usr/local/libexec/sluicework-native\n"
	keys := make([]string, 0, len(assets))
	for name := range assets {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	for _, name := range keys {
		result += "cat > /usr/local/libexec/sluicework-native/" + name + " <<'SW_RUNTIME_ASSET'\n" + string(assets[name]) + "\nSW_RUNTIME_ASSET\nchmod 0555 /usr/local/libexec/sluicework-native/" + name + "\n"
	}
	return result, nil
}

func RenderBootstrap(s spot.LaunchSpec) (string, error) {
	if e := s.Validate(); e != nil {
		return "", e
	}
	payload := struct {
		HookContext            map[string]any    `json:"hookContext,omitempty"`
		HookGrant              *spot.HookGrant   `json:"hookGrant,omitempty"`
		HookDiagnosticsConsole bool              `json:"hookDiagnosticsConsole,omitempty"`
		Capability             string            `json:"capability,omitempty"`
		ImageVersion           string            `json:"imageVersion,omitempty"`
		DockerAssets           map[string]string `json:"dockerAssets,omitempty"`
		Platform               string            `json:"platform"`
		Job                    spot.Job          `json:"job"`
		Label                  string            `json:"label"`
		Package                spot.Package      `json:"package"`
		JIT                    string            `json:"jit"`
		CPUs                   int               `json:"cpus"`
		Expires                int64             `json:"expires"`
	}{HookGrant: s.HookGrant, HookDiagnosticsConsole: s.HookDiagnosticsConsole, Capability: s.Profile.Capability, ImageVersion: s.ImageVersion, Platform: s.Job.ExecutionPlatform(), Job: s.Job, Label: s.Label, Package: s.Package, JIT: s.JIT, CPUs: s.Profile.CPUs, Expires: s.Expires.Unix()}
	if s.HookDelivery != nil && s.HookDelivery.CredentialMode == spot.ScopedSessionDelivery {
		payload.HookContext = spot.HookContext(s)
	}
	if s.Profile.Capability != "" {
		assets, err := runtimeAssets(s.Profile)
		if err != nil {
			return "", err
		}
		payload.DockerAssets = map[string]string{}
		for name, data := range assets {
			digest := sha256.Sum256(data)
			payload.DockerAssets[name] = hex.EncodeToString(digest[:])
		}
		digest := sha256.Sum256([]byte(jobStartHook))
		payload.DockerAssets["job-start.py"] = hex.EncodeToString(digest[:])
	}
	b, e := json.Marshal(payload)
	if e != nil {
		return "", errors.New("cannot encode one-job runner configuration")
	}
	if payload.HookContext != nil && len(b) > 32768 {
		return "", errors.New("private lifecycle configuration exceeds limits")
	}
	if s.Profile.Capability == spot.DockerCapability {
		// Docker runtime code is shipped in the reviewed AMI, keeping even the
		// largest allowed JIT grant within EC2's 16 KiB user-data limit.
		// The positive-lifetime guard uses the same ERR poweroff trap as other
		// bootstrap failures; no listener starts on an already-expired VM.
		script := "#!/bin/bash\nset -Eeuo pipefail\ntrap 'systemctl poweroff --no-block' ERR\numask 077\ninstall -d -m 0700 /run/sluicework-spot\ncat > /run/sluicework-spot/config.json <<'SW'\n" + string(b) + "\nSW\n" + `
remaining=$((` + strconv.FormatInt(s.Expires.Unix(), 10) + ` - $(date +%s)))
[ "$remaining" -gt 0 ]
shutdown -h +$(((remaining + 59) / 60)) >/dev/null 2>&1
python3 - <<'PY'
import hashlib as h,json as j,pathlib as p,stat as s,runpy
c=j.load(open('/run/sluicework-spot/config.json'));f=p.Path('/usr/local/libexec/sluicework-docker/bootstrap.py');m=f.lstat()
if not s.S_ISREG(m.st_mode) or m.st_uid or m.st_mode&0o022 or h.sha256(f.read_bytes()).hexdigest()!=c['dockerAssets']['bootstrap.py']:raise SystemExit(1)
runpy.run_path(str(f),run_name='__main__')
PY
`
		if payload.HookContext != nil {
			// Full-lifetime grants carry an immutable context. Cloud-init's
			// existing gzip path keeps the maximum private payload bounded
			// without changing any legacy idempotent launch bytes.
			if _, err := bootstrapUserData(script); err != nil {
				return "", err
			}
		} else if len(script) > 16384 {
			return "", errors.New("one-job Docker configuration exceeds bootstrap limits")
		}
		return script, nil
	}
	template := bootstrap
	if s.NativeRuntimeVersion == 0 {
		template = legacyBootstrap
	}
	script := strings.ReplaceAll(strings.ReplaceAll(template, "__PRIVATE_CONFIG__", string(b)), "__EXPIRES_EPOCH__", strconv.FormatInt(s.Expires.Unix(), 10))
	script = strings.ReplaceAll(script, "__JOB_START_HOOK__", jobStartHook)
	assets, err := nativeRuntimeAssets(s.HookGrant != nil, s.NativeRuntimeVersion)
	if err != nil {
		return "", err
	}
	script = strings.ReplaceAll(script, "__NATIVE_ASSETS__", assets)
	if _, err = bootstrapUserData(script); err != nil || s.JIT == "" || s.Profile.CPUs < 1 || s.Profile.CPUs > 2 {
		return "", errors.New("one-job runner configuration exceeds bootstrap limits")
	}
	return script, nil
}

// runtimeAssets returns the exact reviewed image assets for each Docker profile.
func runtimeAssets(profile spot.Profile) (map[string][]byte, error) {
	result := map[string][]byte{}
	for _, name := range []string{"prepare.py", "probe.py", "daemon.sh", "deny-containers.js", "worker-launch.c", "probe.c", "bootstrap.py", "listen.py", "supervise.py", "lifecycle.py"} {
		data, err := dockerAssets.ReadFile("docker/" + name)
		if err != nil {
			return nil, err
		}
		result[name] = data
	}
	// Shared private delivery is available to both Docker profiles. Hook records
	// remain Actions-only; shell workers export only the root lifecycle schema.
	for _, name := range []string{"collect.py", "ack_delivery.py"} {
		data, err := containerAssets.ReadFile("containers/" + name)
		if err != nil {
			return nil, err
		}
		result[name] = data
	}
	if profile.ID == spot.ContainerProfile {
		result["shell-probe.py"] = result["probe.py"]
		result["worker-launch.c"] = []byte(strings.ReplaceAll(string(result["worker-launch.c"]), `"x64-docker"`, `"x64-actions-containers"`))
		for _, name := range []string{"engine.mjs", "policy.mjs", "deny-containers.js", "preflight.mjs", "probe.py", "diagnostics.mjs", "collect.py", "ack_delivery.py", "listen.py"} {
			data, err := containerAssets.ReadFile("containers/" + name)
			if err != nil {
				return nil, err
			}
			result[name] = data
		}
	}
	if profile.ImageVersion == spot.LegacyDockerImageVersion || profile.ImageVersion == spot.LegacyContainerImageVersion {
		legacy, err := containerAssets.ReadFile("containers/ack_delivery_legacy.py")
		if err != nil {
			return nil, err
		}
		result["ack_delivery.py"] = legacy
	}
	return result, nil
}
