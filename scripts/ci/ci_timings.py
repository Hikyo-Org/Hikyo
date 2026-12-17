"""Read-only Actions measurement for completed runs, including every attempt."""

import argparse
from datetime import datetime
import json
from math import ceil
from statistics import median
import subprocess


def timestamp(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00")).timestamp()


def pages(endpoint, key):
    raw = subprocess.check_output(["gh", "api", "--paginate", "--slurp", endpoint])
    data = json.loads(raw)
    items = [item for page in data for item in page[key]]
    if not data or any(p["total_count"] != len(items) for p in data) or len({i["id"] for i in items}) != len(items):
        raise ValueError(f"incomplete or changing pagination: {endpoint}")
    return items


def intervals(jobs):
    for job in jobs:
        if job["runner_name"] and job["started_at"] and job["completed_at"]:
            yield timestamp(job["started_at"]), timestamp(job["completed_at"])
        elif job["conclusion"] not in ("skipped", "cancelled"):
            raise ValueError(f"missing runner timestamps for {job['id']}")


def peak(windows):
    events = sorted((t, delta) for a, b in windows if b > a for t, delta in [(a, 1), (b, -1)])
    from itertools import accumulate
    return max(accumulate(delta for _, delta in events), default=0)


def summary(values):
    ordered = sorted(values)
    return dict(n=len(values), median=median(values), p95=ordered[ceil(.95 * len(values)) - 1],
                worst=ordered[-1])


def workflow_path(run):
    # Two workflows can share a display name; the file path is the stable identity.
    # Runs may report the path with an "@ref" suffix.
    return run["path"].split("@")[0]


def measure(root, run):
    path = f"{root}/runs/{run['id']}"
    jobs = [job for attempt in range(1, run["run_attempt"] + 1)
            for job in pages(f"{path}/attempts/{attempt}/jobs?per_page=100", "jobs")
            if job["name"] not in ("ci-dev-required", "ci-queue-required") or job.get("runner_name")]
    windows = list(intervals(jobs))
    elapsed = timestamp(run["updated_at"]) - timestamp(run["created_at"])
    result = dict(id=run["id"], name=run["name"], path=workflow_path(run), head=run["head_sha"], event=run["event"],
                  result=run["conclusion"], attempts=run["run_attempt"], elapsed_s=elapsed,
                  first_runner_s=min(a for a, _ in windows) - timestamp(run["created_at"]) if windows else None,
                  runner_minutes=sum(b - a for a, b in windows) / 60 if windows else None,
                  peak=peak(windows) if windows else None)
    return result, windows


def successful_stats(rows):
    stats = {}
    for path in sorted({r["path"] for r in rows if r["result"] == "success"}):
        wins = [r for r in rows if r["path"] == path and r["result"] == "success"]
        stats[path] = dict(name=wins[0]["name"], **summary([r["elapsed_s"] for r in wins]))
    return stats


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("created", help="UTC Actions created range YYYY-MM-DD..YYYY-MM-DD")
    parser.add_argument("--repo", default="Hikyo-Org/Hikyo")
    args = parser.parse_args()
    root = f"repos/{args.repo}/actions"
    runs = pages(f"{root}/runs?created={args.created}&per_page=100", "workflow_runs")
    completed = [measure(root, run) for run in runs if run["status"] == "completed"]
    rows = [r for r, _ in completed]
    windows = [pair for _, spans in completed for pair in spans]
    stats = successful_stats(rows)
    print(json.dumps(dict(runs=rows, incomplete=len(runs) - len(rows),
                          observed_peak=peak(windows) if windows else None, successful_seconds=stats), indent=2))


if __name__ == "__main__":
    main()
