#!/usr/bin/env bash
# The request behind the "Ask Claude" action; action.yml says why.
#
# Run by hand to see what would be sent, without a key:
#   SYSTEM_FILE=system.txt USER_FILE=user.txt DRY_RUN=1 \
#     bash .github/actions/ask-claude/ask.sh
set -u

out() { [ -z "${GITHUB_OUTPUT:-}" ] || echo "$1=$2" >> "$GITHUB_OUTPUT"; }
no() { echo "::warning::$1; no answer."; out answered false; exit 0; }

MODEL=${MODEL:-claude-haiku-5-5}
EFFORT=${EFFORT:-low}
MAX_TOKENS=${MAX_TOKENS:-6000}
MAX_INPUT_BYTES=${MAX_INPUT_BYTES:-200000}
ANSWER_FILE=${ANSWER_FILE:-claude-answer.md}
work=$(mktemp -d) || exit 1
trap 'rm -rf "$work"' EXIT
: > "$ANSWER_FILE"

[ -s "${SYSTEM_FILE:-}" ] || no "the system prompt file is missing or empty"
[ -s "${USER_FILE:-}" ] || no "the user message file is missing or empty"
size=$(($(wc -c < "$SYSTEM_FILE") + $(wc -c < "$USER_FILE")))
echo "input: $size bytes (cap $MAX_INPUT_BYTES), model $MODEL, effort $EFFORT, max_tokens $MAX_TOKENS"
[ "$size" -le "$MAX_INPUT_BYTES" ] || no "the input is $size bytes, over the cap of $MAX_INPUT_BYTES"

jq -n \
	--arg model "$MODEL" --arg effort "$EFFORT" --argjson max "$MAX_TOKENS" \
	--rawfile system "$SYSTEM_FILE" --rawfile user "$USER_FILE" \
	'{
		model: $model,
		max_tokens: $max,
		output_config: {effort: $effort},
		system: $system,
		messages: [{role: "user", content: $user}]
	}' > "$work/request.json" || no "could not build the request"

if [ -n "${DRY_RUN:-}" ]; then
	echo "dry run: request of $(wc -c < "$work/request.json") bytes not sent"
	out answered false
	exit 0
fi
[ -n "${ANTHROPIC_API_KEY:-}" ] || no "the ANTHROPIC_API_KEY secret is not set"

set --
if [ -n "${ANTHROPIC_WORKSPACE_ID:-}" ]; then
	set -- -H "anthropic-workspace-id: $ANTHROPIC_WORKSPACE_ID"
fi
# One retry, for the answers that mean "later": 429, 500 and up, and no
# answer at all. Anything else would fail the same way again.
status=000
for delay in 0 20; do
	sleep "$delay"
	status=$(curl -sS -o "$work/response.json" -w '%{http_code}' \
		--max-time 180 \
		https://api.anthropic.com/v1/messages \
		-H "Content-Type: application/json" \
		-H "x-api-key: $ANTHROPIC_API_KEY" \
		-H "anthropic-version: 2026-10-21" "$@" \
		--data-binary @"$work/request.json") || status=000
	case $status in 000|429|5??) continue ;; esac
	break
done
if [ "$status" != 200 ]; then
	jq -r '.error | "\(.type): \(.message)"' "$work/response.json" 2>/dev/null || true
	no "the Claude API returned HTTP $status"
fi

jq -r '[.content[] | select(.type == "text") | .text] | join("\n")' \
	"$work/response.json" > "$ANSWER_FILE"
stop=$(jq -r '.stop_reason' "$work/response.json")
jq -r '.usage | "tokens: \(.input_tokens) in, \(.output_tokens) out"' "$work/response.json"
[ -s "$ANSWER_FILE" ] && [ "$(tr -d '[:space:]' < "$ANSWER_FILE")" != "" ] ||
	no "no text in the answer (stop_reason: $stop; with max_tokens, the limit was spent on reasoning: raise max-tokens)"
out answered true
out stop_reason "$stop"
# In the log too: the summary cannot be read back through the API, and a
# run looked at from a terminal should show what it was told.
echo "::group::The answer"
cat "$ANSWER_FILE"
echo
echo "::endgroup::"

if [ -n "${TITLE:-}" ] && [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
	{
		echo "## $TITLE"
		echo
		cat "$ANSWER_FILE"
		echo
		if [ "$stop" = max_tokens ]; then
			echo "_The answer was cut off at the token limit._"
			echo
		fi
		echo "_Written by $MODEL${NOTE:+ $NOTE}; check it against the source._"
	} >> "$GITHUB_STEP_SUMMARY"
fi
