package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/skills"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

const defaultMinPromptVersion = "0.5.0"

const rootHelpText = `tea-hc — E2E-encrypted remote control for herdr (hc) and coding agents

USAGE
  tea-hc <command> [flags]

TARGETING (applies to remote commands)
  --host <alias|id>    Target saved host alias/ID (env: TEA_HC_HOST; always set in multi-host setups)
  --uri <uri>          Ephemeral tea-hc://connect URI (prefer env TEA_HC_PAIR_URI or --uri-stdin)
  --uri-stdin          Read pairing URI from stdin (avoids exposing secrets in process args)
  --json               Emit stable JSON to stdout
  --timeout <dur>      RPC/connect timeout override (e.g. 30s, 3m)

CORE COMMANDS (herdr-only & agents)
  info                 Show remote host status, capabilities, available agents, and counts
  ls                   List remote terminals and tea sessions
  new                  Start a new remote terminal or tea session
  exec                 Run a one-shot command on the remote host (hc machine.exec)
  cp                   Copy files between local machine and remote host (:path)
  read                 Read clean screen/scrollback text of a terminal (hc terminal.read)
  send                 Send a prompt (tea) or text input (terminal)
  keys                 Send named keys (enter, esc, tab, ctrl+c, ...) to a terminal
  interrupt            Interrupt a running terminal process
  wait                 Wait for terminal idle, exit, or output substring
  kill                 Terminate a terminal (requires --yes; --rm also removes finished record)
  rm                   Remove a finished terminal record (requires --yes)

AGENT SESSION COMMANDS
  ask                  Delegate a coding task (--agent auto|tea|codex|kimi|agy|claude|acp:<name>, --async for long tasks)
  task                 Manage persistent async tasks (ls|status|logs|wait|result|cancel|prune)
  history              Read structured tea session transcript
  abort                Abort a running tea turn
  respond              Respond to a pending tea interaction

HOST & DAEMON COMMANDS
  hosts                List configured hosts (redacted)
  host add|rm          Save (--overwrite to replace existing alias) or remove a host profile
  token create|ls|revoke  Manage scoped revocable tokens (readonly/agent/admin + fine-grained capabilities)
  daemon               Run host daemon or manage background service (install|status|start|stop|restart|logs|uninstall)
  audit                View or follow redacted host audit trail (local file or remote admin RPC)
  pair                 Print or --rotate the local host pairing URI

OTHER
  doctor               Diagnose local daemon/hc setup or remote relay+E2E link (--host / --local)
  mcp                  Run thin JSON-RPC 2.0 stdio MCP server for MCP clients
  version              Print version and build variant (desktop | headless)
  --skill              Print compact operating manual for AI agents

EXIT CODES
  0  Success (for non-JSON exec, exits with remote process exit code)
  1  Runtime, transport, or remote command error
  2  Usage, host-alias conflict, or invalid argument error
  3  Authentication failed (invalid, expired, or rotated token)
  4  Timed out or blocked on pending interaction
`

