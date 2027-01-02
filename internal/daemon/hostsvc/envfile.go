package hostsvc

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/futuretea/tea-hc/internal/daemon"
)

var allowedEnvKeys = map[string]bool{
	"TEA_RELAY_URL":                          true,
	"TEA_RELAY_AUTH_TOKEN":                   true,
	"TEA_HC_NOTIFY_WEBHOOK":                  true,
	"TEA_HC_PREVENT_SLEEP":                   true,
	"TEA_HC_NO_DESKTOP_NOTIFY":               true,
	"TEA_HC_AGY_TRUSTED_WORKTREE_REPOS":      true,
	"TEA_HC_AGY_AUTO_APPROVE_WORKTREE_REPOS": true,
	"HC_SOCKET":                              true,
	"HC_SESSION":                             true,
	"PATH":                                   true,
}

// EnvMeta is the redacted metadata projection of daemon.env (never exposes secrets).
type EnvMeta struct {
	RelayURL      string `json:"relayUrl,omitempty"`
	RelayTokenSet bool   `json:"relayTokenSet"`
	WebhookURL    string `json:"webhookUrl,omitempty"`
	WebhookSet    bool   `json:"webhookSet"`
	PreventSleep  bool   `json:"preventSleep"`
	DesktopNotify bool   `json:"desktopNotify"`
	Path          string `json:"path,omitempty"`
}

// EnvUpdate describes a partial or full configuration update for 0600 daemon.env.
type EnvUpdate struct {
	RelayURL        *string
	RelayAuthToken  *string
	ClearRelayToken bool
	WebhookURL      *string
	PreventSleep    *bool
	DesktopNotify   *bool
	Path            *string
}

// DefaultEnvPath returns $XDG_CONFIG_HOME/tea-hc/daemon.env or ~/.config/tea-hc/daemon.env.
func DefaultEnvPath() string {
	if cfg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); cfg != "" {
		return filepath.Join(cfg, "tea-hc", "daemon.env")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "tea-hc", "daemon.env")
}

// LoadEnvMeta reads daemon.env safely without symlinks and returns redacted metadata.
func LoadEnvMeta(path string) (EnvMeta, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultEnvPath()
	}
	kv, err := readEnvMap(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return EnvMeta{DesktopNotify: true}, nil
		}
		return EnvMeta{}, err
	}
	return EnvMeta{
		RelayURL:      kv["TEA_RELAY_URL"],
		RelayTokenSet: strings.TrimSpace(kv["TEA_RELAY_AUTH_TOKEN"]) != "",
		WebhookURL:    kv["TEA_HC_NOTIFY_WEBHOOK"],
		WebhookSet:    strings.TrimSpace(kv["TEA_HC_NOTIFY_WEBHOOK"]) != "",
		PreventSleep:  kv["TEA_HC_PREVENT_SLEEP"] == "1" || strings.EqualFold(kv["TEA_HC_PREVENT_SLEEP"], "true"),
		DesktopNotify: kv["TEA_HC_NO_DESKTOP_NOTIFY"] != "1" && !strings.EqualFold(kv["TEA_HC_NO_DESKTOP_NOTIFY"], "true"),
		Path:          kv["PATH"],
	}, nil
}

// SaveEnvConfig merges update into existing 0600 daemon.env atomically, preserving
// TEA_RELAY_AUTH_TOKEN when RelayAuthToken is nil and ClearRelayToken is false.
func SaveEnvConfig(path string, update EnvUpdate) (EnvMeta, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultEnvPath()
	}
	kv, err := readEnvMap(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return EnvMeta{}, err
	}
	if kv == nil {
		kv = make(map[string]string)
	}
	if err := applyEnvUpdate(kv, update); err != nil {
		return EnvMeta{}, err
	}
	content := formatEnvFile(kv)
	if err := daemon.AtomicWriteFileNoSymlink(path, []byte(content), 0o600); err != nil {
		return EnvMeta{}, err
	}
	return LoadEnvMeta(path)
}

