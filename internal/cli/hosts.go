package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

func cmdInfo(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["info"])
		return ExitOK
	}
	fs := newSubFlagSet("info", &g, stdio.Stderr)
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) > 0 {
		if err == nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc info: unexpected argument %q\n", pos[0])
		}
		return ExitUsage
	}
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "host.info", nil)
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	return emitHostInfo(g, raw, tc.status, stdio)
}

func emitHostInfo(g globalOpts, raw json.RawMessage, st hostclient.Status, stdio IO) int {
	var info proto.HostInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc: invalid host.info response: %v\n", err)
		return ExitError
	}
	out := struct {
		proto.HostInfo
		Transport string `json:"transport"`
		RTTMs     int64  `json:"rttMs"`
	}{
		HostInfo:  info,
		Transport: st.Transport,
		RTTMs:     st.RTTMs,
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, out)
	}
	fmt.Fprintf(stdio.Stdout, "host=%s (%s) transport=%s rtt=%dms hc=%v terminals=%d tea=%d role=%s version=%s\n",
		info.Hostname, info.HostID, st.Transport, st.RTTMs,
		info.HCConnected, info.TerminalCount, info.TeaCount, firstNonEmpty(info.Role, "admin"), info.Version)
	if names := availableAgentNames(info.AvailableAgents); len(names) > 0 {
		fmt.Fprintf(stdio.Stdout, "agents=%s\n", strings.Join(names, ","))
	}
	return ExitOK
}

func availableAgentNames(caps []proto.AgentCapability) []string {
	var names []string
	for _, a := range caps {
		if a.Available {
			names = append(names, a.Name)
		}
	}
	return names
}

func cmdHosts(g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["hosts"])
		return ExitOK
	}
	fs := newSubFlagSet("hosts", &g, stdio.Stderr)
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) > 0 {
		if err == nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc hosts: unexpected argument %q\n", pos[0])
		}
		return ExitUsage
	}
	known := loadKnownHosts(stdio)
	pub := make([]hostclient.PublicHostProfile, 0, len(known))
	for _, p := range known {
		pub = append(pub, p.Public())
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, map[string]any{"hosts": pub})
	}
	printHostsTable(pub, stdio)
	return ExitOK
}

func printHostsTable(pub []hostclient.PublicHostProfile, stdio IO) {
	if len(pub) == 0 {
		fmt.Fprintln(stdio.Stderr, "No hosts configured. Set TEA_HC_PAIR_URI or run 'tea-hc host add <name> --uri-stdin'.")
		return
	}
	tw := tabwriter.NewWriter(stdio.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tENDPOINT")
	for _, h := range pub {
		ep := h.RelayURL
		if h.IsLocal && h.LocalURL != "" {
			ep = h.LocalURL
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", h.ID, h.Name, ep)
	}
	_ = tw.Flush()
}

func cmdHost(g globalOpts, args []string, stdio IO) int {
	if len(args) == 0 || hasHelpFlag(args[:1]) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["host"])
		return ExitOK
	}
	switch args[0] {
	case "add":
		return cmdHostAdd(g, args[1:], stdio)
	case "rm", "remove":
		return cmdHostRemove(g, args[1:], stdio)
	default:
		fmt.Fprintf(stdio.Stderr, "tea-hc host: unknown subcommand %q (expected add or rm)\n", args[0])
		return ExitUsage
	}
}

func cmdHostAdd(g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["host"])
		return ExitOK
	}
	fs := newSubFlagSet("host add", &g, stdio.Stderr)
	overwrite := fs.Bool("overwrite", false, "replace existing host profile with the same alias")
	force := fs.Bool("force", false, "alias for --overwrite")
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return ExitUsage
	}
	name := strings.TrimSpace(strings.Join(pos, " "))
	if name == "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc host add: host alias required (e.g. tea-hc host add devbox --uri-stdin)")
		return ExitUsage
	}
	if strings.EqualFold(name, "local") {
		fmt.Fprintln(stdio.Stderr, "tea-hc host add: alias \"local\" is reserved for the auto-discovered local daemon")
		return ExitUsage
	}
	rawURI, _, code, err := readURIInput(stdio, g)
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc host add: %v\n", err)
		return code
	}
	if rawURI == "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc host add: pairing URI required via --uri-stdin, --uri, or TEA_HC_PAIR_URI")
		return ExitUsage
	}
	return saveAddedHost(g, name, rawURI, *overwrite || *force, stdio)
}

