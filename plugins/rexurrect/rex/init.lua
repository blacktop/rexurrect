-- rexurrect: resume Claude Code, Codex, agy and omp after a Rex server restart.
-- Copy this rule into ~/.config/rex/init.lua, then run `rex config reload`.
--
-- rexurrect-launch reports this command for the agent it runs. The words are
-- the agent, the command you typed, the conversation, and its model and effort
-- ("_" when unknown). Rex's own rules still cover agents started without it.
rex.set("resume.trust.rexurrect-launch", {
  command = {
    "rexurrect-launch", "resume", { "claude", "codex", "agy", "omp" },
    rex.match.name, rex.match.uuid, rex.match.name, rex.match.name,
  },
})
