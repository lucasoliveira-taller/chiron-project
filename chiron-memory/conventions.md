# convention

A rule the codebase follows — naming, patterns, and where things live.

## Agent roles are mirrored between Claude Code and Cursor

What: AGENTS.md is the single source of project rules (CLAUDE.md only imports it via `@AGENTS.md`); each role exists twice, as a Claude Code subagent in .claude/agents/<role>.md and a Cursor rule in .cursor/rules/<role>.mdc with the same checklist · Why: work orders run on both Claude Code and Cursor (the Argus agent is Cursor-only), so a role edited in one place only makes the agents diverge · Where: AGENTS.md, .claude/agents/, .cursor/rules/ · Learned: when changing a role, edit both files; keep project rules in AGENTS.md, not in CLAUDE.md
