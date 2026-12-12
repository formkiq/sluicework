package awsspot

import (
	"errors"
	"strconv"
	"strings"

	"sluicework/internal/spot"
)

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
