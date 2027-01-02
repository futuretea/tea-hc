package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/proto"
)

func writeFakeBin(t *testing.T, dir, name, script string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nset -eu\n"+script+"\n"), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
	return p
}

func TestCodexAdapterJSONLAndResume(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBin(t, dir, "codex", `
PROMPT="$(cat)"
if [ "$1" = "exec" ] && [ "$2" = "resume" ]; then
  printf '{"type":"thread.started","thread_id":"%s"}\n' "$5"
  printf '{"type":"item.completed","item":{"type":"agent_message","text":"resumed:%s:%s"}}\n' "$5" "$PROMPT"
else
  printf '{"type":"thread.started","thread_id":"th-101"}\n'
  printf '{"type":"item.completed","item":{"type":"agent_message","text":"fresh:%s"}}\n' "$PROMPT"
fi
`)
	reg := NewRegistry(newCodexAdapter(bin))
	ctx := context.Background()

	res, err := reg.Run(ctx, proto.AgentAskParams{Agent: "codex", Prompt: "hello", Cwd: dir})
	if err != nil {
		t.Fatalf("fresh codex run: %v", err)
	}
	if res.Status != "settled" || res.SessionID != "th-101" || res.Reply != "fresh:hello" || !res.Kept || res.ApprovalSupported {
		t.Fatalf("unexpected codex result: %+v", res)
	}

	res2, err := reg.Run(ctx, proto.AgentAskParams{Agent: "codex", Prompt: "follow up", Cwd: dir, SessionID: "th-101"})
	if err != nil {
		t.Fatalf("resume codex run: %v", err)
	}
	if res2.Status != "settled" || res2.SessionID != "th-101" || res2.Reply != "resumed:th-101:follow up" {
		t.Fatalf("unexpected codex resume result: %+v", res2)
	}
}

