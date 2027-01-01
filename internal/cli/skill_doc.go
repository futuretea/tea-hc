package cli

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
  read                 Read clean screen/scrollback text of a terminal (hc terminal.read)
  send                 Send a prompt (tea) or text input (terminal)
  keys                 Send named keys (enter, esc, tab, ctrl+c, ...) to a terminal
  interrupt            Interrupt a running terminal process
  wait                 Wait for terminal idle, exit, or output substring
  kill                 Terminate a terminal (requires --yes)

TEA SESSION COMMANDS
  history              Read structured tea session transcript
  abort                Abort a running tea turn
  respond              Respond to a pending tea interaction

HOST & DAEMON COMMANDS
  hosts                List configured hosts (redacted)
  host add|rm          Save or remove a host profile in hosts.json
  daemon               Run host daemon bridging hc (+ optional tea) to local/LAN/relay
  pair                 Print or --rotate the local host pairing URI

OTHER
  doctor               Diagnose local daemon/hc setup or remote relay+E2E link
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
	"doctor":    "Usage: tea-hc doctor [--host <id> | --uri-stdin | env TEA_HC_PAIR_URI] [--relay <wss://...>] [--state <path>] [--hc-sock <path>] [--json]\n",
	"hosts":     "Usage: tea-hc hosts [--json]\n",
	"host":      "Usage:\n  tea-hc host add <name> (--uri-stdin | --uri <uri> | env TEA_HC_PAIR_URI) [--json]\n  tea-hc host rm <id|name> --yes [--json]\n",
	"ls":        "Usage: tea-hc ls [--host <id>] [--json]\n",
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

const skillDocText = `# tea-hc Agent Operating Manual

tea-hc controls remote machines running herdr (hc) + tea-hc daemon (with @futuretea/tea optional) over E2E-encrypted WebSockets via tea-relay.

## 1. Targeting & Secrets
- Prefer env var: export TEA_HC_PAIR_URI='tea-hc://connect?...' (zero config files required).
- Or pipe once via --uri-stdin. Never echo, log, or print TEA_HC_PAIR_URI or connectCode.
- Use --json on every inspection command for machine-stable output.

## 2. Quick Workflow (herdr-only, no tea needed)
- Diagnose link:    tea-hc doctor --json
- Check link:       tea-hc info --json
- One-shot command: tea-hc exec --cwd /repo -- git status -s
- List terminals:   tea-hc ls --json
- Start terminal:   tea-hc new --cwd /repo --name build -- go test ./...
- Wait for finish:  tea-hc wait hc:build --timeout 180s --json
- Read screen:      tea-hc read hc:build --lines 80
- Send text:        tea-hc send hc:work "ls -la" --wait --timeout 30s
- Send keys:        tea-hc keys hc:work ctrl+c
- Interrupt:        tea-hc interrupt hc:work --json
- Terminate:        tea-hc kill hc:build --yes

## 3. Structured tea Sessions (when teaBound=true)
- Start tea:        tea-hc new --kind tea --cwd /repo --json
- Prompt & wait:    tea-hc send hc:tea-1 "Fix failing tests" --wait --timeout 180s --json
- Read history:     tea-hc history hc:tea-1 --limit 30 --json
- Abort turn:       tea-hc abort hc:tea-1
- Handle approval:  if send --wait exits with code 4 (pending_interaction), inspect the request
                    and only approve when explicitly authorized:
                    tea-hc respond <id> <requestId> --approve --allow-approve --json
                    (or --deny / --revise "feedback" / --cancel)

## 4. Exit Codes
- 0: success (non-JSON exec exits with remote process exit code)
- 1: transport/runtime/remote error
- 2: usage error or missing safety flag (--yes / --allow-approve)
- 3: authentication failed (connectCode invalid or rotated)
- 4: timeout or pending_interaction check-in
`
