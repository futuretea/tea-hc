package daemon

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/notify"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/internal/teabridge"
)

func (d *Daemon) onTeaBind(snap teabridge.SessionSnapshot) {
	if item := d.buildSingleSession(snap.Key); item != nil {
		d.broadcastScopedEvent("session.upsert", item.Cwd, item)
	}
}

func (d *Daemon) onTeaUnbind(key string) {
	d.notifySessionInteractionUnbound(key)
	if d.tasks != nil {
		d.tasks.OnTeaDisconnected(key)
	}
	if item := d.buildSingleSession(key); item != nil {
		// Terminal still exists in hc -> gracefully degrades to TerminalOnly.
		d.broadcastScopedEvent("session.upsert", item.Cwd, item)
		return
	}
	d.broadcastScopedEvent("session.removed", "", map[string]any{"sessionId": key})
}

func (d *Daemon) onTeaEvent(ev teabridge.Event) {
	if d.tasks != nil {
		d.tasks.OnTeaEvent(ev.Key, ev.Type, ev.Payload)
	}
	switch ev.Type {
	case "session_meta", "agent_state":
		d.broadcastUpsert(ev.Key)
	case "message_block_update":
		d.broadcastSessionPayload("chat.block_update", ev.Key, ev.Payload)
	case "tool_event":
		d.broadcastSessionPayload("chat.tool_event", ev.Key, ev.Payload)
	case "turn_settled":
		d.broadcastUpsert(ev.Key)
		d.broadcastSessionPayload("chat.settled", ev.Key, ev.Payload)
		d.dispatchNotifyAsync(notify.Event{
			Kind:      "turn.settled",
			SessionID: ev.Key,
			Summary:   extractSettledSummary(ev.Payload),
			Timestamp: time.Now().UTC(),
		})
	case "interaction_open":
		d.broadcastUpsert(ev.Key)
		d.broadcastSessionPayload("interaction.open", ev.Key, ev.Payload)
		reqID, title := extractInteractionMeta(ev.Payload)
		d.dispatchNotifyAsync(notify.Event{
			Kind:      "interaction.open",
			SessionID: ev.Key,
			Title:     title,
			RequestID: reqID,
			Timestamp: time.Now().UTC(),
		})
	case "interaction_closed":
		reqID, reason := extractInteractionClosedMeta(ev.Payload)
		d.notifyInteractionClosed(ev.Key, reqID, reason)
		d.broadcastUpsert(ev.Key)
		d.broadcastSessionPayload("interaction.closed", ev.Key, ev.Payload)
	}
}

func (d *Daemon) broadcastUpsert(key string) {
	if item := d.buildSingleSession(key); item != nil {
		d.broadcastScopedEvent("session.upsert", item.Cwd, item)
	}
}

func (d *Daemon) broadcastSessionPayload(eventName, sessionID string, payload json.RawMessage) {
	cwd, _ := d.lookupSessionCwd(sessionID)
	d.broadcastScopedEvent(eventName, cwd, map[string]any{
		"sessionId": sessionID,
		"payload":   payload,
	})
}

func (d *Daemon) dispatchNotifyAsync(ev notify.Event) {
	if _, isNoop := d.sink.(notify.NoopSink); isNoop {
		return
	}
	go func() {
		nctx, cancel := context.WithTimeout(d.ctx, 5*time.Second)
		defer cancel()
		if err := d.sink.Notify(nctx, ev); err != nil {
			d.log.Warn("notify sink error", "kind", ev.Kind, "err", err)
		}
	}()
}

func (d *Daemon) buildSingleSession(key string) *proto.SessionItem {
	teaSnap, hasTea := d.bridge.Get(key)
	var term hcclient.Terminal
	hasTerm := false
	if strings.HasPrefix(key, "hc:") {
		addr := strings.TrimPrefix(key, "hc:")
		d.projMu.RLock()
		term, hasTerm = d.terminals[addr]
		d.projMu.RUnlock()
	}
	if !hasTerm && !hasTea {
		return nil
	}
	item := mergeSessionItem(key, term, hasTerm, teaSnap, hasTea)
	return &item
}

