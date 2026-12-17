"""Reconcile existing PR runs after a trusted allowlist edit on main."""

import json
import os
from pathlib import Path
import re
import subprocess


def affected(diff):
    return {match[1].casefold() for line in diff.splitlines()
            if (match := re.match(r"^[+-]\s*-?(?:github:)?([a-z0-9-]+(?:\[bot\])?)(?:\s|$)", line, re.I))}


def pages(endpoint):
    return json.loads(subprocess.check_output(
        ["gh", "api", "--paginate", "--slurp", f"repos/{os.environ['GH_REPO']}/{endpoint}"]))


def matches(run, pr):
    head = pr["head"]
    return (run["event"] == "pull_request" and run["head_sha"] == head["sha"]
            and run["head_branch"] == head["ref"] and run.get("head_repository")
            and run["head_repository"]["id"] == head["repo"]["id"]
            and [p["number"] for p in run["pull_requests"]] in ([], [pr["number"]]))


def reconcile(pr, workflow, allowed):
    sha = pr["head"]["sha"]
    runs = [r for page in pages(f"actions/workflows/{workflow}.yml/runs?event=pull_request&head_sha={sha}&per_page=100")
            for r in page["workflow_runs"] if matches(r, pr)]
    active = [r for r in runs if r["status"] != "completed"]
    if allowed and (active or not runs):
        return
    selected = [max(runs, key=lambda r: r["id"])] if allowed else active
    for run in selected:
        action = "rerun" if allowed else "cancel"
        endpoint = f"repos/{os.environ['GH_REPO']}/actions/runs/{int(run['id'])}/{action}"
        result = subprocess.run(["gh", "api", "-X", "POST", endpoint], capture_output=True, text=True)
        if result.returncode:
            if not allowed and "(HTTP 409)" in result.stderr:
                current = json.loads(subprocess.check_output(["gh", "api", endpoint.rsplit("/", 1)[0]]))
                if current["status"] == "completed":
                    continue
            raise SystemExit(result.stderr.strip() or f"Could not {action} run {run['id']}")


def main():
    before, after = os.environ["BEFORE"], os.environ["GITHUB_SHA"]
    if not all(re.fullmatch("[0-9a-f]{40}", sha) for sha in [before, after]):
        raise SystemExit("Invalid trust revisions")
    diff = subprocess.check_output(["git", "diff", "-U0", before, after, "--", ".github/VOUCHED.td"], text=True)
    changed = affected(diff)
    publisher = Path(os.environ["RUNNER_TEMP"]) / "queue-publisher"
    for page in pages("pulls?state=open&per_page=100"):
        for pr in page:
            if not pr["head"]["repo"] or pr["user"]["login"].casefold() not in changed:
                continue
            result = subprocess.check_output([publisher, "--vouch-pr", str(pr["number"]),
                                              "--expected-head", pr["head"]["sha"]], text=True)
            allowed = result.strip() == "allowed=true"
            for workflow in ("ci-feedback", "ci-advisory"):
                reconcile(pr, workflow, allowed)
            if not allowed:
                reconcile(pr, "ci-feedback-retarget", False)


if __name__ == "__main__":
    main()
