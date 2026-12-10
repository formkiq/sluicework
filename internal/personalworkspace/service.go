package personalworkspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func (w *Workspace) InstallService(binary, codex string) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", errors.New("this login-service installer currently supports macOS")
	}
	var err error
	binary, err = filepath.Abs(binary)
	if err != nil {
		return "", err
	}
	codex, err = exec.LookPath(codex)
	if err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256([]byte(w.Dir))
	label := "com.sluicework.personal-workspace." + hex.EncodeToString(hash[:8])
	escape := func(s string) string { var b bytes.Buffer; _ = xml.EscapeText(&b, []byte(s)); return b.String() }
	for _, s := range []string{binary, codex, w.Dir} {
		if strings.ContainsAny(s, "\r\n\x00") {
			return "", errors.New("invalid service path")
		}
	}
	text := xml.Header + `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict>
<key>Label</key><string>` + label + `</string><key>ProgramArguments</key><array><string>` + escape(binary) + `</string><string>personal-agent</string><string>workspace</string><string>tick</string><string>--dir</string><string>` + escape(w.Dir) + `</string><string>--codex</string><string>` + escape(codex) + `</string></array>
<key>RunAtLoad</key><true/><key>StartInterval</key><integer>60</integer><key>ProcessType</key><string>Background</string><key>Umask</key><integer>63</integer>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>` + escape(filepath.Dir(codex)) + `:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
<key>StandardOutPath</key><string>` + escape(filepath.Join(w.Dir, "scheduler.log")) + `</string><key>StandardErrorPath</key><string>` + escape(filepath.Join(w.Dir, "scheduler.log")) + `</string></dict></plist>`
	path := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	if prior, err := privateRead(path, 16384); err == nil {
		if string(prior) != text {
			return "", errors.New("existing service differs; review it before replacing")
		}
	} else if !os.IsNotExist(err) {
		return "", err
	} else if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		return "", err
	}
	log, err := os.OpenFile(filepath.Join(w.Dir, "scheduler.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY|unixNoFollow, 0600)
	if err != nil {
		return "", err
	}
	log.Close()
	domain := fmt.Sprintf("gui/%d", w.UID)
	if exec.Command("launchctl", "print", domain+"/"+label).Run() == nil {
		return path, nil
	}
	if exec.Command("launchctl", "bootstrap", domain, path).Run() != nil {
		return path, errors.New("service prepared; start it from your graphical Mac login")
	}
	return path, nil
}
