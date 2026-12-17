# rexurrect agent plugin

This package connects Codex, Claude Code, and Antigravity CLI lifecycle hooks,
and an omp extension, to rexurrect's explicit receipt store. A fresh conversation records
its own UUID and the command that launched it; a normal exit clears only the
matching receipt. After a Rex restart, rexurrect types that command's `resume`
form into the restored pane.

The plugin needs an installed `rexurrect` whose `receipt set` accepts `--host`
and `--command` (receipt store format 2) and finds the session from `--block`
alone, plus `rex` and `jq` on the hook's PATH. The hooks, the launcher and the
omp extension identify the pane by `REX_BLOCK` only: terminals of Rex
0.1.0-preview.23 and later no longer set `REX_SESSION`.
Interactive Codex needs `--no-daemon`, present since Codex CLI 0.163.0. Install
and configure rexurrect's automatic job separately. The plugin does not install
the binary, edit account configuration, or start or restart Rex.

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
and trust the two plugin hook definitions through `/hooks`; a TUI attached to
the shared daemon does not list newly installed hooks. In Claude Code, review
the enabled plugin and its hooks with `/plugin` and `/hooks`. agy runs an
enabled plugin's hooks without a review step; `/hooks` in its TUI lists them.
Do not copy trust hashes or bypass hook trust. If you previously configured a
manual rexurrect hook, remove only that entry so the same event is not
registered twice, and keep Rex's own integration hooks.

The `.codex-plugin/plugin.json` manifest selects `hooks/codex.json`, and the
Claude manifest selects `hooks/claude.json`. There is deliberately no default
`hooks/hooks.json`, which would register the wrong host's handlers. The
`.antigravity-plugin/plugin.json` manifest makes agy load the package as a
native plugin, which reads its hooks only from `hooks.json` at the package
root; Codex and Claude Code ignore that file. OpenAI
currently supports lifecycle hooks for manually installed plugins but excludes
them from its public plugin directory; distribute this package through a local
or repository marketplace until that policy changes.

## Give the root agent explicit ownership

A hook cannot tell which pane owns the conversation on its own, so the agent
has to be started through a small launcher. `shell/rexurrect-launch` is a
POSIX `sh` script that works from any shell. Install it on your PATH:

```sh
install -m 0755 /path/to/rexurrect/plugins/rexurrect/shell/rexurrect-launch "$HOME/.local/bin/"
```

Then make `codex`, `claude`, `omp`, and `agy` go through it. The function name is the
harness: it is what rexurrect types after a restart, so it must resolve in
your login shell.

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

Each file is one line per command: `rexurrect-launch codex codex "$@"`,
`rexurrect-launch claude claude "$@"`, `rexurrect-launch omp omp "$@"`, and
`rexurrect-launch agy agy "$@"`.
If you already wrap an agent in a function that sets up its environment, keep
that setup and replace only the final launch with the matching
`rexurrect-launch` line; pass the function's own
name as the second argument. Do not `exec` it: the launcher must regain control
to clear the receipt. Any bare command name works (letters, digits, `_`, `.`,
`-`, at most 64 bytes); the first argument, the agent type, decides the resume
syntax rexurrect types.

What the launcher does:

- Exports `RR_HOST` (the agent type), `RR_HARNESS` (the command name), and
  `RR_LAUNCHER_PID` (its own pid, so the agent can tell that it is the
  launcher's direct child) to the agent so the hooks can prove which pane owns
  the conversation. Any marker already present, even empty, means a launcher or
  agent session is above this one. Claude Code, Codex, and agy also identify
  their tool shells with `CLAUDECODE`, `CODEX_THREAD_ID`, and
  `ANTIGRAVITY_CONVERSATION_ID`. Such
  launches and launches outside a Rex pane (no `REX_BLOCK`) run the agent
  directly with all markers blank.
- Inside Rex, starts Codex with `--no-daemon`. The shared Codex app-server
  daemon outlives a pane, runs hooks with its own environment, and does not end
  a thread when the pane closes, so a daemon-attached session can never be
  registered to its pane. An explicit `--no-daemon` is not duplicated, and
  `codex agents`, `codex app-server`, and `codex remote-control` run unchanged
  (with or without global options before them) because they exist to talk to
  that daemon.
- Records `--model`/`-m` and `--effort` or `-c model_reasoning_effort=` from
  the arguments as defaults for the hook, because the hook payloads omit the
  effort and Claude's may omit the model. omp ignores both. The agy hook uses
  only the model, and only when its payload names none.
- After the agent exits with status 0, clears the pane's receipt registered
  under this command name with rexurrect's normal lock wait. The SessionEnd
  hook is a best-effort first attempt under its host's short deadline; this is
  the backstop.
- After the agent exits with any other status, says so and does not clear the
  receipt, so the next restart resumes the conversation again: a resume that
  failed before the network was up, or a killed agent, did not end the
  conversation on purpose.
- When the agent cannot be executed (its binary is missing or not
  executable, as during an update), says so, exits 127 and keeps the pane's
  receipt: no session ran, so the receipt still names what to resume.
- Preserves the arguments, the environment, and the exit status. A failed
  cleanup after a clean exit returns its own error.

To launch an executable that is not the PATH `codex`, `claude`, `omp`, or
`agy`, set `REXURRECT_CODEX`, `REXURRECT_CLAUDE`, `REXURRECT_OMP`, or
`REXURRECT_AGY` in the function
before calling the launcher. If rexurrect's automatic job uses a non-default
endpoint or state directory, export `REXURRECT_SERVER` and
`REXURRECT_STATE_DIR` there too. The
defaults are:

```text
unix://$HOME/Library/Application Support/rex/server.sock
$HOME/Library/Application Support/rexurrect
```

Do not set `RR_HOST`, `RR_HARNESS`, or `RR_LAUNCHER_PID` globally: they belong
to one foreground agent invocation. Concurrent foreground launches in the same
Rex block are not supported.

Foreground Codex sessions are not live tasks in the shared `codex agents`
view. Closing the session ends its local process; its saved conversation can
still be resumed by UUID. Codex refuses to reopen a thread that a running
daemon still holds and asks you to close it in the other app first; quitting
only the attached TUI can leave the thread open.

Codex registers startup, resume, clear, and fork events; a resumed interactive
thread may emit SessionStart only on its first turn, by which time restore has
already rebound its receipt. Compaction preserves the existing receipt. Claude
also refreshes its receipt on compaction. Claude subagents do not own the
parent terminal's receipt, and the Claude startup hook clears the ownership
markers in that session's tool shells through `CLAUDE_ENV_FILE`. Codex's
payload supplies its model but no effort, so replay uses the account's effort
default.

## Antigravity CLI

agy has no SessionEnd event, and it fires SessionStart for a new conversation
but not for a resumed one. Its hook therefore registers at the first model
call of every turn, the `PreInvocation` event with `invocationNum` 0 and a user
prompt. That covers a new conversation, a resume, `/clear`, and each later
turn, at the cost of one `rexurrect receipt set` call before the turn's first
model call. A subagent's turns carry no user prompt, so subagents leave the
pane's receipt alone. The hook waits at most 3 s for the state lock and always
answers agy with `{}`, so a failed registration never stops a turn; the next
turn registers again. The launcher clears the receipt after agy exits cleanly.

The receipt records agy's model ID, such as `gemini-4-neon-high`, which already
names the effort; agy refuses an `--effort` that differs from it, so no effort
is recorded. After a restart, rexurrect types
`agy --conversation <conversation-id> --model <model>`. rexurrect v0.3.8 and
earlier reject an agy receipt, so the hook registers nothing there and says so
on stderr.

## omp

omp registers through an extension instead of hooks, and takes ownership from
the launcher: define the `omp` function (`rexurrect.sh` or `omp.fish`), then
symlink or copy the extension into omp's extension directory:

```sh
ln -s /path/to/rexurrect/plugins/rexurrect/omp/rexurrect.ts "$HOME/.omp/agent/extensions/rexurrect.ts"
```

The interactive main session registers its receipt once the conversation is
saved to disk (after its first reply, and again whenever the session changes),
so a restart never resumes a conversation that does not exist. Only the process
the launcher started registers: subagents, `omp -p`, and any other omp that
inherits the pane, such as one started from an agent's tool shell or an
editor, never touch the receipt. On exit the extension aborts a registration
still waiting for the receipt lock and clears the receipt; the launcher clears
again after omp exits cleanly if that was missed. After a restart, rexurrect types
`omp --resume <session-id>`.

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
launcher. In another pane, list receipts with the same server and state
directory as the automatic job:

```sh
rexurrect receipt list --server "unix://$HOME/Library/Application Support/rex/server.sock" --state-dir "$HOME/Library/Application Support/rexurrect" --json
```

Check the Rex block, host, command, and conversation UUID. After a normal exit, the
matching receipt must disappear. Check that a nested agent command preserves
the enclosing receipt. A final recovery check requires a Rex restart that you
start yourself, followed by verification of the actual resumed conversations.
A complete layout journal alone does not establish successful agent login or
resumption. Never run `rexurrect restore` against an active live server as a
plugin setup test.

## Validate without installing

From the rexurrect checkout, run the package tests and the Claude Code and agy
strict validators:

```sh
go test ./internal/rex -run '^TestPlugin' -count=1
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