func applyEnvUpdate(kv map[string]string, u EnvUpdate) error {
	if u.RelayURL != nil {
		v := strings.TrimSpace(*u.RelayURL)
		if v == "" {
			delete(kv, "TEA_RELAY_URL")
		} else {
			if err := validateRelayURL(v); err != nil {
				return err
			}
			kv["TEA_RELAY_URL"] = v
		}
	}
	if u.ClearRelayToken {
		delete(kv, "TEA_RELAY_AUTH_TOKEN")
	} else if u.RelayAuthToken != nil {
		v := strings.TrimSpace(*u.RelayAuthToken)
		if v != "" {
			if err := validateEnvValue("TEA_RELAY_AUTH_TOKEN", v); err != nil {
				return err
			}
			if strings.ContainsAny(v, `"'`+`\`) {
				return errors.New("hostsvc: TEA_RELAY_AUTH_TOKEN cannot contain quotes or backslashes")
			}
			kv["TEA_RELAY_AUTH_TOKEN"] = v
		}
	}
	return applyEnvExtraUpdate(kv, u)
}

func applyBoolEnvFlag(kv map[string]string, key string, val *bool, setWhenTrue bool) {
	if val == nil {
		return
	}
	if *val == setWhenTrue {
		kv[key] = "1"
	} else {
		delete(kv, key)
	}
}

func applyEnvExtraUpdate(kv map[string]string, u EnvUpdate) error {
	if u.WebhookURL != nil {
		v := strings.TrimSpace(*u.WebhookURL)
		if v == "" {
			delete(kv, "TEA_HC_NOTIFY_WEBHOOK")
		} else {
			if err := validateWebhookURL(v); err != nil {
				return err
			}
			kv["TEA_HC_NOTIFY_WEBHOOK"] = v
		}
	}
	applyBoolEnvFlag(kv, "TEA_HC_PREVENT_SLEEP", u.PreventSleep, true)
	applyBoolEnvFlag(kv, "TEA_HC_NO_DESKTOP_NOTIFY", u.DesktopNotify, false)
	if u.Path != nil {
		if v := strings.TrimSpace(*u.Path); v != "" {
			if err := validateEnvValue("PATH", v); err != nil {
				return err
			}
			kv["PATH"] = v
		}
	}
	return nil
}

func validateRelayURL(raw string) error {
	if err := validateEnvValue("TEA_RELAY_URL", raw); err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Host == "" {
		return errors.New("hostsvc: relay URL must be a valid ws:// or wss:// URL")
	}
	return nil
}

func validateWebhookURL(raw string) error {
	if err := validateEnvValue("TEA_HC_NOTIFY_WEBHOOK", raw); err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("hostsvc: webhook URL must be a valid http:// or https:// URL")
	}
	return nil
}

func validateEnvValue(key, val string) error {
	for i := 0; i < len(val); i++ {
		if val[i] < 0x20 || val[i] == 0x7f {
			return fmt.Errorf("hostsvc: %s contains disallowed control characters", key)
		}
	}
	return nil
}

func readEnvMap(path string) (map[string]string, error) {
	raw, err := daemon.ReadFileNoSymlink(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string)
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if !allowedEnvKeys[k] {
			continue
		}
		out[k] = strings.TrimSpace(v)
	}
	return out, sc.Err()
}

func formatEnvFile(kv map[string]string) string {
	order := []string{
		"TEA_RELAY_URL",
		"TEA_RELAY_AUTH_TOKEN",
		"TEA_HC_NOTIFY_WEBHOOK",
		"TEA_HC_PREVENT_SLEEP",
		"TEA_HC_NO_DESKTOP_NOTIFY",
		"TEA_HC_AGY_TRUSTED_WORKTREE_REPOS",
		"TEA_HC_AGY_AUTO_APPROVE_WORKTREE_REPOS",
		"HC_SOCKET",
		"HC_SESSION",
		"PATH",
	}
	var b strings.Builder
	b.WriteString("# tea-hc daemon environment (0600, managed by tea-hc)\n")
	for _, k := range order {
		if v := strings.TrimSpace(kv[k]); v != "" {
			b.WriteString(k)
			b.WriteByte('=')
			b.WriteString(v)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func buildCapturedPATHForHome(home, current string) string {
	var parts []string
	seen := make(map[string]bool)
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		parts = append(parts, p)
	}
	if home != "" {
		add(filepath.Join(home, ".local", "bin"))
	}
	for _, seg := range filepath.SplitList(current) {
		add(seg)
	}
	for _, extra := range discoverUserToolBins(home) {
		add(extra)
	}
	for _, fallback := range []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin"} {
		add(fallback)
	}
	return strings.Join(parts, string(os.PathListSeparator))
}

func discoverUserToolBins(home string) []string {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	var out []string
	if nvmBin := findLatestNVMBin(home); nvmBin != "" {
		out = append(out, nvmBin)
	}
	candidates := []string{
		filepath.Join(home, ".volta", "bin"),
		filepath.Join(home, ".fnm", "aliases", "default", "bin"),
		filepath.Join(home, ".local", "share", "mise", "shims"),
		filepath.Join(home, ".asdf", "shims"),
		filepath.Join(home, ".bun", "bin"),
		filepath.Join(home, "go", "bin"),
		filepath.Join(home, ".cargo", "bin"),
	}
	for _, dir := range candidates {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			out = append(out, dir)
		}
	}
	return out
}

func findLatestNVMBin(home string) string {
	versionsDir := filepath.Join(home, ".nvm", "versions", "node")
	entries, err := os.ReadDir(versionsDir)
	if err != nil || len(entries) == 0 {
		return ""
	}
	var bestDir string
	var bestVer [3]int
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		bin := filepath.Join(versionsDir, e.Name(), "bin")
		if info, serr := os.Stat(bin); serr != nil || !info.IsDir() {
			continue
		}
		ver := parseSimpleSemver(e.Name())
		if bestDir == "" || semverGreater(ver, bestVer) {
			bestDir = bin
			bestVer = ver
		}
	}
	return bestDir
}

func parseSimpleSemver(raw string) [3]int {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		s = s[:idx]
	}
	var out [3]int
	parts := strings.Split(s, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		out[i] = parseLeadingInt(parts[i])
	}
	return out
}

func parseLeadingInt(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			break
		}
		n = n*10 + int(s[i]-'0')
	}
	return n
}

func semverGreater(a, b [3]int) bool {
	for i := range 3 {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}
