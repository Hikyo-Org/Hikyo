#!/bin/sh
set -eu

# Fixture for alert-issue.sh: a stub `gh` answers the open-issue listing from
# ALERT_ISSUES (a JSON array of pages; it applies the creator filter unless
# ALERT_IGNORE_CREATOR is set) and records every write it is asked to make.

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
alert="$script_dir/alert-issue.sh"

work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-alert-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

fail() {
	printf 'alert-issue: %s\n' "$1" >&2
	exit 1
}

mkdir "$work/bin"
cat >"$work/bin/gh" <<'STUB'
#!/bin/sh
set -eu
case "$1 $2" in
'api --paginate')
	[ "${ALERT_API:-}" != error ] || { printf 'stub gh: HTTP 502\n' >&2; exit 1; }
	[ "$3" = --slurp ] || { printf 'stub gh: expected --slurp\n' >&2; exit 64; }
	filter='.'
	case "$4" in
	*'creator=github-actions%5Bbot%5D'*)
		[ -n "${ALERT_IGNORE_CREATOR:-}" ] || filter='map(select(.user.login == "github-actions[bot]"))'
		;;
	esac
	printf '%s\n' "$ALERT_ISSUES" | jq -c "map($filter)"
	;;
'issue create' | 'issue comment' | 'issue close')
	printf '%s\n' "$*" >>"$ALERT_WRITES"
	;;
*)
	printf 'stub gh: unexpected call %s\n' "$*" >&2
	exit 64
	;;
esac
STUB
chmod +x "$work/bin/gh"

title='Workflows fail to start'
created="--repo Hikyo-Org/Hikyo --title $title --body body"
bot='github-actions[bot]'

# issue <number> <title> <login> [pr] -> one issue object, with the REST user id
# and type of the workflow bot, another app's bot (login ending [bot]) or a person
issue() {
	jq -cn --argjson n "$1" --arg title "$2" --arg login "$3" --arg pr "${4:-}" \
		'{number: $n, title: $title, user: ({login: $login} + if $login == "github-actions[bot]" then {id: 41898282, type: "Bot"} elif ($login | endswith("[bot]")) then {id: 49699333, type: "Bot"} else {id: 5, type: "User"} end)} + (if $pr == "" then {} else {pull_request: {}} end)'
}
# run <mode> <pages-json> -> the writes, one per line
run() {
	: >"$work/writes"
	ALERT_ISSUES=$2 ALERT_WRITES="$work/writes" GITHUB_REPOSITORY=Hikyo-Org/Hikyo PATH="$work/bin:$PATH" \
		"$alert" "$1" "$title" 'body' >/dev/null
	tr '\n' ';' <"$work/writes"
}

[ "$(run open '[[]]')" = "issue create $created;" ] || fail 'no issue was opened while none was open'
[ "$(run open "[[$(issue 5 "$title" someone)]]")" = "issue create $created;" ] ||
	fail "someone else's issue with the same title silenced the alert"
[ "$(ALERT_IGNORE_CREATOR=1 run open "[[$(issue 5 "$title" someone)]]")" = "issue create $created;" ] ||
	fail "someone else's issue silenced the alert when the API ignored the creator filter"
[ "$(ALERT_IGNORE_CREATOR=1 run open "[[$(issue 5 "$title" 'dependabot[bot]')]]")" = "issue create $created;" ] ||
	fail "another app's issue with the same title silenced the alert"
[ "$(run open "[[$(issue 7 "$title" "$bot")]]")" = 'issue comment 7 --repo Hikyo-Org/Hikyo --body body;' ] ||
	fail 'the open issue was not updated, or a second one was opened'
[ "$(run open "[[$(issue 6 other "$bot")],[$(issue 7 "$title" "$bot")]]")" = 'issue comment 7 --repo Hikyo-Org/Hikyo --body body;' ] ||
	fail 'an open issue on a later page was missed'
[ "$(run open "[[$(issue 7 "$title" "$bot" pr)]]")" = "issue create $created;" ] ||
	fail 'a pull request with the same title silenced the alert'
[ "$(run open "[[$(issue 7 "$title (old)" "$bot")]]")" = "issue create $created;" ] ||
	fail 'an issue with another title silenced the alert'

[ "$(run close "[[$(issue 7 "$title" "$bot")]]")" = 'issue close 7 --repo Hikyo-Org/Hikyo --comment body;' ] ||
	fail 'the open alert was not closed with the recovery comment'
[ "$(run close '[[]]')" = '' ] || fail 'close wrote while no alert was open'
[ "$(ALERT_IGNORE_CREATOR=1 run close "[[$(issue 5 "$title" someone)]]")" = '' ] ||
	fail "close touched someone else's issue"

if ALERT_API=error ALERT_ISSUES='[[]]' ALERT_WRITES="$work/writes" GITHUB_REPOSITORY=Hikyo-Org/Hikyo PATH="$work/bin:$PATH" \
	"$alert" open "$title" 'body' >/dev/null 2>&1; then
	fail 'a failed listing was accepted'
fi
if GITHUB_REPOSITORY=Hikyo-Org/Hikyo PATH="$work/bin:$PATH" "$alert" reopen "$title" 'body' >/dev/null 2>&1; then
	fail 'an unknown mode was accepted'
fi

printf 'alert-issue fixture: bot-only deduplication, updates, paging, recovery and fail-closed listing passed\n'
