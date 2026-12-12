package awsspot

import (
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"sluicework/internal/spot"
)

// This versioned, root-only qualification asset is absent from ordinary bootstraps and
// does not change the frozen native v6 image assets or accepted bootstraps.
//
//go:embed native-qualification-v1.py
var nativeQualificationV1 string

//go:embed native-qualification-v2.py
var nativeQualificationV2 string

func nativeQualificationAsset(version int) (string, string) {
	if version == 1 {
		return "v1.py", nativeQualificationV1
	}
	return "v2.py", nativeQualificationV2
}

func NativeQualificationAssets() map[string]any {
	return map[string]any{"version": spot.NativeQualificationVersion, "assets": map[string]string{"v2.py": nativeQualificationV2}}
}

// NativeImageAssets exports only reviewed public code, never allocation state.
func NativeImageAssets() (map[string]any, error) {
	assets, err := nativeRuntimeAssetsVersion(spot.NativeScopedLifecycleVersion, true)
	if err != nil {
		return nil, err
	}
	assets["job-start.py"] = jobStartHook
	return map[string]any{"version": spot.NativeScopedImageVersion, "assets": assets}, nil
}

func renderNativeImageBootstrap(s spot.LaunchSpec, config []byte) (string, error) {
	// Preserve the native launch/isolation chain and original absolute expiry.
	// Only replace inline immutable assets with checks against the reviewed AMI.
	script := bootstrap
	start := strings.Index(script, "cat > /usr/local/libexec/sluicework-spot-start.py <<'PY'\n")
	end := strings.Index(script, "cat > /usr/local/libexec/sluicework-spot-start.sh <<'SH'\n")
	if start < 0 || end <= start {
		return "", errors.New("native image hook contract unavailable")
	}
	script = script[:start] + script[end:]
	start = strings.Index(script, "python3 - <<'PY'\nfrom pathlib import Path\nassets = __NATIVE_ASSETS__\n")
	if start < 0 {
		return "", errors.New("native image assets contract unavailable")
	}
	end = strings.Index(script[start:], "\nPY\n")
	if end < 0 {
		return "", errors.New("native image assets contract unavailable")
	}
	end += start + len("\nPY\n")
	script = script[:start] + nativeImageVerification + script[end:]
	if s.Job.NativeQualification != nil {
		const command = "exec /usr/bin/python3 /usr/local/libexec/sluicework-native/supervise.py"
		if strings.Count(script, command) != 1 {
			return "", errors.New("native qualification launch contract unavailable")
		}
		name, _ := nativeQualificationAsset(s.Job.NativeQualification.Version)
		target := "/usr/local/libexec/sluicework-native-qualification/" + name
		install := nativeQualificationVerification(s.Job.NativeQualification.Version)
		boundary := "cat > /usr/local/libexec/sluicework-spot-run <<'SH'\n"
		if strings.Count(script, boundary) != 1 {
			return "", errors.New("native qualification install contract unavailable")
		}
		script = strings.Replace(script, boundary, install+boundary, 1)
		script = strings.Replace(script, command, "/usr/bin/env -i PATH=/usr/bin:/bin /usr/bin/python3 "+target+" </dev/null >/dev/null 2>&1 &\n"+command, 1)
	}
	script = strings.ReplaceAll(script, "__EXPIRES_EPOCH__", strconv.FormatInt(s.Expires.Unix(), 10))
	script = strings.Replace(script, "__PRIVATE_CONFIG__", string(config), 1)
	packed, err := packNativeBootstrap(script)
	if err != nil {
		return "", err
	}
	if len(packed) > 16384 {
		return "", ErrBootstrapSize
	}
	return packed, nil
}

func nativeQualificationVerification(version int) string {
	name, source := nativeQualificationAsset(version)
	return fmt.Sprintf(`python3 - <<'PY'
import hashlib,stat
from pathlib import Path
p=Path('%s'); d=p.parent.lstat(); m=p.lstat()
if not stat.S_ISDIR(d.st_mode) or d.st_uid or stat.S_IMODE(d.st_mode)!=0o700 or not stat.S_ISREG(m.st_mode) or m.st_uid or m.st_nlink!=1 or stat.S_IMODE(m.st_mode)!=0o500 or hashlib.sha256(p.read_bytes()).hexdigest()!='%x':raise SystemExit('Native qualification asset differs from reviewed version')
PY
`, "/usr/local/libexec/sluicework-native-qualification/"+name, sha256.Sum256([]byte(source)))
}

const nativeImageVerification = `python3 - <<'PY'
import hashlib,json,os,stat
from pathlib import Path
config=json.loads(Path('/run/sluicework-spot/config.json').read_text())
root=Path('/usr/local/libexec/sluicework-native')
meta=root.lstat()
if not stat.S_ISDIR(meta.st_mode) or meta.st_uid or stat.S_IMODE(meta.st_mode)!=0o700:raise SystemExit('Native runtime directory differs from reviewed image')
expected={'supervise.py','lifecycle.py','flush.py','collect.py','ack_delivery.py','job-start.py'}
if set(config['nativeAssets'])!=expected:raise SystemExit('Native runtime manifest differs from allocation')
for name,digest in config['nativeAssets'].items():
 p=Path('/usr/local/libexec/sluicework-spot-start.py') if name=='job-start.py' else root/name
 m=p.lstat()
 if not stat.S_ISREG(m.st_mode) or m.st_uid or m.st_nlink!=1 or stat.S_IMODE(m.st_mode)!=(0o555 if name=='job-start.py' else 0o500) or hashlib.sha256(p.read_bytes()).hexdigest()!=digest:raise SystemExit('Native runtime asset differs from reviewed image')
PY
`
