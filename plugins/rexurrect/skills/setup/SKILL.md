---
name: setup
description: Configure the rexurrect plugin so Rex resumes Codex, Claude Code, Antigravity CLI, or omp conversations after a restart, preserving the user's existing agent launch setup.
---

Help the user complete the integration described in [the package README](../../README.md).
Installing or enabling the plugin adds only the hooks: the launcher and the Lua
rule are separate steps.

1. Run `rex version` and `jq --version`. For Codex, confirm `codex --help` lists
   `--no-daemon`. Do not inspect credentials, shell startup files, agent home
   directories, or environment dumps to infer an account.
2. If the user is upgrading from version 0.3 (`rexurrect receipt list` shows
   entries), follow the README's upgrade order exactly.
3. Establish the user's shell and how they start each agent today: a plain
   executable on PATH, or a function that prepares an environment first.
   Preserve that setup and its argument vector. Do not invent launchers for
   agents the user does not run.
4. When the user authorizes shell integration, install
   `shell/rexurrect-launch` on PATH, then route the agents they use through it:
   `shell/rexurrect.sh` for bash or zsh, or the matching `shell/*.fish` files
   for fish. If a function for that agent already exists, replace only its final
   launch with the matching `rexurrect-launch` line and pass the function's own
   name as the second argument. If it removes secret variables from the
   environment, it must let `OSC7577_TOKEN` through. A different executable goes
   in `REXURRECT_CODEX`, `REXURRECT_CLAUDE`, `REXURRECT_OMP`, or `REXURRECT_AGY`,
   never into an edited copy of the launcher. omp also needs its extension.
5. Show the user the rule in `rex/init.lua` and add it to their Rex
   configuration only when they ask for it. `rex config check` must list
   `rexurrect-launch` before `rex config reload`.
6. Explain the hook review and trust flow. For Codex, start `codex --no-daemon`
   and review its hook through `/hooks`; a daemon-attached TUI does not list
   new hooks. Do not restart a shared daemon or change persistent account
   settings as part of setup. Migrating a thread still held by that daemon
   needs separate user direction. Preserve Rex's own hooks and unrelated
   entries. Never copy trust hashes or bypass hook trust. agy runs an installed
   plugin's hooks without a review step; `/hooks` in its TUI lists them.
7. Have the user launch a fresh conversation through the launcher in a Rex pane
   and send one prompt. Run the packaged `status` skill to verify the record,
   then confirm that quitting the agent removes it and that a nested agent does
   not change it.

Report what was actually installed, configured, trusted, and exercised. Do not
claim live recovery from static checks or from a record alone. Restart Rex only
when the user expressly authorizes that acceptance check.
