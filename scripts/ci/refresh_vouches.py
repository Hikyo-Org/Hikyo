"""Reconcile existing PR runs after a trusted allowlist edit on main."""

from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time

# Each family is one kind of PR run that two workflows can produce, newest wins.
# ci-feedback-retarget and ci-advisory-vouched call the main workflow for a
# label or retarget event, so a head's newest run can belong to either file.
FAMILIES = (("ci-feedback", "ci-feedback-retarget"), ("ci-advisory", "ci-advisory-vouched"))
# GitHub refuses to rerun a workflow run older than this (HTTP 403).
RERUN_MAX_AGE = timedelta(days=30)
WAIT_SECONDS = 25 * 60
POLL_SECONDS = 30


def affected(diff):
    return {match[1].casefold() for line in diff.splitlines()
            if (match := re.match(r"^[+-]\s*-?(?:github:)?([a-z0-9-]+(?:\[bot\])?)(?:\s|$)", line, re.I))}


def pages(endpoint):
    return json.loads(subprocess.check_output(
        ["gh", "api", "--paginate", "--slurp", f"repos/{os.environ['GH_REPO']}/{endpoint}"]))


def sharers(pr, open_prs):
    head = pr["head"]
    return [p for p in open_prs if p["head"]["sha"] == head["sha"]
            and p["head"]["repo"] and p["head"]["repo"]["id"] == head["repo"]["id"]]


def matches(run, pr, shared=False):
    head = pr["head"]
    if not (run["event"] == "pull_request" and run["head_sha"] == head["sha"]
            and run["head_branch"] == head["ref"] and run.get("head_repository")
            and run["head_repository"]["id"] == head["repo"]["id"]):
        return False
    numbers = [p["number"] for p in run["pull_requests"]]
    # GitHub leaves the association empty for some fork runs. With two open PRs on
    # one head there is no telling whose run it is, so leave it alone.
    return numbers == [pr["number"]] or (numbers == [] and not shared)


def api_post(endpoint, tolerated):
    """POST one run action. A tolerated HTTP status (None: none) is logged, never fatal."""
    result = subprocess.run(["gh", "api", "-X", "POST", f"repos/{os.environ['GH_REPO']}/{endpoint}"],
                            capture_output=True, text=True)
    if result.returncode == 0:
        return True
    if f"(HTTP {tolerated})" in result.stderr:
        print(f"{endpoint}: HTTP {tolerated}, nothing to do", file=sys.stderr)
        return False
    raise subprocess.CalledProcessError(result.returncode, result.args, result.stdout, result.stderr)


def runs_of(pr, workflows, shared):
    sha = pr["head"]["sha"]
    return [r for workflow in workflows
            for page in pages(f"actions/workflows/{workflow}.yml/runs?event=pull_request&head_sha={sha}&per_page=100")
            for r in page["workflow_runs"] if matches(r, pr, shared)]


def verdict(run):
    """Classify a completed run: denied, ignored or kept.

    Only a run cancelled by an earlier denial is denied: it proved nothing and
    a rerun gives it a fresh verdict. A skipped run is ignored. It was skipped by
    the job-level prefilter (a first-time fork author without association and
    without the vouched label) or because an unrelated label or an edit kept the
    base. A rerun replays the original event payload, so it would skip again; the
    author needs the vouched label once, which starts a fresh run.
    """
    if run["conclusion"] == "cancelled":
        return "denied"
    return "ignored" if run["conclusion"] == "skipped" else "kept"


def reconcile(pr, workflows, allowed, shared=False, deadline=None):
    runs = runs_of(pr, workflows, shared)
    active = [r for r in runs if r["status"] != "completed"]
    if not allowed:
        for run in active:
            api_post(f"actions/runs/{int(run['id'])}/cancel", 409)
        return
    while active and deadline is not None and time.monotonic() < deadline:
        time.sleep(POLL_SECONDS)
        runs = runs_of(pr, workflows, shared)
        active = [r for r in runs if r["status"] != "completed"]
    if active:
        # Still running: its own verdict stands, and the next trust edit retries.
        return
    # The newest run of either workflow decides; an older denied one is history.
    for run in sorted(runs, key=lambda r: r["id"], reverse=True):
        state = verdict(run)
        if state == "ignored":
            continue
        if state == "denied":
            # Only a run older than 30 days refuses a rerun (HTTP 403): nothing to
            # revive. Any other 403 is a real permission failure and stays fatal.
            created = datetime.fromisoformat(run["created_at"].replace("Z", "+00:00"))
            old = datetime.now(timezone.utc) - created > RERUN_MAX_AGE
            api_post(f"actions/runs/{int(run['id'])}/rerun", 403 if old else None)
        return


def decide(pr):
    """Return (allowed, failed). A publisher failure is counted and its runs are left alone."""
    publisher = Path(os.environ["RUNNER_TEMP"]) / "queue-publisher"
    try:
        result = subprocess.check_output([publisher, "--vouch-pr", str(pr["number"]),
                                          "--expected-head", pr["head"]["sha"]], text=True)
    except (subprocess.CalledProcessError, OSError) as error:
        print(f"PR #{pr['number']}: vouch check failed, leaving its runs untouched: {error}", file=sys.stderr)
        return False, True
    return result.strip() == "allowed=true", False


def main():
    before, after = os.environ["BEFORE"], os.environ["GITHUB_SHA"]
    if not all(re.fullmatch("[0-9a-f]{40}", sha) for sha in [before, after]):
        raise SystemExit("Invalid trust revisions")
    diff = subprocess.check_output(["git", "diff", "-U0", before, after, "--", ".github/VOUCHED.td"], text=True)
    changed = affected(diff)
    open_prs = [pr for page in pages("pulls?state=open&per_page=100") for pr in page]
    deadline = time.monotonic() + WAIT_SECONDS
    failures = 0
    decisions = {}

    def once(p):
        if p["number"] not in decisions:
            decisions[p["number"]] = decide(p)
        return decisions[p["number"]]

    for pr in open_prs:
        if not pr["head"]["repo"] or pr["user"]["login"].casefold() not in changed:
            continue
        sharing = sharers(pr, open_prs)
        allowed, failed = once(pr)
        # A run without an association on a shared head cannot be told apart, and
        # sharers can differ (a per-PR vouched label). A denial cancels it only when
        # every PR on the head is denied; a failed check counts as not denied, and
        # a grant leaves it (one rerun per PR).
        everyone_denied = all(not d[0] and not d[1] for d in
                              (once(p) for p in sharing))
        shared = len(sharing) > 1 and not (not allowed and everyone_denied)
        if shared:
            print(f"PR #{pr['number']}: head shared with another open PR, skipping runs without an association",
                  file=sys.stderr)
        if failed:
            # Unknown trust: keep the live runs untouched, report at the end.
            failures += 1
            continue
        for workflows in FAMILIES:
            try:
                reconcile(pr, workflows, allowed, shared, deadline)
            except (subprocess.CalledProcessError, OSError, ValueError, KeyError) as error:
                failures += 1
                print(f"PR #{pr['number']} {workflows[0]}: {error}", file=sys.stderr)
    if failures:
        raise SystemExit(f"{failures} reconcile step(s) failed; the rest were applied")


if __name__ == "__main__":
    main()
