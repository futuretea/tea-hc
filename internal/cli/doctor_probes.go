package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

const (
	doctorHealthzTimeout = 5 * time.Second
	doctorHCTimeout      = 3 * time.Second
	maxHealthzBodyBytes  = 8 * 1024
)

func inspectLocalDaemonState(statePath string) (daemon.State, doctorCheck) {
	info, err := os.Lstat(statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return daemon.State{}, doctorCheck{
				Name:   "daemon_state",
				Status: "info",
				Detail: "not initialized yet (" + statePath + ")",
				Hint:   "Start 'tea-hc daemon --relay wss://...' to initialize daemon.json.",
			}
		}
		return daemon.State{}, doctorCheck{Name: "daemon_state", Status: "fail", Detail: err.Error()}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return daemon.State{}, doctorCheck{
			Name:   "daemon_state",
			Status: "fail",
			Detail: "daemon.json is a symlink (refused)",
			Hint:   "Replace symlink with a regular 0600 file.",
		}
	}
	st, err := daemon.LoadState(statePath)
	if err != nil {
		return daemon.State{}, doctorCheck{Name: "daemon_state", Status: "fail", Detail: err.Error()}
	}
	perm := info.Mode().Perm()
	detail := fmt.Sprintf("hostId=%s mode=%04o relay=%s", st.HostID, perm, sanitizeEndpoint(st.RelayURL))
	if perm != 0o600 {
		return st, doctorCheck{
			Name:   "daemon_state",
			Status: "warn",
			Detail: detail,
			Hint:   "Run 'chmod 0600 " + statePath + "' to tighten secret permissions.",
		}
	}
	return st, doctorCheck{Name: "daemon_state", Status: "pass", Detail: detail}
}

func probeLocalHC(ctx context.Context, sockPath string) doctorCheck {
	hctx, cancel := context.WithTimeout(ctx, doctorHCTimeout)
	defer cancel()
	start := time.Now()
	client := hcclient.New(sockPath)
	if st, err := client.ServerStatus(hctx); err == nil && st.Version != "" {
		detail := fmt.Sprintf("connected (%s, hc=%s live=%d finished=%d holders=%d)", sockPath, st.Version, st.Live, st.Finished, len(st.Holders))
		if st.KeepsRunningAfterLogout != nil && !*st.KeepsRunningAfterLogout {
			hint := "herdr-core may stop after logout; enable user linger if running headless"
			if st.LogoutLingerUser != nil && strings.TrimSpace(*st.LogoutLingerUser) != "" {
				hint = fmt.Sprintf("run: sudo loginctl enable-linger %s", strings.TrimSpace(*st.LogoutLingerUser))
			}
			return doctorCheck{Name: "herdr_socket", Status: "warn", Detail: detail, Hint: hint, RTTMs: time.Since(start).Milliseconds()}
		}
		return doctorCheck{Name: "herdr_socket", Status: "pass", Detail: detail, RTTMs: time.Since(start).Milliseconds()}
	}
	terms, err := client.ListTerminals(hctx)
	if err != nil {
		hint := "Start herdr-core (e.g. run 'hc ls') or pass --hc-sock."
		if _, lerr := exec.LookPath("hc"); lerr != nil {
			hint = "Install herdr-core ('hc') and ensure 'hc' is in PATH, then run 'hc ls' to start herdr-core."
		}
		return doctorCheck{
			Name:   "herdr_socket",
			Status: "fail",
			Detail: fmt.Sprintf("unreachable (%s): %v", sockPath, err),
			Hint:   hint,
		}
	}
	return doctorCheck{
		Name:   "herdr_socket",
		Status: "pass",
		Detail: fmt.Sprintf("connected (%s, terminals=%d)", sockPath, len(terms)),
		RTTMs:  time.Since(start).Milliseconds(),
	}
}