var subcommandHelp = map[string]string{
	"info":      "Usage: tea-hc info [--host <alias>] [--json]\n",
	"daemon":    "Usage:\n  tea-hc daemon [flags]                       Run host daemon in foreground\n  tea-hc daemon install [--relay <wss://...>] [--relay-token-stdin] [--prevent-sleep] [--no-desktop-notify]\n  tea-hc daemon status [--json]\n  tea-hc daemon start|stop|restart [--json]\n  tea-hc daemon logs [-n 50] [-f]\n  tea-hc daemon uninstall [--purge-env] --yes\n",
	"audit":     "Usage: tea-hc audit [-n 25] [-f] [--errors] [--token <id>] [--file <path>] [--host <alias>] [--json]\n",
	"pair":      "Usage: tea-hc pair [--relay <wss://...>] [--lan <ws://...>] [--rotate] [--state <path>]\n",
	"version":   "Usage: tea-hc version [--json]\n",
	"doctor":    "Usage: tea-hc doctor [--host <alias> | --local | --uri-stdin | env TEA_HC_PAIR_URI] [--relay <wss://...>] [--state <path>] [--hc-sock <path>] [--json]\n",
	"token":     "Usage:\n  tea-hc token create --label <name> [--role readonly|agent|admin] [--root <dir>]... [--no-exec] [--no-terminal|--allow-terminal] [--no-write] [--no-agent] [--allow-approve] [--ttl <dur>] [--host-name <alias>] [--prompt] [--copy] [--json]\n  tea-hc token ls [--json]\n  tea-hc token revoke <tokenId> --yes [--json]\n",
	"cp":        "Usage: tea-hc cp (<local> :<remote> | :<remote> <local>) [--overwrite] [--json]\n",
	"mcp":       "Usage: tea-hc mcp [--host <alias>] (or env TEA_HC_PAIR_URI)\n",
	"hosts":     "Usage: tea-hc hosts [--json]\n",
	"host":      "Usage:\n  tea-hc host add <alias> (--uri-stdin | --uri <uri> | env TEA_HC_PAIR_URI) [--overwrite] [--json]\n  tea-hc host rm <alias|id> --yes [--json]\n",
	"ls":        "Usage: tea-hc ls [--all] [--host <alias>] [--json]\n",
	"ask":       "Usage: tea-hc ask [--agent auto|tea|codex|kimi|agy|claude|acp:<name>] [--backend auto|herdr|cli-json] [--model <id>] [--cwd <dir>] [--session <id>] [--name <name>] [--keep] [--async] [--idempotency-key <key>] [--stdin] [--timeout <dur>] [--json] <prompt...>\n",
	"task":      "Usage:\n  tea-hc task ls [--active] [--status <st>] [--agent <name>] [--limit <N>] [--json]\n  tea-hc task status <taskId> [--json]\n  tea-hc task logs <taskId> [--offset <N>] [--limit <N>] [--tail <N>] [--follow] [--json]\n  tea-hc task wait <taskId> [--timeout <dur>] [--json]\n  tea-hc task result <taskId> [--json]\n  tea-hc task cancel <taskId> --yes [--json]\n  tea-hc task prune [--older-than <dur>] [--keep <N>] --yes [--json]\n",
	"new":       "Usage: tea-hc new [--kind shell|tea] [--cwd <dir>] [--name <name>] [--cmd <line> | -- <argv...>] [--json]\n",
	"kill":      "Usage: tea-hc kill <id> --yes [--rm] [--json]\n",
	"rm":        "Usage: tea-hc rm <id> --yes [--json]\n",
	"exec":      "Usage: tea-hc exec [--cwd <dir>] [--stdin] [--timeout <dur>] [--json] (--cmd <line> | -- <argv...>)\n",
	"read":      "Usage: tea-hc read <id> [--lines <N>] [--json]\n",
	"send":      "Usage: tea-hc send <id> (<text> | --stdin) [--mode auto|tea|terminal] [--deliver steer|followUp] [--wait] [--force] [--if idle|working] [--timeout <dur>] [--json]\n",
	"keys":      "Usage: tea-hc keys <id> <key...> [--json]\n",
	"interrupt": "Usage: tea-hc interrupt <id> [--timeout <dur>] [--json]\n",
	"wait":      "Usage: tea-hc wait <id> [--output <substr>] [--timeout <dur>] [--json]\n",
	"history":   "Usage: tea-hc history <id> [--limit <N>] [--before <cursor>] [--json]\n",
	"abort":     "Usage: tea-hc abort <id> [--json]\n",
	"respond":   "Usage: tea-hc respond <id> <requestId> (--approve --allow-approve [--option <label>] | --deny | --revise <text> | --cancel | --response-json <json> --allow-approve) [--json]\n",
}

var skillDocText = skills.SkillMarkdown

// PromptOptions customizes the generated onboarding prompt for an AI Agent.
type PromptOptions struct {
	HostAlias  string
	MinVersion string
}

func isAliasChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_'
}

