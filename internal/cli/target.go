package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

const (
	defaultConnectTimeout     = 25 * time.Second
	defaultDialAttemptTimeout = 12 * time.Second
	connectRetryBackoff       = 400 * time.Millisecond
	defaultRPCTimeout         = 20 * time.Second
	clientRPCGraceBuffer      = 5 * time.Second
	maxSecretStdinBytes       = 8 * 1024
)

func loadKnownHosts(stdio IO) []hostclient.HostProfile {
	var all []hostclient.HostProfile
	if stdio.DaemonStatePath != "" {
		if st, err := daemon.LoadState(stdio.DaemonStatePath); err == nil && st.LocalURL != "" {
			all = append(all, hostclient.HostProfile{
				ID:          "local",
				Name:        "This Machine (Local)",
				LocalURL:    st.LocalURL,
				ConnectCode: st.ConnectCode,
				IsLocal:     true,
			})
		}
	}
	if saved, err := hostclient.NewProfileStore(stdio.ProfilesPath).Load(); err == nil {
		all = append(all, saved...)
	}
	return all
}

func readURIInput(stdio IO, g globalOpts) (string, bool, int, error) {
	if g.URI != "" && g.URIStdin {
		return "", true, ExitUsage, fmt.Errorf("--uri and --uri-stdin are mutually exclusive")
	}
	if g.URIStdin {
		data, err := io.ReadAll(io.LimitReader(stdio.Stdin, maxSecretStdinBytes))
		if err != nil {
			return "", true, ExitError, fmt.Errorf("read pairing URI from stdin: %w", err)
		}
		raw := strings.TrimSpace(string(data))
		if raw == "" {
			return "", true, ExitUsage, fmt.Errorf("stdin pairing URI is empty")
		}
		return raw, true, ExitOK, nil
	}
	if strings.TrimSpace(g.URI) != "" {
		return strings.TrimSpace(g.URI), true, ExitOK, nil
	}
	if envURI := strings.TrimSpace(stdio.Env("TEA_HC_PAIR_URI")); envURI != "" {
		return envURI, false, ExitOK, nil
	}
	return "", false, ExitOK, nil
}

func collectProfileSecrets(prof hostclient.HostProfile, extra ...string) []string {
	secrets := append([]string{}, extra...)
	if prof.ConnectCode != "" {
		secrets = append(secrets, prof.ConnectCode)
		if rawCode, err := e2e.DecodeConnectCode(prof.ConnectCode); err == nil {
			if token, derr := e2e.DeriveRoutingToken(rawCode); derr == nil && token != "" {
				secrets = append(secrets, token)
			}
		}
	}
	return secrets
}

func resolveTarget(stdio IO, g globalOpts) (hostclient.HostProfile, []string, int, error) {
	rawURI, explicitURI, code, err := readURIInput(stdio, g)
	if err != nil {
		return hostclient.HostProfile{}, nil, code, err
	}
	explicitHost := strings.TrimSpace(g.Host)
	if explicitURI && explicitHost != "" {
		return hostclient.HostProfile{}, nil, ExitUsage, fmt.Errorf("--host cannot be combined with --uri or --uri-stdin")
	}
	// Explicit --host overrides TEA_HC_PAIR_URI env fallback.
	if explicitHost != "" {
		return selectSavedHost(loadKnownHosts(stdio), explicitHost)
	}
	if rawURI != "" {
		prof, err := hostclient.ProfileFromPairingURI("ephemeral", rawURI)
		if err != nil {
			return hostclient.HostProfile{}, nil, ExitUsage, fmt.Errorf("invalid pairing URI (expected tea-hc://connect?u=...&k=...)")
		}
		return prof, collectProfileSecrets(prof, rawURI), ExitOK, nil
	}
	return selectSavedHost(loadKnownHosts(stdio), strings.TrimSpace(stdio.Env("TEA_HC_HOST")))
}