func probeLocalDaemonLoopback(ctx context.Context, g globalOpts, prof hostclient.HostProfile) doctorCheck {
	dctx, cancel := context.WithTimeout(ctx, doctorHCTimeout)
	defer cancel()
	client, st, err := hostclient.DialOneShot(dctx, prof, hostclient.ClientOptions{})
	if err != nil {
		return doctorCheck{
			Name:   "local_daemon",
			Status: "warn",
			Detail: "not currently listening on recorded loopback URL",
			Hint:   "Start 'tea-hc daemon' if you expect this machine to accept remote connections.",
		}
	}
	defer client.Close()
	rctx, rcancel := rpcContext(ctx, g, doctorHCTimeout)
	defer rcancel()
	raw, err := client.Request(rctx, "host.info", nil)
	if err != nil {
		return doctorCheck{
			Name:   "local_daemon",
			Status: "fail",
			Detail: scrubSecrets(err.Error(), collectProfileSecrets(prof)),
		}
	}
	var info proto.HostInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return doctorCheck{Name: "local_daemon", Status: "fail", Detail: "invalid host.info JSON"}
	}
	return doctorCheck{
		Name:   "local_daemon",
		Status: "pass",
		Detail: fmt.Sprintf("running hc=%v terminals=%d tea=%d", info.HCConnected, info.TerminalCount, info.TeaCount),
		RTTMs:  st.RTTMs,
	}
}

func probeE2EHostInfo(ctx context.Context, g globalOpts, prof hostclient.HostProfile, secrets []string) ([]doctorCheck, int) {
	dialTimeout := defaultConnectTimeout
	if g.Timeout > 0 && g.Timeout < dialTimeout {
		dialTimeout = g.Timeout
	}
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()

	client, st, err := hostclient.DialOneShot(dctx, prof, hostclient.ClientOptions{})
	if err != nil {
		return []doctorCheck{classifyConnectDoctorErr(err, secrets)}, classifyConnectExit(err)
	}
	defer client.Close()

	rctx, rcancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer rcancel()
	raw, err := client.Request(rctx, "host.info", nil)
	if err != nil {
		return []doctorCheck{{
			Name:   "e2e_connect",
			Status: "fail",
			Detail: scrubSecrets(err.Error(), secrets),
		}}, ExitError
	}
	var info proto.HostInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return []doctorCheck{{Name: "e2e_connect", Status: "fail", Detail: "invalid host.info JSON"}}, ExitError
	}
	return buildRemoteHostInfoChecks(info, st), ExitOK
}

func buildRemoteHostInfoChecks(info proto.HostInfo, st hostclient.Status) []doctorCheck {
	checks := []doctorCheck{{
		Name:   "e2e_connect",
		Status: "pass",
		Detail: fmt.Sprintf("host=%s transport=%s role=%s terminals=%d tea=%d", info.Hostname, st.Transport, firstNonEmpty(info.Role, "admin"), info.TerminalCount, info.TeaCount),
		RTTMs:  st.RTTMs,
	}}
	if len(info.Capabilities) > 0 {
		checks = append(checks, doctorCheck{
			Name:   "permissions",
			Status: "info",
			Detail: fmt.Sprintf("caps=%s roots=%s", strings.Join(info.Capabilities, ","), formatTokenRoots(info.AllowedRoots)),
		})
	}
	if names := availableAgentNames(info.AvailableAgents); len(names) > 0 {
		checks = append(checks, doctorCheck{
			Name:   "remote_agents",
			Status: "info",
			Detail: "available=" + strings.Join(names, ","),
		})
	}
	if info.HCConnected {
		hcDetail := "herdr-core connected on remote host"
		if info.HCVersion != "" {
			hcDetail = fmt.Sprintf("herdr-core %s connected (live=%d finished=%d)", info.HCVersion, info.TerminalCount, info.FinishedCount)
		}
		checks = append(checks, doctorCheck{Name: "remote_hc", Status: "pass", Detail: hcDetail})
	} else {
		checks = append(checks, doctorCheck{
			Name:   "remote_hc",
			Status: "fail",
			Detail: "herdr-core not connected on remote host",
			Hint:   "Start herdr-core (run 'hc ls') on the target machine.",
		})
	}
	return checks
}