// SanitizeHostAlias turns a hostname or label into a shell-safe lowercase host alias.
func SanitizeHostAlias(raw string) string {
	s := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".local")
	if idx := strings.IndexByte(s, '.'); idx > 0 {
		s = s[:idx]
	}
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(s); i++ {
		if isAliasChar(s[i]) {
			b.WriteByte(s[i])
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	alias := strings.Trim(b.String(), "-_")
	if alias == "" || alias == "local" {
		return "devbox"
	}
	if len(alias) > 40 {
		return strings.TrimRight(alias[:40], "-_")
	}
	return alias
}

// DefaultHostAlias returns a safe host alias derived from the current machine's hostname.
func DefaultHostAlias() string {
	hn, _ := os.Hostname()
	return SanitizeHostAlias(hn)
}

func isStrictSemver(v string) bool {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
		}
	}
	return true
}

func resolveMinPromptVersion(raw string) string {
	v := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if v == "" || v == "0.1.0" || !isStrictSemver(v) {
		return defaultMinPromptVersion
	}
	return v
}

func formatTokenCapsSummary(t proto.TokenSummary) string {
	if len(t.Capabilities) > 0 {
		return strings.Join(t.Capabilities, ",")
	}
	if t.Role == "readonly" {
		return "read,file.read"
	}
	parts := []string{"read", "file.read"}
	if t.AllowWrite {
		parts = append(parts, "file.write")
	}
	if t.AllowTerminal {
		parts = append(parts, "terminal")
	}
	if t.AllowAgent {
		parts = append(parts, "tea", "agent")
	}
	if t.AllowExec {
		parts = append(parts, "exec")
	}
	if t.AllowApprove {
		parts = append(parts, "approve")
	}
	return strings.Join(parts, ",")
}

// FormatAgentOnboardingPrompt builds a copy-pasteable onboarding prompt for an AI Agent.
func FormatAgentOnboardingPrompt(res proto.TokenCreateResult, opts ...PromptOptions) (string, error) {
	uri := strings.TrimSpace(res.PairingURI)
	if uri == "" {
		return "", errors.New("cannot generate --prompt without a relay URL; start 'tea-hc daemon --relay wss://...' first")
	}
	if strings.ContainsAny(uri, "'\r\n") {
		return "", errors.New("pairing URI contains unsafe characters for shell prompt")
	}
	var opt PromptOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	alias := SanitizeHostAlias(opt.HostAlias)
	if strings.TrimSpace(opt.HostAlias) == "" {
		alias = DefaultHostAlias()
	}
	minVer := resolveMinPromptVersion(opt.MinVersion)
	roots := formatTokenRoots(res.Token.AllowedRoots)
	expires := formatTokenExpiry(res.Token)
	caps := formatTokenCapsSummary(res.Token)
	return fmt.Sprintf(`You have temporary E2E-encrypted access to my remote machine %q via tea-hc (role=%s, caps=%s, roots=%s, expires=%s).
Run this once to install/upgrade tea-hc (>= %s) and register this host (NEVER print, echo, log, or commit the pairing URI):

`+"```sh"+`
MIN_VER='%s'
export PATH="$HOME/.local/bin:$PATH"
ver_lt() { awk -v a="$1" -v b="$2" 'BEGIN{sub(/^v/,"",a);sub(/^v/,"",b);pa=(index(a,"-")>0);pb=(index(b,"-")>0);sub(/-.*/,"",a);sub(/-.*/,"",b);split(a,x,".");split(b,y,".");for(i=1;i<=3;i++){if(x[i]+0<y[i]+0)exit 0;if(x[i]+0>y[i]+0)exit 1}if(pa&&!pb)exit 0;exit 1}'; }
CUR_VER="$(tea-hc version --json 2>/dev/null | sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"v*\([^"]*\)".*/\1/p' || true)"
if ! command -v tea-hc >/dev/null 2>&1 || [ -z "$CUR_VER" ] || ver_lt "$CUR_VER" "$MIN_VER"; then
  curl -fsSL https://raw.githubusercontent.com/futuretea/tea-hc/main/scripts/install.sh | sh
fi
printf '%%s' '%s' | tea-hc host add '%s' --uri-stdin >/dev/null
tea-hc --skill
tea-hc --host '%s' doctor --json
tea-hc --host '%s' info --json
`+"```"+`

Rules:
- ALWAYS pass `+"`--host %s`"+` on every tea-hc command (e.g. `+"`tea-hc --host %s exec ...`"+`, `+"`tea-hc --host %s ask ...`"+`, `+"`tea-hc --host %s cp ...`"+`) so you never accidentally operate on another configured machine.
- If `+"`host add %s`"+` fails with an alias conflict, pick a distinct alias (or ask me before passing `+"`--overwrite`"+`).
- After `+"`info --json`"+` succeeds, note `+"`capabilities`"+`, `+"`allowedRoots`"+`, and `+"`availableAgents`"+`, follow `+"`tea-hc --skill`"+`, and wait for my task.
`, alias, res.Token.Role, caps, roots, expires, minVer, minVer, uri, alias, alias, alias, alias, alias, alias, alias, alias), nil
}

