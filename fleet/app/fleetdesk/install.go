//go:build unix

package fleetdesk

import (
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	unitName = "fleetdesk-host.service"
	agentID  = "io.github.mellob1989.fleetdesk-host"
)

// installHost has the user's own service manager keep the host running:
// systemd on Linux, launchd on macOS. Nothing in it needs root.
func installHost(ctx context.Context, port int, noRule bool, out io.Writer) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil && runtime.GOOS == "linux" {
		exe = p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	argv := []string{exe, "host", "--port", strconv.Itoa(port)}
	if noRule {
		argv = append(argv, "--no-owner-rule")
	}
	path := cmp.Or(os.Getenv("PATH"), "/usr/local/bin:/usr/bin:/bin")
	lang := cmp.Or(os.Getenv("LANG"), "C.UTF-8")
	var file, text string
	var steps [][]string
	switch runtime.GOOS {
	case "linux":
		file = filepath.Join(home, ".config", "systemd", "user", unitName)
		text = systemdUnit(argv, path, lang)
		steps = [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", unitName}, {"systemctl", "--user", "restart", unitName}}
	case "darwin":
		file = filepath.Join(home, "Library", "LaunchAgents", agentID+".plist")
		text = launchAgent(argv, path, cmp.Or(os.Getenv("LANG"), "en_US.UTF-8"), filepath.Join(home, "Library", "Logs", "fleetdesk-host.log"))
		domain := "gui/" + strconv.Itoa(os.Getuid())
		_ = exec.CommandContext(ctx, "launchctl", "bootout", domain+"/"+agentID).Run() // one of before; there may be none
		steps = [][]string{{"launchctl", "bootstrap", domain, file}}
	default:
		return errors.New("host install knows Linux and macOS: run fleetdesk host by your own service manager")
	}
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte(text), 0o644)); err != nil {
		return err
	}
	for _, s := range steps {
		if b, err := exec.CommandContext(ctx, s[0], s[1:]...).CombinedOutput(); err != nil {
			return fmt.Errorf("%s is written, but %s failed: %v: %s", file, strings.Join(s, " "), err, bytes.TrimSpace(b))
		}
	}
	fmt.Fprintf(out, "fleetdesk host runs, and will after a restart: %s\n", file)
	if runtime.GOOS == "linux" {
		fmt.Fprintln(out, "to keep it running while you are logged out: loginctl enable-linger")
	}
	return nil
}

// systemdWord is s as one word of a unit's Environment, or as the program of
// its ExecStart: neither may hold a variable, so a $ is itself there.
func systemdWord(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "\n", `\n`).Replace(s) + `"`
}

func systemdUnit(argv []string, path, lang string) string {
	words := make([]string, len(argv))
	for i, a := range argv {
		words[i] = systemdWord(a)
		if i > 0 { // an argument may
			words[i] = strings.ReplaceAll(words[i], "$", "$$")
		}
	}
	env := func(k, v string) string { return "Environment=" + systemdWord(k+"="+v) }
	return `[Unit]
Description=fleetdesk: this machine's Claude Code sessions
After=network-online.target

[Service]
ExecStart=` + strings.Join(words, " ") + `
` + env("PATH", path) + `
` + env("LANG", lang) + `
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`
}

func launchAgent(argv []string, path, lang, logFile string) string {
	x := func(s string) string {
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	var args strings.Builder
	for _, a := range argv {
		args.WriteString("\t\t<string>" + x(a) + "</string>\n")
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>` + agentID + `</string>
	<key>ProgramArguments</key>
	<array>
` + args.String() + `	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key><string>` + x(path) + `</string>
		<key>LANG</key><string>` + x(lang) + `</string>
	</dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
	<key>AbandonProcessGroup</key><true/>
	<key>StandardErrorPath</key><string>` + x(logFile) + `</string>
</dict>
</plist>
`
}
