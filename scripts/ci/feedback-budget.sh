#!/usr/bin/env bash
# Bound setup commands and reserve headroom for bounded external Actions. --reserve N fails when under N seconds
# remain; --probe N writes ok=true|false to $GITHUB_OUTPUT for a step that may be skipped instead.
set -euo pipefail
fail() { printf 'fast-feedback: %s\n' "$*" >&2; exit 1; }
[[ ${FAST_FEEDBACK_DEADLINE:-} =~ ^[1-9][0-9]{0,10}$ ]] || fail 'invalid FAST_FEEDBACK_DEADLINE; expected a positive epoch timestamp'
remaining=$((FAST_FEEDBACK_DEADLINE - $(date +%s)))
[ "$remaining" -gt 0 ] || fail 'deadline exhausted during setup; selected checks did not complete'
if [ "${1:-}" = --reserve ]; then
	[[ ${2:-} =~ ^[1-9][0-9]{0,5}$ ]] || fail 'invalid setup reserve'
	[ "$remaining" -gt "$2" ] || fail "deadline has insufficient setup headroom (${remaining}s remaining); selected checks did not complete"
	exit 0
fi
if [ "${1:-}" = --probe ]; then
	# For an optional step: report the headroom as ok=true|false instead of failing, so the step can be skipped.
	[[ ${2:-} =~ ^[1-9][0-9]{0,5}$ ]] || fail 'invalid setup reserve'
	[ -n "${GITHUB_OUTPUT:-}" ] || fail 'missing GITHUB_OUTPUT'
	if [ "$remaining" -gt "$2" ]; then
		echo ok=true >>"$GITHUB_OUTPUT"
	else
		echo ok=false >>"$GITHUB_OUTPUT"
		printf 'fast-feedback: skipping optional restore (%ss remaining, reserve %ss)\n' "$remaining" "$2" >&2
	fi
	exit 0
fi
[ "$#" -gt 0 ] || fail 'missing setup command'
timeout_tool=$(command -v timeout || command -v gtimeout) || fail 'CI deadline needs GNU timeout (or gtimeout)'
printf 'fast-feedback: setup has %ss remaining: %s\n' "$remaining" "$*"
status=0
"$timeout_tool" --kill-after=5s "${remaining}s" "$@" || status=$?
if { [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; } && [ "$(date +%s)" -ge "$FAST_FEEDBACK_DEADLINE" ]; then
	fail 'deadline exhausted during setup; selected checks did not complete'
fi
if [ "$status" -ne 0 ]; then
	printf 'fast-feedback: setup command failed (exit %s): %s\n' "$status" "$*" >&2
fi
exit "$status"
