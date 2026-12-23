---
name: status
description: Read-only check of which Codex, Claude, Antigravity CLI, or omp conversations Rex will resume after a restart, and why it would skip one.
---

Do not infer account identity from home directories, process arguments, shell
startup files, credentials, or environment dumps.

Run these read-only commands:

- `rex config check`: the resume rules must include `rexurrect-launch`.
- `rex block ls`: the panes of the session.
- `rex block call -b BLOCK program_resume_records` for each pane that runs an
  agent.

Report which panes have a record that is both `chosen` and `trusted`, with its
agent type, command, and conversation. Explain the others:

- No record: the agent was started without `rexurrect-launch`, its hook is not
  trusted yet, or it has not had its first turn (agy and omp report only then).
- `untrusted_reason` is `no_rule`: the rule from `rex/init.lua` is missing, or
  the agent was started without the launcher and Rex's own rule for it is off.
- The command does not name the account the user expected: the wrapper passes
  the wrong second argument to `rexurrect-launch`.

A record does not prove a login, model access, or that a conversation will
resume. Do not expose unrelated conversation identifiers in a broad summary. Do
not send input, change the configuration or hook trust, or restart Rex as part
of this read-only skill.