func (d *Daemon) buildSessionsSnapshot() []proto.SessionItem {
	d.projMu.RLock()
	termsCopy := make(map[string]hcclient.Terminal, len(d.terminals))
	for k, v := range d.terminals {
		termsCopy[k] = v
	}
	d.projMu.RUnlock()

	teaList := d.bridge.Sessions()
	teaByKey := make(map[string]teabridge.SessionSnapshot, len(teaList))
	for _, s := range teaList {
		teaByKey[s.Key] = s
	}

	seen := make(map[string]struct{}, len(termsCopy)+len(teaByKey))
	out := make([]proto.SessionItem, 0, len(termsCopy)+len(teaByKey))
	for addr, t := range termsCopy {
		key := "hc:" + addr
		seen[key] = struct{}{}
		ts, ok := teaByKey[key]
		out = append(out, mergeSessionItem(key, t, true, ts, ok))
	}
	for key, ts := range teaByKey {
		if _, ok := seen[key]; ok {
			continue
		}
		out = append(out, mergeSessionItem(key, hcclient.Terminal{}, false, ts, true))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TeaBound != out[j].TeaBound {
			return out[i].TeaBound
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func mergeSessionItem(key string, term hcclient.Terminal, hasTerm bool, tea teabridge.SessionSnapshot, hasTea bool) proto.SessionItem {
	item := proto.SessionItem{
		ID:       key,
		Kind:     "terminal",
		Status:   "idle",
		HasPTY:   hasTerm,
		TeaBound: hasTea,
	}
	if hasTerm {
		applyTerminalFields(&item, term)
	}
	if hasTea {
		applyTeaFields(&item, tea)
	}
	return item
}

func applyTerminalFields(item *proto.SessionItem, term hcclient.Terminal) {
	item.HCTerminalID = term.Address
	item.Title = term.Title
	if item.Title == "" && term.Name != nil {
		item.Title = *term.Name
	}
	if item.Title == "" {
		item.Title = term.Address
	}
	item.Cwd = term.Cwd
	item.Cols = term.Cols
	item.Rows = term.Rows
	item.Keep = term.Keep
	item.HCStatus = toProtoTerminalStatus(term.ParsedStatus())
	if term.State == "finished" || term.State == "lost" || term.ExitCode != nil || term.Signal != nil || term.FinishedMs != nil {
		item.Status = "exited"
	} else {
		item.Status = normalizeHCStatusState(item.HCStatus)
	}
}

func applyTeaFields(item *proto.SessionItem, tea teabridge.SessionSnapshot) {
	item.Kind = "tea"
	item.SessionID = tea.SessionID
	item.SessionFile = tea.SessionFile
	item.SessionName = tea.SessionName
	item.LeafID = tea.LeafID
	item.Model = tea.Model
	item.ThinkingLevel = tea.ThinkingLevel
	item.PendingInteractions = tea.PendingInteractions
	if tea.Cwd != "" {
		item.Cwd = tea.Cwd
	}
	if tea.SessionName != "" {
		item.Title = tea.SessionName
	} else if item.Title == "" {
		item.Title = "tea (" + tea.SessionID + ")"
	}
	if tea.Status != "" {
		item.Status = tea.Status
	}
	if len(tea.PendingInteractions) > 0 {
		item.Status = "blocked"
	}
}

func (d *Daemon) snapshotClients() []*clientSession {
	d.clientsMu.RLock()
	targets := make([]*clientSession, 0, len(d.clients))
	for _, cs := range d.clients {
		targets = append(targets, cs)
	}
	d.clientsMu.RUnlock()
	return targets
}

func (d *Daemon) broadcastSessionsSnapshot() {
	items := d.buildSessionsSnapshot()
	seq := d.eventSeq.Add(1)
	now := time.Now()
	for _, cs := range d.snapshotClients() {
		if !d.isSessionAuthorized(cs, now) {
			d.removeClientSessionIfSame(cs.id, cs)
			continue
		}
		raw, err := json.Marshal(map[string]any{"sessions": filterSessionsForPolicy(items, cs.policy)})
		if err != nil {
			continue
		}
		_ = cs.sendJSON(d.ctx, proto.Envelope{
			Type:  "evt",
			Event: "sessions.snapshot",
			Seq:   seq,
			Data:  raw,
		})
	}
}

func (d *Daemon) broadcastScopedEvent(eventName, sessionCwd string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	env := proto.Envelope{
		Type:  "evt",
		Event: eventName,
		Seq:   d.eventSeq.Add(1),
		Data:  raw,
	}
	now := time.Now()
	for _, cs := range d.snapshotClients() {
		if !d.isSessionAuthorized(cs, now) {
			d.removeClientSessionIfSame(cs.id, cs)
			continue
		}
		if !cs.policy.AllowsCwd(sessionCwd) {
			continue
		}
		_ = cs.sendJSON(d.ctx, env)
	}
}

func (d *Daemon) broadcastEvent(eventName string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	env := proto.Envelope{
		Type:  "evt",
		Event: eventName,
		Seq:   d.eventSeq.Add(1),
		Data:  raw,
	}
	now := time.Now()
	for _, cs := range d.snapshotClients() {
		if !d.isSessionAuthorized(cs, now) {
			d.removeClientSessionIfSame(cs.id, cs)
			continue
		}
		_ = cs.sendJSON(d.ctx, env)
	}
}

func (d *Daemon) replaceTerminals(terms []hcclient.Terminal) {
	d.projMu.Lock()
	d.terminals = make(map[string]hcclient.Terminal, len(terms))
	for _, t := range terms {
		d.terminals[t.Address] = t
	}
	d.projMu.Unlock()
	d.pruneSessionOwners(terms)
	if d.tasks != nil {
		d.tasks.OnHerdrSnapshot(terms)
	}
}

func resolveEventAddress(ev hcclient.EventNotification) string {
	if strings.TrimSpace(ev.Address) != "" {
		return strings.TrimSpace(ev.Address)
	}
	if ev.Terminal != nil {
		return strings.TrimSpace(ev.Terminal.Address)
	}
	return ""
}

func (d *Daemon) applyHCEvent(ev hcclient.EventNotification) {
	switch ev.Kind {
	case "missed":
		d.replaceTerminals(ev.Terminals)
		d.broadcastSessionsSnapshot()
	case "removed":
		d.applyHCTerminalRemoved(ev)
	case "lost":
		d.applyHCTerminalLost(ev)
	case "doc":
		return
	default:
		d.applyHCTerminalUpdate(ev)
	}
}

func (d *Daemon) applyHCTerminalLost(ev hcclient.EventNotification) {
	addr := resolveEventAddress(ev)
	if addr == "" {
		return
	}
	d.projMu.RLock()
	cur, ok := d.terminals[addr]
	d.projMu.RUnlock()
	if !ok || !cur.Keep {
		d.applyHCTerminalRemoved(ev)
		return
	}
	d.applyHCTerminalUpdate(ev)
}

func (d *Daemon) applyHCTerminalRemoved(ev hcclient.EventNotification) {
	addr := resolveEventAddress(ev)
	if addr == "" {
		return
	}
	d.projMu.Lock()
	prev, hadPrev := d.terminals[addr]
	delete(d.terminals, addr)
	d.projMu.Unlock()
	if d.tasks != nil {
		d.tasks.OnHerdrEvent(ev, prev, hadPrev)
	}
	key := "hc:" + addr
	d.clearSessionOwner(key)
	removedCwd := prev.Cwd
	if strings.TrimSpace(removedCwd) == "" && ev.Terminal != nil {
		removedCwd = ev.Terminal.Cwd
	}
	if _, hasTea := d.bridge.Get(key); !hasTea {
		d.broadcastScopedEvent("session.removed", removedCwd, map[string]any{"sessionId": key})
		return
	}
	d.broadcastUpsert(key)
}

func (d *Daemon) applyHCTerminalUpdate(ev hcclient.EventNotification) {
	if ev.Terminal != nil && ev.Terminal.Address != "" {
		d.projMu.Lock()
		d.terminals[ev.Terminal.Address] = *ev.Terminal
		d.projMu.Unlock()
		d.forwardHerdrTaskEvent(ev, *ev.Terminal, true)
		d.broadcastUpsert("hc:" + ev.Terminal.Address)
		return
	}
	addr := resolveEventAddress(ev)
	if addr == "" {
		return
	}
	cur, changed, becameBlocked := d.mutateTerminalDelta(addr, ev)
	if !changed {
		return
	}
	d.forwardHerdrTaskEvent(ev, cur, true)
	key := "hc:" + addr
	d.broadcastUpsert(key)
	if becameBlocked {
		d.notifyHCTerminalBlocked(key, cur.ParsedStatus())
	}
}

func (d *Daemon) mutateTerminalDelta(addr string, ev hcclient.EventNotification) (hcclient.Terminal, bool, bool) {
	d.projMu.Lock()
	defer d.projMu.Unlock()
	cur, ok := d.terminals[addr]
	if !ok {
		return hcclient.Terminal{}, false, false
	}
	wasBlocked := isHCStatusBlocked(cur.ParsedStatus())
	changed := cur.ApplyEventDelta(ev.Kind, ev.Data)
	if changed {
		d.terminals[addr] = cur
	}
	return cur, changed, changed && !wasBlocked && isHCStatusBlocked(cur.ParsedStatus())
}

func (d *Daemon) forwardHerdrTaskEvent(ev hcclient.EventNotification, term hcclient.Terminal, hasTerm bool) {
	if d.tasks != nil {
		d.tasks.OnHerdrEvent(ev, term, hasTerm)
	}
}
