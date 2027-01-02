//go:build !headless

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/cli"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/audit"
	"github.com/futuretea/tea-hc/internal/daemon/hostsvc"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

// LocalHostServiceSnapshot combines OS service state and live daemon stats for the Desktop UI.
type LocalHostServiceSnapshot struct {
	Service  hostsvc.ServiceStatus `json:"service"`
	HostInfo *proto.HostInfo       `json:"hostInfo,omitempty"`
}

// ConfigureLocalHostInput carries non-echoed configuration changes from the Desktop UI.
type ConfigureLocalHostInput struct {
	RelayURL        string `json:"relayUrl"`
	RelayAuthToken  string `json:"relayAuthToken,omitempty"`
	ClearRelayToken bool   `json:"clearRelayToken,omitempty"`
	WebhookURL      string `json:"webhookUrl"`
	PreventSleep    bool   `json:"preventSleep"`
	DesktopNotify   bool   `json:"desktopNotify"`
}

// CreateAgentTokenRequest carries scoped token parameters plus an optional prompt host alias.
type CreateAgentTokenRequest struct {
	proto.TokenCreateParams
	HostAlias string `json:"hostAlias,omitempty"`
}

// CreateAgentTokenCopyResult reports token creation and clipboard status without exposing any secret to WebView.
type CreateAgentTokenCopyResult struct {
	Token   proto.TokenSummary `json:"token"`
	Copied  bool               `json:"copied"`
	Offline bool               `json:"offline,omitempty"`
	Message string             `json:"message"`
}

// GetLocalHostService returns the current host machine's background daemon state and live stats.
func (a *DesktopAPI) GetLocalHostService(ctx context.Context) (LocalHostServiceSnapshot, error) {
	st, err := hostsvc.Status(a.daemonEnvPath, a.daemonStatePath)
	if err != nil {
		return LocalHostServiceSnapshot{}, err
	}
	qctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	info := a.queryLocalDesktopHostInfo(qctx)
	return LocalHostServiceSnapshot{Service: st, HostInfo: info}, nil
}

func (a *DesktopAPI) queryLocalDesktopHostInfo(ctx context.Context) *proto.HostInfo {
	a.mu.RLock()
	c := a.clients["local"]
	a.mu.RUnlock()
	if c != nil {
		if raw, err := c.Request(ctx, "host.info", nil); err == nil {
			var info proto.HostInfo
			if json.Unmarshal(raw, &info) == nil {
				return &info
			}
		}
	}
	return queryLocalHostInfo(ctx, a.daemonStatePath)
}

func (a *DesktopAPI) currentLocalStateURL() string {
	if st, err := daemon.LoadState(a.daemonStatePath); err == nil {
		return st.LocalURL
	}
	return ""
}

