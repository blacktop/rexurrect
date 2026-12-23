#!/bin/sh
set -eu

# rexurrect-launch grants ownership explicitly: RR_HOST names the agent type.
# Never infer an account from a home directory or process arguments.
case "${1-}:${RR_HOST:-}" in
codex:codex | claude:claude)
	# The manifests filter events and sources per host. A Claude subagent has an
	# agent_id and never owns the pane.
	rr_filter='select(.hook_event_name == "SessionStart" and (.agent_id // "") == "")
		| "\(.session_id) \(.model // "")"'
	;;
agy:agy)
	# agy fires no SessionStart on a resume, so the first model call of each
	# turn reports instead. Subagents never carry a user prompt. Every payload
	# repeats the whole prompt, so jq reads it unbounded and returns only the
	# two short fields.
	rr_filter='select(.hookEventName == "PreInvocation" and .invocationNum == 0
		and (.lastUserInput | type == "string" and . != ""))
		| "\(.conversationId) \(.modelName // "")"'
	;;
*) exit 0 ;;
esac
# Agent tool shells carry CODEX_THREAD_ID, CLAUDECODE or
# ANTIGRAVITY_CONVERSATION_ID. Claude and agy also set their own marker in
# their hooks, so a hook treats only the other agents' markers as nesting.
[ -z "${CODEX_THREAD_ID:-}" ] || exit 0
[ "$1" = claude ] || [ -z "${CLAUDECODE:-}" ] || exit 0
[ "$1" = agy ] || [ -z "${ANTIGRAVITY_CONVERSATION_ID:-}" ] || exit 0
# rexurrect-launch opened no pipe when Rex set no token.
[ -p "${RR_PIPE:-}" ] || exit 0

rr_line=$(jq -r "$rr_filter")
[ -n "$rr_line" ] || exit 0
if [ "$1" = claude ] && [ -n "${CLAUDE_ENV_FILE:-}" ]; then
	# Later tool shells must not inherit this root session's ownership.
	rr_marker="export RR_HOST=''"
	if ! grep -qxF "$rr_marker" "$CLAUDE_ENV_FILE" 2>/dev/null; then
		printf '%s\n' "$rr_marker" >>"$CLAUDE_ENV_FILE"
	fi
fi
# The launcher checks the words. Opened for reading too, so a launcher that is
# gone cannot block the agent.
printf '%s\n' "$rr_line" 1<>"$RR_PIPE"
