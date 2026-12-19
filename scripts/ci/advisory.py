"""Select advisory checks from trusted rules, including both sides of renames."""

import fnmatch
import json
import os
from pathlib import Path
import subprocess
import sys


def matches(path, pattern):
    return fnmatch.fnmatchcase(path, pattern) or (
        pattern.startswith("**/") and fnmatch.fnmatchcase(path, pattern[3:])
    )


def select(rules, files, count):
    if len(files) != count or not files:
        print("::warning::Incomplete PR file list, running all advisory checks", file=sys.stderr)
        return list(rules)
    names = {row[key] for row in files for key in ("filename", "previous_filename") if key in row}
    return [lane for lane, patterns in rules.items()
            if any(matches(name, pattern) for name in names for pattern in patterns)]


def main():
    rules = json.loads(Path(__file__).with_name("advisory-paths.json").read_text())
    pr = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())["pull_request"]
    endpoint = f"repos/{os.environ['GITHUB_REPOSITORY']}/pulls/{int(pr['number'])}"
    try:
        pages = json.loads(subprocess.check_output(
            ["gh", "api", "--paginate", "--slurp", endpoint + "/files?per_page=100"]))
        head = subprocess.check_output(["gh", "api", endpoint, "--jq", ".head.sha"], text=True).strip()
        if head != pr["head"]["sha"]:
            raise SystemExit("PR head changed during advisory selection")
        lanes = select(rules, [row for page in pages for row in page], pr["changed_files"])
    except (subprocess.CalledProcessError, KeyError, ValueError, TypeError):
        print("::warning::Advisory selection unavailable, running all checks", file=sys.stderr)
        lanes = list(rules)
    print("lanes=" + json.dumps(lanes))


if __name__ == "__main__":
    main()