func classifyConnectDoctorErr(err error, secrets []string) doctorCheck {
	if errors.Is(err, e2e.ErrAuthFailed) || errors.Is(err, e2e.ErrProtocol) {
		return doctorCheck{
			Name:   "e2e_connect",
			Status: "fail",
			Detail: "authentication failed (pairing code rejected or rotated)",
			Hint:   "Refresh TEA_HC_PAIR_URI from 'tea-hc pair' on the target machine.",
		}
	}
	if errors.Is(err, hostclient.ErrHostOffline) {
		return doctorCheck{
			Name:   "e2e_connect",
			Status: "fail",
			Detail: "host offline on relay (close 4004)",
			Hint:   "Verify 'tea-hc daemon --relay ...' is running on the target machine.",
		}
	}
	return doctorCheck{
		Name:   "e2e_connect",
		Status: "fail",
		Detail: scrubSecrets(err.Error(), secrets),
		Hint:   "Check outbound wss://443 reachability to tea-relay.",
	}
}

func classifyConnectExit(err error) int {
	if errors.Is(err, e2e.ErrAuthFailed) || errors.Is(err, e2e.ErrProtocol) {
		return ExitAuth
	}
	return ExitError
}

func relayHealthzURL(rawRelay string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawRelay))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid relay URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "wss", "https":
		u.Scheme = "https"
	case "ws", "http":
		u.Scheme = "http"
	default:
		return "", fmt.Errorf("unsupported relay scheme %q", u.Scheme)
	}
	u.User = nil
	u.Path = "/healthz"
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func probeRelayHealthz(ctx context.Context, rawRelay string, secrets []string) doctorCheck {
	targetURL, err := relayHealthzURL(rawRelay)
	if err != nil {
		return doctorCheck{Name: "relay_healthz", Status: "fail", Detail: err.Error()}
	}
	hctx, cancel := context.WithTimeout(ctx, doctorHealthzTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(hctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return doctorCheck{Name: "relay_healthz", Status: "fail", Detail: err.Error()}
	}
	client := &http.Client{
		Timeout: doctorHealthzTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return doctorCheck{
			Name:   "relay_healthz",
			Status: "fail",
			Detail: scrubSecrets(err.Error(), secrets),
			Hint:   "Verify outbound HTTPS/WSS access to " + sanitizeEndpoint(targetURL) + ".",
		}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxHealthzBodyBytes))
	var parsed struct {
		OK      bool `json:"ok"`
		Rooms   int  `json:"rooms"`
		Clients int  `json:"clients"`
	}
	decodeErr := json.Unmarshal(body, &parsed)
	if resp.StatusCode != http.StatusOK || decodeErr != nil || !parsed.OK {
		detail := fmt.Sprintf("%s returned HTTP %d", targetURL, resp.StatusCode)
		if resp.StatusCode == http.StatusOK {
			detail = fmt.Sprintf("%s returned HTTP 200 with invalid or not-ok healthz JSON", targetURL)
		}
		return doctorCheck{
			Name:   "relay_healthz",
			Status: "fail",
			Detail: detail,
			Hint:   "Check tea-relay process and reverse proxy TLS configuration.",
			RTTMs:  time.Since(start).Milliseconds(),
		}
	}
	return doctorCheck{
		Name:   "relay_healthz",
		Status: "pass",
		Detail: fmt.Sprintf("%s ok (rooms=%d clients=%d)", targetURL, parsed.Rooms, parsed.Clients),
		RTTMs:  time.Since(start).Milliseconds(),
	}
}

func inspectOptionalTeaBinary() doctorCheck {
	path, err := exec.LookPath("tea")
	if err != nil {
		return doctorCheck{
			Name:   "tea_binary",
			Status: "info",
			Detail: "not found in PATH (optional; herdr-only mode works without tea)",
		}
	}
	return doctorCheck{
		Name:   "tea_binary",
		Status: "pass",
		Detail: path,
	}
}
