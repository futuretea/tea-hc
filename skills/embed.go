package skills

import _ "embed"

// SkillMarkdown holds the canonical Agent Skill (SKILL.md) for tea-hc,
// shared between skills/tea-hc/SKILL.md and `tea-hc --skill`.
//
//go:embed tea-hc/SKILL.md
var SkillMarkdown string