func TestKimiAgyClaudeAndACPXAdapters(t *testing.T) {
	dir := t.TempDir()
	kimiBin := writeFakeBin(t, dir, "kimi", `
printf '{"session_id":"km-9","role":"assistant","content":[{"type":"text","text":"kimi ok"}]}\n'
`)
	agyBin := writeFakeBin(t, dir, "agy", `
printf '{"conversationId":"conv-7","result":"agy ok"}\n'
`)
	claudeBin := writeFakeBin(t, dir, "claude", `
cat >/dev/null
printf '{"session_id":"cl-3","result":"","permission_denials":[{"tool":"Bash"}]}\n'
`)
	acpxBin := writeFakeBin(t, dir, "acpx", `
PROMPT="$(cat)"
printf '{"sessionId":"acp-1","role":"assistant","text":"acpx:%s"}\n' "$PROMPT"
`)

	reg := NewRegistry(
		newKimiAdapter(kimiBin),
		newAgyAdapter(agyBin),
		newClaudeAdapter(claudeBin),
		newACPXAdapter(acpxBin),
	)
	ctx := context.Background()

	kRes, err := reg.Run(ctx, proto.AgentAskParams{Agent: "kimi", Prompt: "check", Cwd: dir})
	if err != nil || kRes.Status != "settled" || kRes.SessionID != "km-9" || kRes.Reply != "kimi ok" {
		t.Fatalf("unexpected kimi result: res=%+v err=%v", kRes, err)
	}

	aRes, err := reg.Run(ctx, proto.AgentAskParams{Agent: "agy", Prompt: "check", Cwd: dir})
	if err != nil || aRes.Status != "settled" || aRes.SessionID != "conv-7" || aRes.Reply != "agy ok" {
		t.Fatalf("unexpected agy result: res=%+v err=%v", aRes, err)
	}

	cRes, err := reg.Run(ctx, proto.AgentAskParams{Agent: "claude", Prompt: "run rm", Cwd: dir})
	if err != nil || cRes.Status != "pending_interaction" || cRes.SessionID != "cl-3" || cRes.PendingDetail == "" {
		t.Fatalf("expected claude permission_denials -> pending_interaction, got res=%+v err=%v", cRes, err)
	}

	acpRes, err := reg.Run(ctx, proto.AgentAskParams{Agent: "acp:codex", Prompt: "hi", Cwd: dir})
	if err != nil || acpRes.Status != "settled" || acpRes.SessionID != "acp-1" || acpRes.Reply != "acpx:hi" || acpRes.Protocol != "acp" {
		t.Fatalf("unexpected acpx result: res=%+v err=%v", acpRes, err)
	}

	if _, err := reg.Run(ctx, proto.AgentAskParams{Agent: "acp:evil", Prompt: "hi"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for disallowed acp subagent, got %v", err)
	}
}

func TestAgentValidationAndTimeoutCancellation(t *testing.T) {
	dir := t.TempDir()
	slowBin := writeFakeBin(t, dir, "codex", `
sleep 10
`)
	reg := NewRegistry(newCodexAdapter(slowBin))

	for _, bad := range []proto.AgentAskParams{
		{Agent: "codex", Prompt: "   "},
		{Agent: "codex", Prompt: "hi", SessionID: "--dangerously-bypass"},
		{Agent: "codex", Prompt: "hi", Model: "-evil"},
		{Agent: "codex", Prompt: "hi", Cwd: "-bad"},
	} {
		if _, err := reg.Run(context.Background(), bad); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for %+v, got %v", bad, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := reg.Run(ctx, proto.AgentAskParams{Agent: "codex", Prompt: "hang", Cwd: dir})
	if err != nil {
		t.Fatalf("expected structured timeout result, got error: %v", err)
	}
	if res.Status != "timed_out" || !strings.Contains(res.Error, "timed out") {
		t.Fatalf("expected timed_out status, got %+v", res)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("expected process group to be killed promptly, took %s", time.Since(start))
	}
}

func TestAgentSecurityReviewRegressions(t *testing.T) {
	dir := t.TempDir()
	// P1-1: Sub-second and huge TimeoutSec must clamp safely (never 0s or negative int overflow).
	agyBin := writeFakeBin(t, dir, "agy", `
printf '{"conversationId":"c1","result":"args:%s"}\n' "$*"
`)
	// P1-2: Exit-0 process emitting turn.failed / JSON error MUST return status="error", never "settled".
	codexFailBin := writeFakeBin(t, dir, "codex", `
cat >/dev/null
printf '{"type":"thread.started","thread_id":"th-err"}\n'
printf '{"type":"turn.failed","error":{"message":"rate limit exceeded"}}\n'
`)
	kimiFailBin := writeFakeBin(t, dir, "kimi", `
printf '{"session_id":"km-err","error":{"message":"quota exhausted"}}\n'
`)
	reg := NewRegistry(
		newAgyAdapter(agyBin),
		newCodexAdapter(codexFailBin),
		newKimiAdapter(kimiFailBin),
	)

	rSmall, err := reg.Run(context.Background(), proto.AgentAskParams{Agent: "agy", Prompt: "hi", TimeoutSec: 0.4})
	if err != nil || !strings.Contains(rSmall.Reply, "--output-format json --print-timeout 1s --print=hi") {
		t.Fatalf("expected agy flag order & sub-second timeout clamp to 1s, got res=%+v err=%v", rSmall, err)
	}
	rHuge, err := reg.Run(context.Background(), proto.AgentAskParams{Agent: "agy", Prompt: "hi", TimeoutSec: 1e20})
	if err != nil || !strings.Contains(rHuge.Reply, "--output-format json --print-timeout 295s --print=hi") {
		t.Fatalf("expected huge timeout to clamp to 295s without overflow, got res=%+v err=%v", rHuge, err)
	}

	rCodex, err := reg.Run(context.Background(), proto.AgentAskParams{Agent: "codex", Prompt: "hi"})
	if err != nil || rCodex.Status != "error" || !strings.Contains(rCodex.Error, "rate limit") {
		t.Fatalf("expected codex exit-0 turn.failed -> status=error, got res=%+v err=%v", rCodex, err)
	}
	rKimi, err := reg.Run(context.Background(), proto.AgentAskParams{Agent: "kimi", Prompt: "hi"})
	if err != nil || rKimi.Status != "error" || !strings.Contains(rKimi.Error, "quota exhausted") {
		t.Fatalf("expected kimi exit-0 JSON error -> status=error, got res=%+v err=%v", rKimi, err)
	}

	// P2-1: UTF-8 rune-safe truncation must not corrupt multibyte runes.
	trunc := truncateUTF8Prefix("你好世界abc", 7, "...")
	if trunc != "你好..." {
		t.Fatalf("expected rune-safe prefix truncation %q, got %q", "你好...", trunc)
	}
}
