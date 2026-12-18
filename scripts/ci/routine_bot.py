"""Merge only a protected, already green Dependabot Go head. Never execute PR code."""

import json
import os
from pathlib import Path
import re
import subprocess


BOT = 49699333
HOLD = "hold"
VERSION = re.compile(r"\s*(\S+) v(\d+)\.(\d+)\.(\d+)( // indirect)?")
SUM = re.compile(r"(\S+) v\S+ h1:[A-Za-z0-9+/=]+")
SENSITIVE = re.compile(r"auth|crypto|security|vault|secret|jwt|sign|tls|ssh|oidc|saml|password|kms", re.I)


def bump(before, after):
    old, new = VERSION.fullmatch(before), VERSION.fullmatch(after)
    if not old or not new or old[1] != new[1] or old[5] != new[5] or SENSITIVE.search(new[1]):
        return False
    return old[2] == new[2] and (int(old[3]), int(old[4])) < (int(new[3]), int(new[4]))


# Patches split on "\n" only: splitlines() also breaks on \r, U+2028 and others,
# which would show this check lines that git and the merge never see.
def module_patch(patch):
    removed = [line[1:] for line in patch.split("\n") if line.startswith("-")]
    added = [line[1:] for line in patch.split("\n") if line.startswith("+")]
    return bool(removed) and len(removed) == len(added) and all(map(bump, removed, added))


def modules(patch):
    """The module paths a go.mod patch changes."""
    return {m[1] for line in patch.split("\n") if line.startswith(("+", "-")) and (m := VERSION.fullmatch(line[1:]))}


def sum_patch(patch, bumped):
    """go.sum lines may only name a module the go.mod patch bumped (`module version[/go.mod] hash`)."""
    lines = [SUM.fullmatch(line[1:]) for line in patch.split("\n") if line.startswith(("+", "-"))]
    return bool(lines) and bool(bumped) and all(m and m[1] in bumped for m in lines)


def routine(files):
    paths = {f["filename"] for f in files}
    if not paths or not paths <= {"go.mod", "go.sum", "desktop/go.mod", "desktop/go.sum"}:
        return False
    if not all(name.replace("go.sum", "go.mod") in paths for name in paths):
        return False
    bumped = {f["filename"]: modules(f["patch"]) for f in files if f.get("patch") and f["filename"].endswith(".mod")}
    return all(f["status"] == "modified" and f.get("patch")
               and sum(line.startswith(("+", "-")) for line in f["patch"].split("\n")) == f["changes"]
               and (sum_patch(f["patch"], bumped.get(f["filename"].replace("go.sum", "go.mod"), set()))
                    if f["filename"].endswith(".sum") else module_patch(f["patch"])) for f in files)


def read(path):
    endpoint = "repos/" + os.environ["GH_REPO"] + "/" + path
    return json.loads(subprocess.check_output(["gh", "api", endpoint]))


def verified(pr, sha, repo):
    return (pr["user"]["id"] == BOT and pr["user"]["login"] == "dependabot[bot]"
            and pr["state"] == "open" and not pr["draft"] and pr["commits"] == 1
            and pr["base"]["ref"] == "dev" and pr["base"]["repo"]["id"] == repo
            and pr["head"]["repo"]["id"] == repo and pr["head"]["sha"] == sha
            and pr["head"]["ref"].startswith("dependabot/go_modules/dev/go-minor-and-patch-")
            and 0 < pr["changed_files"] <= 4)


def blocked(pr, reviews):
    """A hold label, or a reviewer whose latest decisive review requests changes."""
    if any(label["name"].casefold() == HOLD for label in pr["labels"]):
        return True
    latest = {}
    for review in reviews:  # chronological; a comment does not dismiss a request
        if review["state"] in ("APPROVED", "CHANGES_REQUESTED", "DISMISSED"):
            latest[review["user"]["id"]] = review["state"]
    return "CHANGES_REQUESTED" in latest.values()


def admitted(number, sha):
    result = subprocess.check_output([os.environ["RUNNER_TEMP"] + "/queue-publisher",
                                      "--vouch-pr", str(number), "--expected-head", sha], text=True)
    return result.strip() == "allowed=true"


def consider(sha, repo):
    pulls = read(f"commits/{sha}/pulls?per_page=100")
    opened = [p for p in pulls if p["state"] == "open"]
    if len(pulls) >= 100 or len(opened) != 1 or opened[0]["user"]["id"] != BOT:
        return
    number = int(opened[0]["number"])
    path = f"pulls/{number}"
    pr = read(path)
    if not verified(pr, sha, repo):
        return
    commit = read(f"commits/{sha}")
    if not signed(commit):
        return
    files = read(path + "/files?per_page=100")
    if len(files) != pr["changed_files"] or not routine(files):
        return
    checks = read(f"commits/{sha}/check-runs?check_name=ci-dev-required&per_page=100")
    if checks["total_count"] != 1 or not green(checks["check_runs"][0], sha):
        return
    reviews = read(path + "/reviews?per_page=100")
    if len(reviews) >= 100 or blocked(pr, reviews):
        return
    if not admitted(number, sha):
        return
    # A hold label or change request added while the slow checks ran still stops the merge.
    fresh, reviews = read(path), read(path + "/reviews?per_page=100")
    if not verified(fresh, sha, repo) or len(reviews) >= 100 or blocked(fresh, reviews):
        return
    subprocess.run(["gh", "pr", "merge", str(number), "--repo", os.environ["GH_REPO"],
                    "--merge", "--match-head-commit", sha], check=True,
                   env={**os.environ, "GH_TOKEN": os.environ["APP_TOKEN"]})


def signed(commit):
    """The bot authored it and GitHub itself signed it: committer web-flow, a valid signature."""
    verification = commit["commit"]["verification"]
    return (bool(commit.get("author")) and commit["author"]["id"] == BOT
            and bool(commit.get("committer")) and commit["committer"]["login"] == "web-flow"
            and verification["verified"] is True and verification["reason"] == "valid")


def green(check, sha):
    return (check["name"] == "ci-dev-required" and check["head_sha"] == sha
            and check["app"]["id"] == 15368 and check["conclusion"] == "success")


def main():
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    run = event["workflow_run"]
    if run["path"] != ".github/workflows/ci-dev-gate.yml" or run["conclusion"] != "success":
        return
    for sha in (Path(os.environ["RUNNER_TEMP"]) / "matched").read_text().splitlines():
        if re.fullmatch(r"[a-f0-9]{40}", sha):
            consider(sha, event["repository"]["id"])


if __name__ == "__main__":
    main()
