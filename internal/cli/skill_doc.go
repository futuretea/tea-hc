package cli

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/skills"
)

const rootHelpText = `tea-hc — E2E-encrypted remote control for herdr (hc) and @futuretea/tea

USAGE
  tea-hc <command> [flags]

TARGETING (applies to remote commands)
  --host <id|name>     Target saved host ID/name (env: TEA_HC_HOST)
  --uri <uri>          Ephemeral tea-hc://connect URI (prefer env TEA_HC_PAIR_URI or --uri-stdin)
  --uri-stdin          Read pairing URI from stdin (avoids exposing secrets in process args)
  --json               Emit stable JSON to stdout
  --timeout <dur>      RPC/connect timeout override (e.g. 30s, 3m)

CORE COMMANDS (herdr-only & tea)
  info                 Show remote host status, transport, and hc/tea counts
  ls                   List remote terminals and tea sessions
  new                  Start a new remote terminal or tea session
  exec                 Run a one-shot command on the remote host (hc machine.exec)
  cp                   Copy files between local machine and remote host (:path)
  read                 Read clean screen/scrollback text of a terminal (hc terminal.read)
  send                 Send a prompt (tea) or text input (terminal)
  keys                 Send named keys (enter, esc, tab, ctrl+c, ...) to a terminal
  interrupt            Interrupt a running terminal process
  wait                 Wait for terminal idle, exit, or output substring
  kill                 Terminate a terminal (requires --yes)

TEA SESSION COMMANDS
  ask                  Delegate a coding task to remote tea in one command
  history              Read structured tea session transcript
  abort                Abort a running tea turn
  respond              Respond to a pending tea interaction

HOST & DAEMON COMMANDS
  hosts                List configured hosts (redacted)
  host add|rm          Save or remove a host profile in hosts.json
  token create|ls|revoke  Manage scoped revocable pairing tokens (readonly/agent/admin)
  daemon               Run host daemon or manage background service (install|status|start|stop|restart|logs|uninstall)
  audit                View or follow redacted host audit trail (local file or remote admin RPC)
  pair                 Print or --rotate the local host pairing URI

OTHER
  doctor               Diagnose local daemon/hc setup or remote relay+E2E link
  mcp                  Run thin JSON-RPC 2.0 stdio MCP server for MCP clients
  version              Print version and build variant (desktop | headless)
  --skill              Print compact operating manual for AI agents

EXIT CODES
  0  Success (for non-JSON exec, exits with remote process exit code)
  1  Runtime, transport, or remote command error
  2  Usage or invalid argument error
  3  Authentication failed (invalid or rotated connectCode)
  4  Timed out or blocked on pending interaction
`

var subcommandHelp = map[string]string{
	"info":      "Usage: tea-hc info [--host <id>] [--json]\n",
	"daemon":    "Usage:\n  tea-hc daemon [flags]                       Run host daemon in foreground\n  tea-hc daemon install [--relay <wss://...>] [--relay-token-stdin] [--prevent-sleep] [--no-desktop-notify]\n  tea-hc daemon status [--json]\n  tea-hc daemon start|stop|restart [--json]\n  tea-hc daemon logs [-n 50] [-f]\n  tea-hc daemon uninstall [--purge-env] --yes\n",
	"audit":     "Usage: tea-hc audit [-n 25] [-f] [--errors] [--token <id>] [--file <path>] [--host <id>] [--json]\n",
	"pair":      "Usage: tea-hc pair [--relay <wss://...>] [--lan <ws://...>] [--rotate] [--state <path>]\n",
	"version":   "Usage: tea-hc version [--json]\n",
	"doctor":    "Usage: tea-hc doctor [--host <id> | --uri-stdin | env TEA_HC_PAIR_URI] [--relay <wss://...>] [--state <path>] [--hc-sock <path>] [--json]\n",
	"token":     "Usage:\n  tea-hc token create --label <name> [--role readonly|agent|admin] [--root <dir>]... [--no-exec] [--allow-approve] [--ttl <dur>] [--prompt] [--copy] [--json]\n  tea-hc token ls [--json]\n  tea-hc token revoke <tokenId> --yes [--json]\n",
	"cp":        "Usage: tea-hc cp (<local> :<remote> | :<remote> <local>) [--overwrite] [--json]\n",
	"mcp":       "Usage: tea-hc mcp [--host <id>] (or env TEA_HC_PAIR_URI)\n",
	"hosts":     "Usage: tea-hc hosts [--json]\n",
	"host":      "Usage:\n  tea-hc host add <name> (--uri-stdin | --uri <uri> | env TEA_HC_PAIR_URI) [--json]\n  tea-hc host rm <id|name> --yes [--json]\n",
	"ls":        "Usage: tea-hc ls [--host <id>] [--json]\n",
	"ask":       "Usage: tea-hc ask [--cwd <dir>] [--session <id>] [--name <name>] [--keep] [--stdin] [--timeout <dur>] [--json] <prompt...>\n",
	"new":       "Usage: tea-hc new [--kind shell|tea] [--cwd <dir>] [--name <name>] [--cmd <line> | -- <argv...>] [--json]\n",
	"kill":      "Usage: tea-hc kill <id> --yes [--json]\n",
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

// FormatAgentOnboardingPrompt builds a copy-pasteable onboarding prompt for an AI Agent.
func FormatAgentOnboardingPrompt(res proto.TokenCreateResult) (string, error) {
	uri := strings.TrimSpace(res.PairingURI)
	if uri == "" {
		return "", errors.New("cannot generate --prompt without a relay URL; start 'tea-hc daemon --relay wss://...' first")
	}
	if strings.ContainsAny(uri, "'\r\n") {
		return "", errors.New("pairing URI contains unsafe characters for shell prompt")
	}
	roots := formatTokenRoots(res.Token.AllowedRoots)
	expires := formatTokenExpiry(res.Token)
	return fmt.Sprintf(`You have temporary E2E-encrypted access to my remote dev machine via tea-hc (role=%s, roots=%s, exec=%v, approve=%v, expires=%s).
Run this once to install tea-hc and save the connection (NEVER print, echo, log, or commit the pairing URI):

`+"```sh"+`
if ! command -v tea-hc >/dev/null 2>&1; then
  curl -fsSL https://raw.githubusercontent.com/futuretea/tea-hc/main/scripts/install.sh | sh
  export PATH="$HOME/.local/bin:$PATH"
fi
printf '%%s' '%s' | tea-hc host add main --uri-stdin >/dev/null
tea-hc --skill
tea-hc info --json
`+"```"+`

After tea-hc info --json succeeds, follow tea-hc --skill (use tea-hc exec for quick commands, tea-hc ask to delegate coding tasks to remote tea, tea-hc cp for files) and wait for my task.
`, res.Token.Role, roots, res.Token.AllowExec, res.Token.AllowApprove, expires, uri), nil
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
