# rexurrect agent plugin

After a Rex server restart, this package brings Codex, Claude Code, Antigravity
CLI and omp conversations back in their panes, through the command you started
them with. Rex does the work: it keeps the record and runs the command again.
The package adds the three parts Rex needs for that:

- `shell/rexurrect-launch` starts the agent, stays its parent, and tells Rex how
  to bring it back.
- The agent hooks (an extension for omp) tell the launcher which conversation
  is open.
- `rex/init.lua` is the rule that lets Rex run the launcher.

The `rexurrect` binary and its automatic job are not needed for this. The
package was tested with Rex 1.1.0-preview.3. It needs `jq` on the hook's PATH,
and Codex CLI 0.163.0 or later for `--no-daemon`. It does not edit account
configuration, and it does not start or restart Rex.

## Upgrade from 0.3

Version 0.3 recorded conversations as rexurrect receipts, and `rexurrect hook
lua` turned Rex's own `claude` and `codex` rules off. Switch in this order, so
that no conversation is lost or started twice:

1. Update the plugin in every account and replace the installed
   `rexurrect-launch`. Add the [Lua rule](#trust-the-launcher), and leave the
   two `rex.set("resume.trust.…", false)` lines in place.
2. Restart Rex soon after: agents that are still running keep the old launcher,
   which the new hooks do not report to. rexurrect resumes them from their
   receipts one last time, now through the new launcher.
3. [Check](#check-the-result) each agent pane. agy, and sometimes Codex, registers
   with Rex only at its next turn. As soon as Rex trusts a pane's record, clear
   the old receipt with `rexurrect receipt clear --block BLOCK`: a receipt left
   behind would bring back a conversation you have since closed. Then remove the
   two `false` lines.

## Install the plugin

The repository's `.claude-plugin/marketplace.json` is a shared catalog that
Codex and Claude Code can load. Add it from GitHub in your own terminal:

```sh
codex plugin marketplace add blacktop/rexurrect
codex plugin add rexurrect@rexurrect
```

For Claude Code, choose the installation scope you want:

```sh
claude plugin marketplace add blacktop/rexurrect
claude plugin install rexurrect@rexurrect --scope user
```

For local development, replace `blacktop/rexurrect` in the marketplace command
with the absolute path to your checkout.

The Antigravity CLI (`agy`) installs plugins from a folder. Point it at the
package in a checkout; it copies the folder, so run the command again after
updating the checkout:

```sh
agy plugin install /path/to/rexurrect/plugins/rexurrect
```

Hooks run only after you review them. In Codex, start `codex --no-daemon`
and trust the plugin's hook definition through `/hooks`; a TUI attached to
the shared daemon does not list newly installed hooks. In Claude Code, review
the enabled plugin and its hooks with `/plugin` and `/hooks`. agy runs an
enabled plugin's hooks without a review step; `/hooks` in its TUI lists them.
Do not copy trust hashes or bypass hook trust. Remove a rexurrect hook that you
configured by hand, and keep Rex's own integration hooks.

The `.codex-plugin/plugin.json` manifest selects `hooks/codex.json`, and the
Claude manifest selects `hooks/claude.json`. There is deliberately no default
`hooks/hooks.json`, which would register the wrong host's handlers. The
`.antigravity-plugin/plugin.json` manifest makes agy load the package as a
native plugin, which reads its hooks only from `hooks.json` at the package
root; Codex and Claude Code ignore that file. OpenAI
currently supports lifecycle hooks for manually installed plugins but excludes
them from its public plugin directory; distribute this package through a local
or repository marketplace until that policy changes.

## Trust the launcher

Rex runs a program again only if a rule in `init.lua` trusts its command. Copy
the rule from [`rex/init.lua`](rex/init.lua) into `~/.config/rex/init.lua`, then
load it:

```sh
rex config check
rex config reload
```

`rex config check` must list `rexurrect-launch` under the resume rules. Rex's
own `claude` and `codex` rules can stay on: they cover agents you start without
the launcher.

## Start agents through the launcher

Rex can only repeat a command, so an agent that needs an account, a token or
other setup has to come back through the function that provides it.
`shell/rexurrect-launch` is a POSIX `sh` script that works from any shell.
Install it on your PATH:

```sh
install -m 0755 /path/to/rexurrect/plugins/rexurrect/shell/rexurrect-launch "$HOME/.local/bin/"
```

Then make `codex`, `claude`, `omp`, and `agy` go through it.

bash or zsh (`~/.bashrc` or `~/.zshrc`):

```sh
. /path/to/rexurrect/plugins/rexurrect/shell/rexurrect.sh
```

fish (autoloaded functions):

```sh
cp /path/to/rexurrect/plugins/rexurrect/shell/codex.fish "$HOME/.config/fish/functions/"
cp /path/to/rexurrect/plugins/rexurrect/shell/claude.fish "$HOME/.config/fish/functions/"
cp /path/to/rexurrect/plugins/rexurrect/shell/omp.fish "$HOME/.config/fish/functions/"
cp /path/to/rexurrect/plugins/rexurrect/shell/agy.fish "$HOME/.config/fish/functions/"
```

Each file is one line per command, such as `rexurrect-launch codex codex "$@"`.
The first argument is the agent type. The second is the command to run again
after a restart: a function in your shell's configuration or an executable on
its PATH, made of letters, digits, `_`, `.`, and `-`.

If you already wrap an agent in a function that sets up its environment, keep
that setup, replace only the final launch with the matching `rexurrect-launch`
line, and pass the function's own name as the second argument. A wrapper that
removes secret variables from the environment must let `OSC7577_TOKEN` through.
Without that variable the launcher warns that Rex cannot resume the
conversation.

What the launcher does:

- Reports the conversation, its model, and its effort to Rex with the
  [Program Resume Protocol](https://www.superlogical.com/rex/docs/build/program-resume),
  and again whenever the agent switches to another conversation. Rex drops the
  record when the launcher exits, so an agent you quit stays gone.
- Keeps the terminal's `OSC7577_TOKEN` to itself. The agent, its hooks, and its
  tools get a private pipe (`RR_PIPE`) that can name a conversation and its
  model, and nothing else.
- Exports `RR_HOST` (the agent type) and `RR_LAUNCHER_PID` to the agent, so the
  hooks can tell which agent owns the pane. An `RR_HOST` already present, even
  empty, means a launcher or agent session is above this one. Claude Code,
  Codex, and agy also identify their tool shells with `CLAUDECODE`,
  `CODEX_THREAD_ID`, and `ANTIGRAVITY_CONVERSATION_ID`. Such launches, and
  launches outside a Rex pane or without a terminal, run the agent directly
  with a blank `RR_HOST`.
- Inside Rex, starts Codex with `--no-daemon`. The shared Codex app-server
  daemon outlives a pane and runs hooks with its own environment, so its
  sessions cannot be tied to a pane. An explicit `--no-daemon` is not
  duplicated, and `codex agents`, `codex app-server`, and
  `codex remote-control` run unchanged because they exist to talk to that
  daemon.
- Reads `--model` and `--effort` from the arguments, because the hook payloads
  omit the effort and Claude's may omit the model. A wrapper can preset
  `RR_MODEL` and `RR_EFFORT` to its account's defaults. omp ignores both, Codex
  restores the ones the conversation last used, and agy uses only the model.
- Preserves the arguments, the environment, and the exit status.

After a restart Rex runs `rexurrect-launch resume TYPE COMMAND CONVERSATION
MODEL EFFORT`. That starts your command with the agent's resume arguments, in
the first of `$SHELL`, fish, zsh and bash whose configuration defines it as a
function. A command that none of them defines runs in `$SHELL` from its PATH:

| Agent | Command that runs |
| --- | --- |
| `claude` | `COMMAND --resume ID --model M --effort E` |
| `codex` | `COMMAND resume ID` |
| `omp` | `COMMAND --resume ID` |
| `agy` | `COMMAND --conversation ID --model M` |

If the agent exits with an error, as when the network is not up yet, the
launcher says so and waits: Enter tries again, and Ctrl-C leaves a shell. Until
you press Ctrl-C, Rex keeps the record, so the next restart tries again too.

agy does not exit without a network: it shows its sign-in screen, although you
are signed in. So a resume, or a launch with `--conversation`, first waits with
`curl` until Google's sign-in server answers. Ctrl-C starts agy without waiting.

To launch an executable that is not the PATH `codex`, `claude`, `omp`, or
`agy`, set `REXURRECT_CODEX`, `REXURRECT_CLAUDE`, `REXURRECT_OMP`, or
`REXURRECT_AGY` in the function before calling the launcher. Do not set the
`RR_` variables globally: they belong to one agent.

Foreground Codex sessions are not live tasks in the shared `codex agents`
view. Closing the session ends its local process; its saved conversation can
still be resumed by UUID. Codex refuses to reopen a thread that a running
daemon still holds and asks you to close it in the other app first; quitting
only the attached TUI can leave the thread open.

Codex reports startup, resume, clear, and fork events. Claude also reports
compaction. Claude subagents never report, and the Claude hook blanks `RR_HOST`
in that session's tool shells through `CLAUDE_ENV_FILE`.

## Antigravity CLI

agy fires SessionStart for a new conversation but not for a resumed one. Its
hook therefore reports at the first model call of every turn, the
`PreInvocation` event with `invocationNum` 0 and a user prompt. That covers a
new conversation, a resume, `/clear`, and each later turn. A subagent's turns
carry no user prompt, so subagents never report. The hook always answers agy
with `{}`, so a failed report never stops a turn; the next turn reports again.

agy's model ID, such as `gemini-4-neon-high`, already names the effort, and agy
refuses an `--effort` that differs from it, so no effort is reported.

## omp

omp reports through an extension instead of hooks. Symlink or copy it into
omp's extension directory:

```sh
ln -s /path/to/rexurrect/plugins/rexurrect/omp/rexurrect.ts "$HOME/.omp/agent/extensions/rexurrect.ts"
```

The interactive main session reports once the conversation is saved to disk
(after its first reply, and again whenever the session changes), so a restart
never resumes a conversation that does not exist. Only the process the launcher
started reports: subagents, `omp -p`, and any other omp that inherits the pane,
such as one started from an agent's tool shell or an editor, never do.

## Record running commands

Independently of the agent hooks, the binary's own recorder (`eval
"$(rexurrect hook zsh)"` in `~/.zshrc`, or `rexurrect hook fish | source` in
`config.fish`) records the command a pane is running so a restart brings it
back typed at the prompt, never executed. It needs no plugin trust and no Rex
call; see
[Foreground commands](../../docs/compatibility.md#foreground-commands-s5).

## Check the result

Run the packaged `setup` skill for a guided installation or the `status` skill
for a read-only report. In a Rex pane, open a fresh conversation through the
launcher and send one prompt. From another pane, ask Rex what it keeps for the
first one:

```sh
rex block call -b BLOCK program_resume_records
```

The record whose `chosen` is true must also be `trusted`, and its `command` must
be `rexurrect-launch resume` with the right agent, command, and conversation.
After you quit the agent, the record must disappear. A final check needs a Rex
restart that you start yourself: every conversation must come back under the
account it belongs to.

## Validate without installing

From the rexurrect checkout, run the package tests and the Claude Code and agy
strict validators. The tests open terminals and a private Rex server, so run
them outside an agent sandbox:

```sh
go test ./internal/rex -run '^Test(Plugin|ProgramResume)' -count=1
claude plugin validate --strict plugins/rexurrect
claude plugin validate --strict .claude-plugin/marketplace.json
agy plugin validate --strict plugins/rexurrect
```

Codex can inspect the local catalog with temporary configuration overrides.
Replace the path below with the checkout's absolute path. This lists the package
without adding a marketplace or installing/enabling a plugin:

```sh
codex -c 'marketplaces.rexurrect.source_type="local"' -c 'marketplaces.rexurrect.source="/absolute/path/to/rexurrect"' plugin list --marketplace rexurrect --available --json
```

## References

- [OpenAI plugin package format](https://developers.openai.com/plugins/build/plugins)
- [Codex lifecycle hooks](https://learn.chatgpt.com/docs/hooks)
- [Codex CLI reference](https://learn.chatgpt.com/docs/cli/reference)
- [Claude plugin manifest](https://code.claude.com/docs/en/plugins/manifest-reference)
- [Claude lifecycle hooks](https://code.claude.com/docs/en/hooks)
- [Antigravity hooks](https://antigravity.google/docs/hooks/)