func selectSavedHost(known []hostclient.HostProfile, selector string) (hostclient.HostProfile, []string, int, error) {
	if selector != "" {
		for _, p := range known {
			if p.ID == selector || strings.EqualFold(p.Name, selector) {
				return p, collectProfileSecrets(p), ExitOK, nil
			}
		}
		return hostclient.HostProfile{}, nil, ExitUsage, fmt.Errorf("host %q not found; run 'tea-hc hosts' to list configured hosts", selector)
	}
	for _, p := range known {
		if p.IsLocal {
			return p, collectProfileSecrets(p), ExitOK, nil
		}
	}
	if len(known) == 1 {
		return known[0], collectProfileSecrets(known[0]), ExitOK, nil
	}
	if len(known) == 0 {
		return hostclient.HostProfile{}, nil, ExitUsage, fmt.Errorf("no target host configured; set TEA_HC_PAIR_URI, pass --uri-stdin, or run 'tea-hc host add <name> --uri-stdin'")
	}
	return hostclient.HostProfile{}, nil, ExitUsage, fmt.Errorf("multiple hosts configured (%s); pass --host <alias> or set TEA_HC_HOST (run 'tea-hc hosts' to list)", strings.Join(formatHostLabels(known), ", "))
}

func formatHostLabels(known []hostclient.HostProfile) []string {
	names := make([]string, 0, len(known))
	for _, p := range known {
		names = append(names, firstNonEmpty(p.Name, p.ID))
	}
	return names
}

type targetConn struct {
	client  *hostclient.Client
	profile hostclient.HostProfile
	status  hostclient.Status
	secrets []string
}

func connectTarget(ctx context.Context, stdio IO, g globalOpts) (*targetConn, int) {
	prof, secrets, code, err := resolveTarget(stdio, g)
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc: %s\n", scrubSecrets(err.Error(), secrets))
		return nil, code
	}
	totalBudget := defaultConnectTimeout
	if g.Timeout > 0 && g.Timeout < totalBudget {
		totalBudget = g.Timeout
	}
	client, st, err := dialWithTransientRetry(ctx, prof, totalBudget)
	if err != nil {
		return nil, reportConnectError(stdio.Stderr, prof, err, secrets)
	}
	return &targetConn{client: client, profile: prof, status: st, secrets: secrets}, ExitOK
}

func isNonRetryableConnectErr(err error) bool {
	return errors.Is(err, e2e.ErrAuthFailed) ||
		errors.Is(err, e2e.ErrProtocol) ||
		errors.Is(err, hostclient.ErrHostOffline) ||
		errors.Is(err, context.Canceled)
}

func dialWithTransientRetry(ctx context.Context, prof hostclient.HostProfile, totalBudget time.Duration) (*hostclient.Client, hostclient.Status, error) {
	deadline := time.Now().Add(totalBudget)
	var lastErr error
	for attempt := range 2 {
		attemptTimeout := computeDialAttemptTimeout(attempt, deadline)
		if attemptTimeout <= 0 {
			break
		}
		dialCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		client, st, err := hostclient.DialOneShot(dialCtx, prof, hostclient.ClientOptions{})
		cancel()
		if err == nil {
			return client, st, nil
		}
		lastErr = err
		if !shouldRetryDial(attempt, ctx, err, deadline) {
			return nil, hostclient.Status{}, err
		}
		if err := sleepWithContext(ctx, connectRetryBackoff); err != nil {
			return nil, hostclient.Status{}, err
		}
	}
	return nil, hostclient.Status{}, lastErr
}

func computeDialAttemptTimeout(attempt int, deadline time.Time) time.Duration {
	rem := time.Until(deadline)
	if attempt == 0 && rem > defaultDialAttemptTimeout {
		return defaultDialAttemptTimeout
	}
	return rem
}

func shouldRetryDial(attempt int, ctx context.Context, err error, deadline time.Time) bool {
	if attempt > 0 || ctx.Err() != nil || isNonRetryableConnectErr(err) {
		return false
	}
	return time.Until(deadline) > connectRetryBackoff+time.Second
}