func (a *DesktopAPI) waitForLocalDaemonReady(ctx context.Context, prevURL string, expectNewPort bool) {
	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return
		}
		curURL := a.currentLocalStateURL()
		if curURL != "" && (!expectNewPort || prevURL == "" || curURL != prevURL) {
			pctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			info := queryLocalHostInfo(pctx, a.daemonStatePath)
			cancel()
			if info != nil {
				return
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// ConfigureLocalHostService saves 0600 daemon.env, installs/restarts the OS service, and reloads the local client.
func (a *DesktopAPI) ConfigureLocalHostService(ctx context.Context, in ConfigureLocalHostInput) (LocalHostServiceSnapshot, error) {
	prevURL := a.currentLocalStateURL()
	relayURL := strings.TrimSpace(in.RelayURL)
	webhookURL := strings.TrimSpace(in.WebhookURL)
	preventSleep := in.PreventSleep
	desktopNotify := in.DesktopNotify
	upd := hostsvc.EnvUpdate{
		RelayURL:        &relayURL,
		ClearRelayToken: in.ClearRelayToken,
		WebhookURL:      &webhookURL,
		PreventSleep:    &preventSleep,
		DesktopNotify:   &desktopNotify,
	}
	if tok := strings.TrimSpace(in.RelayAuthToken); tok != "" && !in.ClearRelayToken {
		upd.RelayAuthToken = &tok
	}
	if _, err := hostsvc.Install(hostsvc.InstallOptions{
		EnvPath:   a.daemonEnvPath,
		StatePath: a.daemonStatePath,
		Env:       upd,
	}); err != nil {
		return LocalHostServiceSnapshot{}, err
	}
	a.waitForLocalDaemonReady(ctx, prevURL, true)
	a.reloadLocalHost()
	return a.GetLocalHostService(ctx)
}

// ControlLocalHostService starts, stops, or restarts the host background service and refreshes the local client.
func (a *DesktopAPI) ControlLocalHostService(ctx context.Context, action string) (LocalHostServiceSnapshot, error) {
	prevURL := a.currentLocalStateURL()
	var err error
	switch strings.TrimSpace(action) {
	case "start":
		_, err = hostsvc.Start(a.daemonEnvPath, a.daemonStatePath)
	case "stop":
		_, err = hostsvc.Stop(a.daemonEnvPath, a.daemonStatePath)
	case "restart":
		_, err = hostsvc.Restart(a.daemonEnvPath, a.daemonStatePath)
	default:
		return LocalHostServiceSnapshot{}, fmt.Errorf("unsupported service action %q", action)
	}
	if err != nil {
		return LocalHostServiceSnapshot{}, err
	}
	if action == "stop" {
		a.mu.Lock()
		old := a.clients["local"]
		delete(a.clients, "local")
		a.mu.Unlock()
		if old != nil {
			_ = old.Close()
		}
	} else {
		a.waitForLocalDaemonReady(ctx, prevURL, action == "restart")
		a.reloadLocalHost()
	}
	return a.GetLocalHostService(ctx)
}

// RunLocalDoctor runs the shared host diagnostics suite for this machine.
func (a *DesktopAPI) RunLocalDoctor(ctx context.Context) cli.DoctorReport {
	st, _ := hostsvc.Status(a.daemonEnvPath, a.daemonStatePath)
	dctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	return cli.RunHostDoctor(dctx, a.daemonStatePath, st.RelayURL, "")
}

// callLocalAdminRPC attempts an admin RPC on the running local daemon via the live client or a short
// loopback dial. It returns (raw, handled, err): handled=false means the daemon is confirmed stopped
// so offline daemon.json mutation is safe; if the daemon is running but unreachable, it fails closed.
func (a *DesktopAPI) callLocalAdminRPC(ctx context.Context, method string, params any) (json.RawMessage, bool, error) {
	a.mu.RLock()
	c := a.clients["local"]
	a.mu.RUnlock()
	if c != nil {
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		raw, err := c.Request(rctx, method, params)
		cancel()
		if err == nil {
			return raw, true, nil
		}
		var re *hostclient.RPCError
		if errors.As(err, &re) {
			return nil, true, err
		}
	}
	if raw, ok, err := a.dialLocalAdminRPC(ctx, method, params); ok {
		return raw, true, err
	}
	if svcSt, err := hostsvc.Status(a.daemonEnvPath, a.daemonStatePath); err == nil && svcSt.Running {
		return nil, true, errors.New("local daemon is running but unreachable; restart the host service and retry")
	}
	return nil, false, nil
}

func (a *DesktopAPI) dialLocalAdminRPC(ctx context.Context, method string, params any) (json.RawMessage, bool, error) {
	st, err := daemon.LoadState(a.daemonStatePath)
	if err != nil || st.LocalURL == "" || st.ConnectCode == "" {
		return nil, false, nil
	}
	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, _, err := hostclient.DialOneShot(dctx, hostclient.HostProfile{
		ID:          "local",
		Name:        "local",
		LocalURL:    st.LocalURL,
		ConnectCode: st.ConnectCode,
		IsLocal:     true,
	}, hostclient.ClientOptions{})
	if err != nil {
		return nil, false, nil
	}
	defer c.Close()
	raw, err := c.Request(dctx, method, params)
	return raw, true, err
}

// ListLocalTokens lists active scoped tokens for this host machine (redacted summaries only).
func (a *DesktopAPI) ListLocalTokens(ctx context.Context) ([]proto.TokenSummary, error) {
	raw, handled, err := a.callLocalAdminRPC(ctx, "token.list", nil)
	if handled {
		if err != nil {
			return nil, err
		}
		var res struct {
			Tokens []proto.TokenSummary `json:"tokens"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		return res.Tokens, nil
	}
	st, err := daemon.LoadState(a.daemonStatePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []proto.TokenSummary{}, nil
		}
		return nil, err
	}
	now := time.Now()
	active, _ := daemon.PruneExpiredTokens(st.Tokens, now)
	out := make([]proto.TokenSummary, 0, len(active))
	for _, t := range active {
		out = append(out, t.Summary(now))
	}
	return out, nil
}

// CreateAgentTokenAndCopy mints a scoped token and copies the onboarding prompt to the OS clipboard in Go.
// Neither the pairing URI nor the token secret is ever returned to the WebView.
func (a *DesktopAPI) CreateAgentTokenAndCopy(ctx context.Context, req CreateAgentTokenRequest) (CreateAgentTokenCopyResult, error) {
	svcSt, err := hostsvc.Status(a.daemonEnvPath, a.daemonStatePath)
	if err != nil {
		return CreateAgentTokenCopyResult{}, err
	}
	relayURL := strings.TrimSpace(svcSt.RelayURL)
	if relayURL == "" {
		return CreateAgentTokenCopyResult{}, errors.New("configure a Relay URL in Service & Relay before creating a remote agent prompt")
	}
	if err := cli.CheckClipboardAvailable(); err != nil {
		return CreateAgentTokenCopyResult{}, err
	}
	res, offline, err := a.createLocalToken(ctx, req.TokenCreateParams, relayURL)
	if err != nil {
		return CreateAgentTokenCopyResult{}, err
	}
	alias := strings.TrimSpace(req.HostAlias)
	if alias == "" {
		alias = cli.DefaultHostAlias()
	} else {
		alias = cli.SanitizeHostAlias(alias)
	}
	prompt, err := cli.FormatAgentOnboardingPrompt(res, cli.PromptOptions{
		HostAlias:  alias,
		MinVersion: appVersion,
	})
	if err != nil {
		return CreateAgentTokenCopyResult{}, fmt.Errorf("token %s created, but prompt failed: %w", res.Token.ID, err)
	}
	if err := cli.CopyToClipboard(prompt); err != nil {
		return CreateAgentTokenCopyResult{}, fmt.Errorf("token %s created, but clipboard copy failed: %w", res.Token.ID, err)
	}
	msg := fmt.Sprintf("Copied onboarding prompt for %q (host alias %q) to clipboard. Paste it into ChatGPT or your AI Agent.", res.Token.Label, alias)
	if offline {
		msg += " Start the host service so remote agents can connect."
	}
	return CreateAgentTokenCopyResult{
		Token:   res.Token,
		Copied:  true,
		Offline: offline,
		Message: msg,
	}, nil
}

func (a *DesktopAPI) createLocalToken(ctx context.Context, params proto.TokenCreateParams, fallbackRelayURL string) (proto.TokenCreateResult, bool, error) {
	raw, handled, err := a.callLocalAdminRPC(ctx, "token.create", params)
	if handled {
		if err != nil {
			return proto.TokenCreateResult{}, false, err
		}
		var res proto.TokenCreateResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return proto.TokenCreateResult{}, false, err
		}
		return res, false, nil
	}
	tok, st, err := daemon.AddScopedTokenToState(a.daemonStatePath, params)
	if err != nil {
		return proto.TokenCreateResult{}, true, err
	}
	uri := formatDesktopOfflineTokenURI(st, fallbackRelayURL, tok)
	return proto.TokenCreateResult{Token: tok.Summary(time.Now()), PairingURI: uri}, true, nil
}

func formatDesktopOfflineTokenURI(st daemon.State, fallbackRelayURL string, tok daemon.ScopedToken) string {
	relayURL := strings.TrimSpace(st.RelayURL)
	if relayURL == "" {
		relayURL = strings.TrimSpace(fallbackRelayURL)
	}
	if relayURL == "" {
		return ""
	}
	code, err := e2e.DecodeConnectCode(tok.ConnectCode)
	if err != nil {
		return ""
	}
	uri, _ := e2e.FormatPairingURI(e2e.PairingURI{
		RelayURL:    relayURL,
		LANURL:      st.LANURL,
		ConnectCode: code,
	})
	return uri
}

// RevokeLocalToken immediately revokes a scoped token on this host machine.
func (a *DesktopAPI) RevokeLocalToken(ctx context.Context, tokenID string) error {
	id := strings.TrimSpace(tokenID)
	if id == "" {
		return errors.New("tokenId required")
	}
	_, handled, err := a.callLocalAdminRPC(ctx, "token.revoke", proto.TokenRevokeParams{TokenID: id})
	if handled {
		return err
	}
	_, found, err := daemon.RevokeScopedTokenFromState(a.daemonStatePath, id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("token %q not found", id)
	}
	return nil
}

// ListLocalAudit returns recent redacted audit entries for this host machine.
func (a *DesktopAPI) ListLocalAudit(limit int, onlyErrors bool, tokenID string) ([]audit.Entry, error) {
	return audit.ReadRecent(a.auditLogPath, audit.ReadOptions{
		Limit:      limit,
		OnlyErrors: onlyErrors,
		TokenID:    strings.TrimSpace(tokenID),
	})
}

// CopyPairingURIResult reports device pairing URI clipboard copy without exposing any secret to WebView.
type CopyPairingURIResult struct {
	Copied  bool   `json:"copied"`
	Rotated bool   `json:"rotated,omitempty"`
	Message string `json:"message"`
}

func (a *DesktopAPI) formatAndCopyDeviceURI(relayURL, lanURL string, rotate bool) error {
	loadFn := daemon.LoadOrCreateState
	if rotate {
		loadFn = daemon.RotateStateConnectCode
	}
	st, err := loadFn(a.daemonStatePath)
	if err != nil {
		return err
	}
	code, err := e2e.DecodeConnectCode(st.ConnectCode)
	if err != nil {
		return err
	}
	uri, err := e2e.FormatPairingURI(e2e.PairingURI{RelayURL: relayURL, LANURL: lanURL, ConnectCode: code})
	if err != nil {
		return err
	}
	if err := cli.CopyToClipboard(uri); err != nil {
		return fmt.Errorf("clipboard copy failed: %w", err)
	}
	return nil
}

// CopyLocalPairingURI copies the local host's admin pairing URI (optionally rotating connectCode first)
// to the OS clipboard strictly inside Go. Neither connectCode nor the pairing URI is returned to WebView.
func (a *DesktopAPI) CopyLocalPairingURI(ctx context.Context, rotate bool) (CopyPairingURIResult, error) {
	svcSt, err := hostsvc.Status(a.daemonEnvPath, a.daemonStatePath)
	if err != nil {
		return CopyPairingURIResult{}, err
	}
	existing, err := loadExistingStateReadOnly(a.daemonStatePath)
	if err != nil {
		return CopyPairingURIResult{}, err
	}
	relayURL, lanURL, err := resolvePairEndpoints(existing, svcSt.RelayURL, "")
	if err != nil {
		return CopyPairingURIResult{}, errors.New("configure a Relay URL in Service & Relay before copying a device pairing URI")
	}
	if err := cli.CheckClipboardAvailable(); err != nil {
		return CopyPairingURIResult{}, err
	}
	if err := a.formatAndCopyDeviceURI(relayURL, lanURL, rotate); err != nil {
		return CopyPairingURIResult{}, err
	}
	if !rotate {
		return CopyPairingURIResult{
			Copied:  true,
			Message: "Copied device pairing URI to clipboard. Paste it into Pair Remote Host on your other device.",
		}, nil
	}
	if svcSt.Running {
		if _, rerr := hostsvc.Restart(a.daemonEnvPath, a.daemonStatePath); rerr != nil {
			return CopyPairingURIResult{}, fmt.Errorf("key rotated and copied, but service restart failed: %w", rerr)
		}
		a.waitForLocalDaemonReady(ctx, existing.LocalURL, true)
		a.reloadLocalHost()
	}
	return CopyPairingURIResult{
		Copied:  true,
		Rotated: true,
		Message: "Rotated host key and copied new pairing URI to clipboard. Existing paired devices must re-pair.",
	}, nil
}

// ReadLocalDaemonLogs returns the secret-scrubbed tail of the local daemon stderr log.
func (a *DesktopAPI) ReadLocalDaemonLogs(maxLines int) (string, error) {
	return hostsvc.ReadLogs(a.daemonStatePath, maxLines)
}
