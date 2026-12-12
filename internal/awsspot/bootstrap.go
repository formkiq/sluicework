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

var ErrBootstrapSize = errors.New("runner bootstrap exceeds EC2 size limit")

//go:embed bootstrap.sh
var bootstrap string

// Preserve identical user data for native allocations accepted before this
// revision, including uncertain RunInstances outcomes being reconciled.
//
//go:embed bootstrap-legacy.sh
var legacyBootstrap string

//go:embed docker/prepare.py docker/probe.py docker/daemon.sh docker/deny-containers.js docker/worker-launch.c docker/probe.c docker/bootstrap.py docker/listen.py docker/supervise.py docker/lifecycle.py
var dockerAssets embed.FS

//go:embed containers/engine.mjs containers/policy.mjs containers/preflight.mjs containers/deny-containers.js containers/probe.py containers/diagnostics.mjs containers/collect.py containers/ack_delivery.py containers/ack_delivery_legacy.py containers/listen.py
var containerAssets embed.FS

//go:embed job-start.py
var jobStartHook string

//go:embed native-supervise.py
var nativeSupervisor string

// Keep the exact v1 launch payload for already accepted/uncertain allocations.
//
//go:embed native-supervise-v1.py
var nativeSupervisorV1 string

//go:embed native-supervise-v2.py
var nativeSupervisorV2 string

//go:embed native.py
var nativeTrialSupervisor string

//go:embed bootstrap-pr21.sh
var trialNativeBootstrap string

//go:embed native-supervise-worker.py
var nativeWorkerSupervisor string

//go:embed native-legacy-lifecycle.py
var previousNativeLifecycle string

//go:embed native-legacy-ack_delivery.py
var previousNativeAck string

//go:embed docker-legacy-supervise.py
var previousDockerSupervisor string

// Cloud-init accepts gzip user data. The EC2 raw payload limit still applies;
// compression never permits an oversized launch or changes its persisted spec.
func bootstrapUserData(script string) ([]byte, error) {
	data := []byte(script)
	if len(data) <= 16384 {
		return data, nil
	}
	if len(data) > 128*1024 {
		return nil, ErrBootstrapSize
	}
	var compressed bytes.Buffer
	writer, _ := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
	_, _ = writer.Write(data)
	_ = writer.Close()
	if compressed.Len() > 16384 {
		return nil, ErrBootstrapSize
	}
	return compressed.Bytes(), nil
}

