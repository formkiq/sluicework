package awsspot

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sluicework/internal/spot"
	"strconv"
	"strings"
)

//go:embed bootstrap.sh
var bootstrap string

//go:embed docker/prepare.py docker/probe.py docker/daemon.sh docker/deny-containers.js docker/worker-launch.c docker/probe.c docker/bootstrap.py docker/listen.py docker/supervise.py docker/lifecycle.py
var dockerAssets embed.FS

//go:embed containers/engine.mjs containers/policy.mjs containers/preflight.mjs containers/deny-containers.js containers/probe.py containers/diagnostics.mjs containers/collect.py containers/ack_delivery.py containers/listen.py
var containerAssets embed.FS

//go:embed job-start.py
var jobStartHook string

func RenderBootstrap(s spot.LaunchSpec) (string, error) {
	if e := s.Validate(); e != nil {
		return "", e
	}
	payload := struct {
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
		if len(script) > 16384 {
			return "", errors.New("one-job Docker configuration exceeds bootstrap limits")
		}
		return script, nil
	}
	script := strings.ReplaceAll(strings.ReplaceAll(bootstrap, "__PRIVATE_CONFIG__", string(b)), "__EXPIRES_EPOCH__", strconv.FormatInt(s.Expires.Unix(), 10))
	script = strings.ReplaceAll(script, "__JOB_START_HOOK__", jobStartHook)
	if len(script) > 16384 || s.JIT == "" || s.Profile.CPUs < 1 || s.Profile.CPUs > 2 {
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
	return result, nil
}