func sameHostProfileEndpoint(a, b hostclient.HostProfile) bool {
	return a.RelayURL == b.RelayURL && a.LANURL == b.LANURL && a.ConnectCode == b.ConnectCode
}

func saveAddedHost(g globalOpts, name, rawURI string, overwrite bool, stdio IO) int {
	prof, err := hostclient.ProfileFromPairingURI(name, rawURI)
	if err != nil {
		fmt.Fprintln(stdio.Stderr, "tea-hc host add: invalid pairing URI (expected tea-hc://connect?u=...&k=...)")
		return ExitUsage
	}
	store := hostclient.NewProfileStore(stdio.ProfilesPath)
	list, err := store.Load()
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc host add: load hosts.json: %v\n", err)
		return ExitError
	}
	replaced := false
	for i := range list {
		if strings.EqualFold(list[i].Name, name) {
			if sameHostProfileEndpoint(list[i], prof) {
				prof = list[i]
				replaced = true
				break
			}
			if !overwrite {
				ep := firstNonEmpty(sanitizeEndpoint(list[i].RelayURL), sanitizeEndpoint(list[i].LANURL))
				fmt.Fprintf(stdio.Stderr, "tea-hc host add: host alias %q already exists (endpoint=%s); pick a distinct alias or re-run with --overwrite to replace it\n", list[i].Name, ep)
				return ExitUsage
			}
			prof.ID = list[i].ID
			list[i] = prof
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, prof)
	}
	if err := store.Save(list); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc host add: save hosts.json: %v\n", err)
		return ExitError
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, prof.Public())
	}
	fmt.Fprintln(stdio.Stdout, prof.ID)
	return ExitOK
}

func cmdHostRemove(g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["host"])
		return ExitOK
	}
	target, code := parseHostRemoveArgs(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	store := hostclient.NewProfileStore(stdio.ProfilesPath)
	list, err := store.Load()
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc host rm: load hosts.json: %v\n", err)
		return ExitError
	}
	next, removedID := removeHostProfile(list, target)
	if removedID == "" {
		fmt.Fprintf(stdio.Stderr, "tea-hc host rm: host %q not found\n", target)
		return ExitError
	}
	if err := store.Save(next); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc host rm: save hosts.json: %v\n", err)
		return ExitError
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, map[string]any{"removed": removedID})
	}
	fmt.Fprintln(stdio.Stdout, removedID)
	return ExitOK
}

func parseHostRemoveArgs(g *globalOpts, args []string, stdio IO) (string, int) {
	fs := newSubFlagSet("host rm", g, stdio.Stderr)
	yes := fs.Bool("yes", false, "confirm removing saved host profile")
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return "", ExitUsage
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc host rm: single host ID or name required")
		return "", ExitUsage
	}
	target := strings.TrimSpace(pos[0])
	if target == "local" {
		fmt.Fprintln(stdio.Stderr, "tea-hc host rm: cannot remove auto-discovered local host")
		return "", ExitUsage
	}
	if !*yes {
		fmt.Fprintf(stdio.Stderr, "tea-hc host rm: refusing to remove host %q without --yes\n", target)
		return "", ExitUsage
	}
	return target, ExitOK
}

func removeHostProfile(list []hostclient.HostProfile, target string) ([]hostclient.HostProfile, string) {
	next := make([]hostclient.HostProfile, 0, len(list))
	removedID := ""
	for _, p := range list {
		if removedID == "" && (p.ID == target || strings.EqualFold(p.Name, target)) {
			removedID = p.ID
			continue
		}
		next = append(next, p)
	}
	return next, removedID
}

func hasHelpFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-h" || a == "--help" {
			return true
		}
	}
	return false
}