func trialNativeRuntimeAssets(delivery bool) (string, error) {
	assets := map[string][]byte{"native.py": []byte(nativeTrialSupervisor)}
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
			if name == "ack_delivery.py" {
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
		NativeAssets           map[string]string `json:"nativeAssets,omitempty"`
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
	if s.NativeLifecycleVersion == spot.NativeScopedLifecycleVersion {
		assets, err := nativeRuntimeAssetsVersion(s.NativeLifecycleVersion, true)
		if err != nil {
			return "", err
		}
		payload.NativeAssets = map[string]string{}
		for name, source := range assets {
			digest := sha256.Sum256([]byte(source))
			payload.NativeAssets[name] = hex.EncodeToString(digest[:])
		}
		digest := sha256.Sum256([]byte(jobStartHook))
		payload.NativeAssets["job-start.py"] = hex.EncodeToString(digest[:])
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
	if e != nil || payload.HookContext == nil && len(b) > 16384 || payload.HookContext != nil && len(b) > 32768 {
		return "", errors.New("cannot encode one-job runner configuration")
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
			if _, err := bootstrapUserData(script); err != nil {
				return "", err
			}
		} else if len(script) > 16384 {
			return "", errors.New("one-job Docker configuration exceeds bootstrap limits")
		}
		return script, nil
	}
	if s.NativeRuntimeVersion == 1 {
		script := strings.ReplaceAll(strings.ReplaceAll(trialNativeBootstrap, "__PRIVATE_CONFIG__", string(b)), "__EXPIRES_EPOCH__", strconv.FormatInt(s.Expires.Unix(), 10))
		script = strings.ReplaceAll(script, "__JOB_START_HOOK__", jobStartHook)
		assets, err := trialNativeRuntimeAssets(s.HookGrant != nil)
		if err != nil {
			return "", err
		}
		script = strings.ReplaceAll(script, "__NATIVE_ASSETS__", assets)
		if _, err := bootstrapUserData(script); err != nil {
			return "", err
		}
		return script, nil
	}
	if s.NativeLifecycleVersion == "" {
		script := strings.ReplaceAll(strings.ReplaceAll(legacyBootstrap, "__PRIVATE_CONFIG__", string(b)), "__EXPIRES_EPOCH__", strconv.FormatInt(s.Expires.Unix(), 10))
		script = strings.ReplaceAll(script, "__JOB_START_HOOK__", jobStartHook)
		if len(script) > 16384 {
			return "", errors.New("one-job runner configuration exceeds bootstrap limits")
		}
		return script, nil
	}
	if s.NativeLifecycleVersion == spot.NativeScopedLifecycleVersion {
		return renderNativeImageBootstrap(s, b)
	}
	script := strings.ReplaceAll(bootstrap, "__EXPIRES_EPOCH__", strconv.FormatInt(s.Expires.Unix(), 10))
	script = strings.Replace(script, "__JOB_START_HOOK__", jobStartHook, 1)
	assets, e := nativeRuntimeAssetsVersion(s.NativeLifecycleVersion, s.HookGrant != nil)
	if e != nil {
		return "", e
	}
	encoded, e := json.Marshal(assets)
	if e != nil {
		return "", e
	}
	script = strings.Replace(script, "__NATIVE_ASSETS__", string(encoded), 1)
	// Insert private data last: names in a valid allocation must not be
	// interpreted as template markers or become executable runtime assets.
	script = strings.Replace(script, "__PRIVATE_CONFIG__", string(b), 1)
	script, e = packNativeBootstrap(script)
	if e != nil {
		return "", e
	}
	if len(script) > 16384 {
		return "", ErrBootstrapSize
	}
	if s.JIT == "" || s.Profile.CPUs < 1 || s.Profile.CPUs > 2 {
		return "", errors.New("one-job runner configuration exceeds bootstrap limits")
	}
	return script, nil
}

// Native stock images receive reviewed assets through private user data; no
// baked Docker image, remote script download or instance identity is needed.
func nativeRuntimeAssets(delivery bool) (map[string]string, error) {
	return nativeRuntimeAssetsVersion(spot.NativeLifecycleVersion, delivery)
}

func nativeRuntimeAssetsVersion(version string, delivery bool) (map[string]string, error) {
	assets := map[string]string{"supervise.py": nativeSupervisor}
	if version == spot.NativeLifecycleV1 {
		assets["supervise.py"] = nativeSupervisorV1
	} else if version == spot.NativeLifecycleV2 {
		assets["supervise.py"] = nativeSupervisorV2
	} else if version == spot.NativeWorkerLifecycleVersion || version == spot.NativeScopedLifecycleVersion || version == spot.LegacyNativeScopedLifecycleVersion {
		assets["supervise.py"] = nativeWorkerSupervisor
	} else if version != spot.NativeLifecycleVersion {
		return nil, errors.New("unreviewed native supervisor revision")
	}
	lifecycle, e := dockerAssets.ReadFile("docker/lifecycle.py")
	if e != nil {
		return nil, e
	}
	if version != spot.NativeWorkerLifecycleVersion && version != spot.NativeScopedLifecycleVersion && version != spot.LegacyNativeScopedLifecycleVersion {
		lifecycle = []byte(previousNativeLifecycle)
	}
	// Native supervision has no privileged launcher sending IPC observations.
	// Keep the shared validator/writer verbatim, without shipping its unused
	// launcher datagram reader in the size-limited native payload.
	drain, e := pythonDefinition(string(lifecycle), "    def drain(")
	if e != nil {
		return nil, e
	}
	assets["lifecycle.py"] = strings.Replace(string(lifecycle), drain, "", 1)
	shared, e := dockerAssets.ReadFile("docker/supervise.py")
	if e != nil {
		return nil, e
	}
	// Ship the existing sealed-outbox flush verbatim. Do not change the baked
	// Docker asset or import its supervisor/collector in VM-local native mode.
	start, end := strings.Index(string(shared), "def flush_diagnostics("), strings.Index(string(shared), "\ndef main(")
	if start < 0 || end <= start {
		return nil, errors.New("shared lifecycle flush contract unavailable")
	}
	assets["flush.py"] = "import time\n" + string(shared[start:end])
	if delivery {
		data, e := containerAssets.ReadFile("containers/ack_delivery.py")
		if e != nil {
			return nil, e
		}
		if version != spot.NativeWorkerLifecycleVersion && version != spot.NativeScopedLifecycleVersion && version != spot.LegacyNativeScopedLifecycleVersion {
			data = []byte(previousNativeAck)
		}
		if version == spot.NativeWorkerLifecycleVersion {
			data, e = containerAssets.ReadFile("containers/ack_delivery_legacy.py")
			if e != nil {
				return nil, e
			}
		}
		// Hook report ingestion is unsupported on the native route. Preserve
		// the complete shared transport/outbox/ACK loop; remove only this unused
		// format validator, rather than weakening it or changing Docker assets.
		report, e := pythonDefinition(string(data), "def report_valid(")
		if e != nil {
			return nil, e
		}
		assets["ack_delivery.py"] = strings.Replace(string(data), report, "def report_valid(_): return False\n\n", 1)
		if version == spot.NativeScopedLifecycleVersion {
			old := "elif context['nativeLifecycleVersion'] != 'native-lifecycle-v5' or context['imageVersion'] != '': return None"
			updated := "elif context['nativeLifecycleVersion'] != 'native-lifecycle-v6' or context['imageVersion'] != '" + spot.NativeScopedImageVersion + "': return None"
			if strings.Count(assets["ack_delivery.py"], old) != 1 {
				return nil, errors.New("native image credential contract unavailable")
			}
			assets["ack_delivery.py"] = strings.Replace(assets["ack_delivery.py"], old, updated, 1)
		}
		collector, e := containerAssets.ReadFile("containers/collect.py")
		if e != nil {
			return nil, e
		}
		// Native runners have no hook files to collect. Retain the exact shared
		// canonicalization, duplicate-key and numeric validators, and disable
		// hook/delivery-report admission. The uploader and lifecycle schema are
		// unchanged, without shipping the Actions collector in EC2 user data.
		minimal := "import json\nimport hashlib\n"
		for _, name := range []string{"unique_fields", "number", "canonical"} {
			definition, e := pythonDefinition(string(collector), "def "+name+"(")
			if e != nil {
				return nil, e
			}
			minimal += definition + "\n"
		}
		assets["collect.py"] = minimal + "\ndef sanitize(_): return None\ndef priority(_): return 2\ndef choice(*_): return False\n"
	}
	return assets, nil
}

func pythonDefinition(source, prefix string) (string, error) {
	lines := strings.Split(source, "\n")
	indent := prefix[:len(prefix)-len(strings.TrimLeft(prefix, " \t"))]
	start := -1
	for index, line := range lines {
		if start < 0 && strings.HasPrefix(line, prefix) {
			start = index
			continue
		}
		if start >= 0 && (strings.HasPrefix(line, indent+"def ") || strings.HasPrefix(line, indent+"class ") || strings.HasPrefix(line, "if __name__")) {
			return strings.Join(lines[start:index], "\n"), nil
		}
	}
	return "", errors.New("shared lifecycle validator unavailable")
}

// cloud-init accepts gzip user data and decompresses it before interpreting the
// shell script. EC2 applies its 16 KiB limit before the API base64 encoding.
// No credential-bearing command argument, environment or download is introduced.
func packNativeBootstrap(script string) (string, error) {
	var compressed bytes.Buffer
	writer, e := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
	if e != nil {
		return "", e
	}
	if _, e = writer.Write([]byte(script)); e != nil {
		return "", e
	}
	if e = writer.Close(); e != nil {
		return "", e
	}
	return compressed.String(), nil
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
		data, err := containerAssets.ReadFile("containers/ack_delivery_legacy.py")
		if err != nil {
			return nil, err
		}
		result["ack_delivery.py"] = data
	}
	if profile.ImageVersion == spot.PreviousDockerImageVersion || profile.ImageVersion == spot.PreviousContainerImageVersion {
		result["lifecycle.py"] = []byte(previousNativeLifecycle)
		result["ack_delivery.py"] = []byte(previousNativeAck)
		result["supervise.py"] = []byte(previousDockerSupervisor)
	}
	return result, nil
}