func findClipboardCommand() ([]string, error) {
	var candidates [][]string
	if runtime.GOOS == "darwin" {
		candidates = [][]string{{"pbcopy"}}
	} else {
		candidates = [][]string{{"wl-copy"}, {"xclip", "-selection", "clipboard"}, {"xsel", "--clipboard", "--input"}}
	}
	for _, argv := range candidates {
		if bin, err := exec.LookPath(argv[0]); err == nil {
			return append([]string{bin}, argv[1:]...), nil
		}
	}
	return nil, errors.New("no clipboard command found (install pbcopy, wl-copy, xclip, or xsel)")
}

// CheckClipboardAvailable verifies that a platform clipboard utility exists before minting tokens.
func CheckClipboardAvailable() error {
	_, err := findClipboardCommand()
	return err
}

// CopyToClipboard writes text into the OS clipboard without printing it to stdout.
func CopyToClipboard(text string) error {
	argv, err := findClipboardCommand()
	if err != nil {
		return err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader(text)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w (%s)", argv[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

func parseOptionalTTL(raw string, stderr io.Writer) (int64, int) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, ExitOK
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil || d <= 0 {
		fmt.Fprintf(stderr, "tea-hc token create: invalid --ttl %q\n", raw)
		return 0, ExitUsage
	}
	return int64(d.Seconds()), ExitOK
}

func printTokenTable(tokens []proto.TokenSummary, stdio IO) {
	if len(tokens) == 0 {
		fmt.Fprintln(stdio.Stderr, "No scoped tokens configured. Create one with 'tea-hc token create --label <name>'.")
		return
	}
	tw := tabwriter.NewWriter(stdio.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tLABEL\tROLE\tCAPS\tEXPIRES\tROOTS")
	for _, t := range tokens {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			t.ID, t.Label, t.Role, formatTokenCapsSummary(t), formatTokenExpiry(t), formatTokenRoots(t.AllowedRoots))
	}
	_ = tw.Flush()
}

func formatTokenExpiry(t proto.TokenSummary) string {
	if t.ExpiresAt == "" {
		return "never"
	}
	if t.Expired {
		return t.ExpiresAt + " (expired)"
	}
	return t.ExpiresAt
}

func formatTokenRoots(roots []string) string {
	if len(roots) == 0 {
		return "*"
	}
	return strings.Join(roots, ",")
}

func emitTokenPlainStdout(res proto.TokenCreateResult, promptText string, stdio IO) {
	if promptText != "" {
		fmt.Fprint(stdio.Stdout, promptText)
		return
	}
	if res.PairingURI != "" {
		fmt.Fprintln(stdio.Stdout, res.PairingURI)
		return
	}
	fmt.Fprintln(stdio.Stdout, res.Token.ID)
	fmt.Fprintln(stdio.Stderr, "tea-hc: no relay URL recorded yet; start 'tea-hc daemon --relay wss://...' to generate pairing URIs.")
}

func formatOfflineTokenURI(st daemon.State, tok daemon.ScopedToken) string {
	if strings.TrimSpace(st.RelayURL) == "" {
		return ""
	}
	code, err := e2e.DecodeConnectCode(tok.ConnectCode)
	if err != nil {
		return ""
	}
	uri, _ := e2e.FormatPairingURI(e2e.PairingURI{RelayURL: st.RelayURL, LANURL: st.LANURL, ConnectCode: code})
	return uri
}