func reportConnectError(stderr io.Writer, prof hostclient.HostProfile, err error, secrets []string) int {
	if errors.Is(err, e2e.ErrAuthFailed) || errors.Is(err, e2e.ErrProtocol) {
		fmt.Fprintf(stderr, "tea-hc: authentication failed for host %q: pairing code rejected or rotated. Refresh TEA_HC_PAIR_URI or re-add from 'tea-hc pair'.\n", prof.Name)
		return ExitAuth
	}
	if errors.Is(err, hostclient.ErrHostOffline) {
		fmt.Fprintf(stderr, "tea-hc: host %q is offline on relay (close 4004): check that 'tea-hc daemon' is running on the target machine.\n", prof.Name)
		return ExitError
	}
	endpoint := sanitizeEndpoint(prof.RelayURL)
	if endpoint == "" {
		endpoint = sanitizeEndpoint(prof.LocalURL)
	}
	msg := scrubSecrets(err.Error(), secrets)
	fmt.Fprintf(stderr, "tea-hc: cannot connect to host %q (%s): %s\n", prof.Name, endpoint, msg)
	return ExitError
}

func sanitizeEndpoint(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func scrubSecrets(msg string, secrets []string) string {
	out := msg
	for _, s := range secrets {
		if len(s) >= 8 {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
	}
	return out
}

func rpcContext(ctx context.Context, g globalOpts, fallback time.Duration) (context.Context, context.CancelFunc) {
	d := fallback
	if d <= 0 {
		d = defaultRPCTimeout
	}
	if g.Timeout > 0 {
		d = g.Timeout
	}
	return context.WithTimeout(ctx, d)
}

// blockingRPCContext gives the client context a grace buffer above the remote hc timeout
// so structured timeout JSON and partial exec stdout/stderr arrive before client cancellation.
func blockingRPCContext(ctx context.Context, g globalOpts, defaultRemoteSec float64) (context.Context, context.CancelFunc, float64) {
	remoteSec := defaultRemoteSec
	if g.Timeout > 0 {
		remoteSec = g.Timeout.Seconds()
	}
	clientDur := time.Duration(remoteSec*float64(time.Second)) + clientRPCGraceBuffer
	cctx, cancel := context.WithTimeout(ctx, clientDur)
	return cctx, cancel, remoteSec
}

func reportRPCError(stderr io.Writer, err error, secrets []string) int {
	if errors.Is(err, context.DeadlineExceeded) {
		fmt.Fprintln(stderr, "tea-hc: request timed out; increase --timeout or inspect target session with 'tea-hc ls'.")
		return ExitPendingOrTimeout
	}
	var rpcErr *hostclient.RPCError
	if errors.As(err, &rpcErr) {
		if code, ok := reportTypedRPCError(stderr, rpcErr, secrets); ok {
			return code
		}
	}
	fmt.Fprintf(stderr, "tea-hc: %s\n", scrubSecrets(err.Error(), secrets))
	return ExitError
}

func reportTypedRPCError(stderr io.Writer, rpcErr *hostclient.RPCError, secrets []string) (int, bool) {
	msg := scrubSecrets(rpcErr.Message, secrets)
	switch rpcErr.Code {
	case "timeout":
		fmt.Fprintf(stderr, "tea-hc: %s\n", msg)
		return ExitPendingOrTimeout, true
	case "token_expired":
		fmt.Fprintln(stderr, "tea-hc: pairing token expired; create a fresh token with 'tea-hc token create'.")
		return ExitAuth, true
	case "forbidden":
		fmt.Fprintf(stderr, "tea-hc: permission denied: %s (check 'tea-hc info --json' for granted capabilities and allowedRoots)\n", msg)
		return ExitError, true
	case "invalid_params":
		fmt.Fprintf(stderr, "tea-hc: invalid request: %s\n", msg)
		return ExitUsage, true
	case "tea_unavailable":
		fmt.Fprintf(stderr, "tea-hc: session is not tea-bound (%s); use terminal commands or start 'tea-hc new --kind tea'.\n", msg)
		return ExitError, true
	case "agent_unavailable":
		fmt.Fprintf(stderr, "tea-hc: %s (run 'tea-hc info --json' to check availableAgents on this host)\n", msg)
		return ExitError, true
	case "disabled", "agent_error", "conflict", "tea_rejected", "not_found":
		fmt.Fprintf(stderr, "tea-hc: %s\n", msg)
		return ExitError, true
	}
	return ExitError, false
}

func writeJSON(w io.Writer, v any) int {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ExitError
	}
	return ExitOK
}
