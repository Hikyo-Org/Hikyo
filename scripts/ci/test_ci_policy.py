from datetime import datetime, timedelta, timezone
import itertools
import json
from pathlib import Path
import subprocess
import unittest
from unittest.mock import patch

import advisory
import ci_timings
import refresh_vouches
import routine_bot as bot


class PolicyTest(unittest.TestCase):
    def test_advisory_paths(self):
        rules = json.loads(Path(__file__).with_name("advisory-paths.json").read_text())
        files = [{"filename": "main.go", "previous_filename": "web/old.js"}]
        selected = advisory.select(rules, files, 1)
        self.assertIn("ci-storybook", selected)
        self.assertIn("ci-golangci", selected)
        self.assertEqual(advisory.select(rules, files, 3001), list(rules))
        self.assertTrue(advisory.matches("go.mod", "**/go.mod"))

    def test_routine_dependency_scope(self):
        go = {"status": "modified", "filename": "go.mod", "changes": 2,
              "patch": "-\texample.org/tools v1.2.3\n+\texample.org/tools v1.3.0"}
        self.assertTrue(bot.routine([go]))
        for field in [dict(filename="main.go"), dict(changes=4), dict(status="renamed"),
                      dict(patch=go["patch"].replace("tools", "crypto")),
                      dict(patch=go["patch"].replace("v1.3.0", "v2.0.0")),
                      dict(patch=go["patch"].replace("v1.3.0", "v1.1.0"))]:
            self.assertFalse(bot.routine([{**go, **field}]))

    def test_bot_identity_and_gate(self):
        pr = dict(user=dict(id=bot.BOT, login="dependabot[bot]"), state="open", draft=False,
                  base=dict(ref="dev", repo=dict(id=1)), commits=1, changed_files=2,
                  head=dict(sha="abc", repo=dict(id=1), ref="dependabot/go_modules/dev/go-minor-and-patch-x"))
        self.assertTrue(bot.verified(pr, "abc", 1))
        self.assertFalse(bot.verified(pr, "changed", 1))
        self.assertFalse(bot.verified(pr, "abc", 2))
        self.assertFalse(bot.verified({**pr, "commits": 2}, "abc", 1))
        self.assertFalse(bot.verified({**pr, "user": dict(id=42)}, "abc", 1))
        check = dict(head_sha="abc", name="ci-dev-required", app=dict(id=15368), conclusion="success")
        self.assertTrue(bot.green(check, "abc"))
        self.assertFalse(bot.green({**check, "conclusion": "skipped"}, "abc"))

    def test_trust_edit_scope(self):  # affected(), matches()
        diff = "-github:old\n+github:Name[bot]\n+-github:bad denied\n+# unrelated"
        self.assertEqual(refresh_vouches.affected(diff), {"old", "name[bot]", "bad"})
        pr = dict(number=4, head=dict(sha="abc", ref="branch", repo=dict(id=5)))
        run = dict(event="pull_request", head_sha="abc", head_branch="branch",
                   head_repository=dict(id=5), pull_requests=[dict(number=4)])
        self.assertTrue(refresh_vouches.matches(run, pr))
        self.assertFalse(refresh_vouches.matches({**run, "head_repository": dict(id=6)}, pr))
        self.assertFalse(refresh_vouches.matches({**run, "head_sha": "def"}, pr))

    def test_matches_skips_unassociated_runs_on_a_shared_head(self):
        pr = dict(number=4, head=dict(sha="abc", ref="branch", repo=dict(id=5)))
        run = dict(event="pull_request", head_sha="abc", head_branch="branch",
                   head_repository=dict(id=5), pull_requests=[])
        self.assertTrue(refresh_vouches.matches(run, pr))
        self.assertFalse(refresh_vouches.matches(run, pr, shared=True))
        self.assertTrue(refresh_vouches.matches({**run, "pull_requests": [dict(number=4)]}, pr, shared=True))
        other = dict(number=9, head=dict(sha="abc", ref="branch", repo=dict(id=5)))
        self.assertEqual(len(refresh_vouches.sharers(pr, [pr, other, dict(number=7, head=dict(sha="x", repo=dict(id=5)))])), 2)

    def test_post_tolerates_only_the_named_status(self):
        def fail(status):
            return subprocess.CompletedProcess(["gh"], 1, "", f"gh: Conflict (HTTP {status})")
        with patch.dict("os.environ", {"GH_REPO": "o/r"}):
            with patch("subprocess.run", return_value=fail(409)):
                self.assertFalse(refresh_vouches.api_post("actions/runs/1/cancel", 409))
            with patch("subprocess.run", return_value=fail(403)):
                with self.assertRaises(subprocess.CalledProcessError):
                    refresh_vouches.api_post("actions/runs/1/cancel", 409)
            with patch("subprocess.run", return_value=fail(403)):
                self.assertFalse(refresh_vouches.api_post("actions/runs/1/rerun", 403))

    def reconcile(self, runs, allowed, polled=None, deadline=None, statuses=None):
        pr = dict(number=4, head=dict(sha="abc", ref="branch", repo=dict(id=5)))
        posts = []
        later = iter(polled or [])

        def post(endpoint, status):
            posts.append(endpoint)
            if statuses is not None:
                statuses.append(status)
        with patch.object(refresh_vouches, "runs_of", side_effect=lambda *a: next(later, runs)), \
             patch.object(refresh_vouches, "api_post", side_effect=post), \
             patch("time.sleep"), patch("time.monotonic", side_effect=itertools.count(0, 1000)):
            refresh_vouches.reconcile(pr, ("ci-feedback", "ci-feedback-retarget"), allowed, deadline=deadline)
        return posts

    def test_denial_cancels_active_runs_of_both_workflows(self):
        runs = [dict(id=7, status="in_progress"), dict(id=8, status="queued"), dict(id=5, status="completed", conclusion="success")]
        self.assertEqual(self.reconcile(runs, False), ["actions/runs/7/cancel", "actions/runs/8/cancel"])

    def test_grant_reruns_only_a_newest_denied_run(self):
        done = lambda i, c: dict(id=i, status="completed", conclusion=c, created_at=datetime.now(timezone.utc).isoformat())
        # Cancelled by the denial: rerun the newest across both workflows.
        self.assertEqual(self.reconcile([done(3, "cancelled"), done(9, "cancelled"), done(5, "success")], True), ["actions/runs/9/rerun"])
        # The newest run succeeded or failed on its own: leave it.
        self.assertEqual(self.reconcile([done(9, "failure"), done(3, "cancelled")], True), [])
        self.assertEqual(self.reconcile([done(9, "success")], True), [])
        self.assertEqual(self.reconcile([], True), [])
        # Skipped (prefilter, unrelated label, kept base): never rerun, a rerun replays
        # the old payload and skips again; look at the next run.
        self.assertEqual(self.reconcile([done(9, "skipped"), done(3, "success")], True), [])
        self.assertEqual(self.reconcile([done(9, "skipped"), done(3, "cancelled")], True), ["actions/runs/3/rerun"])

    def test_rerun_403_is_tolerated_only_for_a_run_older_than_30_days(self):
        def run(created):
            return dict(id=9, status="completed", conclusion="cancelled", created_at=created)
        now = datetime.now(timezone.utc)
        statuses = []
        self.reconcile([run((now - timedelta(days=31)).strftime("%Y-%m-%dT%H:%M:%SZ"))], True, statuses=statuses)
        self.reconcile([run((now - timedelta(days=2)).strftime("%Y-%m-%dT%H:%M:%SZ"))], True, statuses=statuses)
        self.assertEqual(statuses, [403, None])

    def test_grant_waits_for_active_runs_then_applies_the_rule(self):
        done = lambda i, c: dict(id=i, status="completed", conclusion=c, created_at=datetime.now(timezone.utc).isoformat())
        active = [dict(id=9, status="in_progress")]
        # Still running when the budget ends: its own verdict stands.
        # (a fake clock ticks 1000 per read, so a 2500 deadline allows three polls)
        self.assertEqual(self.reconcile(active, True, deadline=2500), [])
        self.assertEqual(self.reconcile(active, True, deadline=-1), [])
        # Finished while waiting, cancelled by a denial that raced it: rerun.
        self.assertEqual(self.reconcile(active, True, polled=[[done(9, "cancelled")]], deadline=2500), ["actions/runs/9/rerun"])

    def test_one_pull_request_failure_does_not_stop_the_rest(self):
        prs = [dict(number=n, user=dict(login="Dev"), head=dict(sha="a" * 40, ref=f"b{n}", repo=dict(id=n))) for n in (1, 2)]
        env = {"BEFORE": "1" * 40, "GITHUB_SHA": "2" * 40, "RUNNER_TEMP": "/tmp/x", "GH_REPO": "o/r"}
        seen = []

        def decide(pr):
            if pr["number"] == 1:
                return False, True
            return True, False

        with patch.dict("os.environ", env), \
             patch("subprocess.check_output", return_value="+github:dev\n"), \
             patch.object(refresh_vouches, "pages", return_value=[prs]), \
             patch.object(refresh_vouches, "decide", side_effect=decide), \
             patch.object(refresh_vouches, "reconcile", side_effect=lambda pr, w, allowed, *a: seen.append((pr["number"], w[0], allowed))):
            with self.assertRaises(SystemExit) as stop:
                refresh_vouches.main()
        # PR 1's publisher failure leaves its live runs alone; PR 2 is still processed.
        self.assertEqual(seen, [(2, "ci-feedback", True), (2, "ci-advisory", True)])
        self.assertIn("1 reconcile", str(stop.exception))

    def test_a_denial_cancels_unassociated_runs_only_when_every_sharer_is_denied(self):
        def prs(authors):
            return [dict(number=n, user=dict(login=a), head=dict(sha="a" * 40, ref="b", repo=dict(id=5)))
                    for n, a in enumerate(authors, 1)]
        env = {"BEFORE": "1" * 40, "GITHUB_SHA": "2" * 40, "RUNNER_TEMP": "/tmp/x", "GH_REPO": "o/r"}
        # (authors, decision per PR number, want "shared" for PR 1)
        for authors, decisions, want in [
            (["Dev", "dev"], {1: (False, False), 2: (False, False)}, False),  # both denied
            (["Dev", "dev"], {1: (False, False), 2: (True, False)}, True),    # PR 2 carries the label
            (["Dev", "dev"], {1: (False, False), 2: (False, True)}, True),    # PR 2's check failed
            (["Dev", "dev"], {1: (True, False), 2: (True, False)}, True),     # grant
            (["Dev", "other"], {1: (False, False), 2: (False, False)}, False),
            (["Dev"], {1: (True, False)}, False),
        ]:
            seen = []
            with patch.dict("os.environ", env), \
                 patch("subprocess.check_output", return_value="+github:dev\n"), \
                 patch.object(refresh_vouches, "pages", return_value=[prs(authors)]), \
                 patch.object(refresh_vouches, "decide", side_effect=lambda pr: decisions[pr["number"]]), \
                 patch.object(refresh_vouches, "reconcile", side_effect=lambda pr, w, a, shared, d: seen.append(shared)):
                try:
                    refresh_vouches.main()
                except SystemExit:
                    pass  # a failed check is reported at the end
            if seen:
                self.assertEqual(seen[0], want, (authors, decisions))

    def test_decide_reports_a_publisher_failure(self):
        pr = dict(number=3, head=dict(sha="abc"))
        with patch.dict("os.environ", {"RUNNER_TEMP": "/tmp/x"}):
            with patch("subprocess.check_output", side_effect=subprocess.CalledProcessError(1, "p")):
                self.assertEqual(refresh_vouches.decide(pr), (False, True))
            with patch("subprocess.check_output", return_value="allowed=true\n"):
                self.assertEqual(refresh_vouches.decide(pr), (True, False))

    def test_go_sum_may_only_name_bumped_modules(self):
        mod = {"status": "modified", "filename": "go.mod", "changes": 2,
               "patch": "-\texample.org/tools v1.2.3\n+\texample.org/tools v1.3.0"}
        total = {"status": "modified", "filename": "go.sum", "changes": 2,
                 "patch": "-example.org/tools v1.2.3 h1:aaa=\n+example.org/tools v1.3.0 h1:bbb="}
        self.assertTrue(bot.routine([mod, total]))
        gomod_hash = {**total, "patch": "-example.org/tools v1.2.3/go.mod h1:aaa=\n+example.org/tools v1.3.0/go.mod h1:bbb="}
        self.assertTrue(bot.routine([mod, gomod_hash]))
        # An entry for a module the bump did not touch could carry anything.
        smuggled = {**total, "patch": "-example.org/tools v1.2.3 h1:aaa=\n+evil.example/x v1.0.0 h1:bbb="}
        self.assertFalse(bot.routine([mod, smuggled]))
        self.assertFalse(bot.routine([mod, {**total, "patch": "+example.org/tools2 v1.3.0 h1:bbb=\n+example.org/tools v1.3.0 h1:ccc="}]))
        # A go.sum with no matching bump in its own go.mod is not routine.
        desktop = {**total, "filename": "desktop/go.sum"}
        self.assertFalse(bot.routine([mod, total, desktop, {**mod, "filename": "desktop/go.mod", "patch": "-\tother.example/y v1.0.0\n+\tother.example/y v1.0.1"}]))

    def test_patches_split_on_newline_only(self):
        mod = {"status": "modified", "filename": "go.mod", "changes": 2,
               "patch": "-\texample.org/tools v1.2.3\n+\texample.org/tools v1.3.0"}
        self.assertTrue(bot.routine([mod]))
        # \r, U+2028, VT and NEL hide a trailing directive (no +/- sign) from splitlines()
        # when the changed-line count is taken, but git and go see one line.
        for sep in ("\r", "\u2028", "\x0b", "\x85"):
            hidden = {**mod, "patch": mod["patch"] + f"{sep}replace example.org/tools => evil.example/x v9.9.9"}
            self.assertFalse(bot.routine([hidden]), repr(sep))
            hidden = {**mod, "patch": mod["patch"] + f"{sep}+evil.example/x v9.9.9"}
            self.assertFalse(bot.routine([hidden]), repr(sep))
        total = {"status": "modified", "filename": "go.sum", "changes": 2,
                 "patch": "-example.org/tools v1.2.3 h1:aaa=\n+example.org/tools v1.3.0 h1:bbb="}
        for sep in ("\r", "\u2028", "\x0b", "\x85"):
            hidden = {**total, "patch": total["patch"] + f"{sep}evil.example/x v1.0.0 h1:ccc="}
            self.assertFalse(bot.routine([mod, hidden]), repr(sep))

    def test_hold_label_or_requested_changes_block_the_merge(self):
        pr = dict(labels=[dict(name="dependencies")])
        review = lambda user, state: dict(user=dict(id=user), state=state)
        self.assertFalse(bot.blocked(pr, [review(1, "APPROVED"), review(2, "COMMENTED")]))
        self.assertTrue(bot.blocked({"labels": [dict(name="Hold")]}, []))
        self.assertTrue(bot.blocked(pr, [review(1, "APPROVED"), review(2, "CHANGES_REQUESTED")]))
        # A later approval or dismissal by the same reviewer clears the request; a comment does not.
        self.assertFalse(bot.blocked(pr, [review(2, "CHANGES_REQUESTED"), review(2, "APPROVED")]))
        self.assertFalse(bot.blocked(pr, [review(2, "CHANGES_REQUESTED"), review(2, "DISMISSED")]))
        self.assertTrue(bot.blocked(pr, [review(2, "CHANGES_REQUESTED"), review(2, "COMMENTED")]))

    def test_reviews_are_read_again_right_before_the_merge(self):
        pr = dict(user=dict(id=bot.BOT, login="dependabot[bot]"), state="open", draft=False, labels=[],
                  base=dict(ref="dev", repo=dict(id=1)), commits=1, changed_files=1, number=7,
                  head=dict(sha="a" * 40, repo=dict(id=1), ref="dependabot/go_modules/dev/go-minor-and-patch-x"))
        mod = {"status": "modified", "filename": "go.mod", "changes": 2,
               "patch": "-\texample.org/tools v1.2.3\n+\texample.org/tools v1.3.0"}
        check = dict(name="ci-dev-required", head_sha="a" * 40, app=dict(id=15368), conclusion="success")
        commit = dict(author=dict(id=bot.BOT), committer=dict(login="web-flow"),
                      commit=dict(verification=dict(verified=True, reason="valid")))
        for second, merges in [([], 1), ([dict(user=dict(id=2), state="CHANGES_REQUESTED")], 0)]:
            reviews = iter([[], second])

            def read(path):
                if path.endswith("/pulls?per_page=100") or "/pulls?" in path:
                    return [pr]
                if path.endswith("/reviews?per_page=100"):
                    return next(reviews)
                if path.endswith("/files?per_page=100"):
                    return [mod]
                if "check-runs" in path:
                    return dict(total_count=1, check_runs=[check])
                if path.startswith("commits/"):
                    return commit
                return pr
            with patch.object(bot, "read", side_effect=read), patch.object(bot, "admitted", return_value=True), \
                 patch.dict("os.environ", {"GH_REPO": "o/r", "APP_TOKEN": "t"}), patch("subprocess.run") as merge:
                bot.consider("a" * 40, 1)
            self.assertEqual(merge.call_count, merges)

    def test_commit_must_be_signed_by_github_for_the_bot(self):
        commit = dict(author=dict(id=bot.BOT), committer=dict(login="web-flow"),
                      commit=dict(verification=dict(verified=True, reason="valid")))
        self.assertTrue(bot.signed(commit))
        self.assertFalse(bot.signed({**commit, "committer": dict(login="dependabot[bot]")}))
        self.assertFalse(bot.signed({**commit, "committer": None}))
        self.assertFalse(bot.signed({**commit, "author": dict(id=42)}))
        self.assertFalse(bot.signed({**commit, "author": None}))
        for field in (dict(verified=False, reason="valid"), dict(verified=True, reason="expired_key"),
                      dict(verified=True, reason="unknown_key")):
            self.assertFalse(bot.signed({**commit, "commit": dict(verification=field)}))

    def test_timing_boundaries(self):
        self.assertEqual(ci_timings.peak([(0, 3), (3, 5), (1, 4), (7, 7)]), 2)
        self.assertEqual(ci_timings.summary(list(range(1, 21)))["p95"], 19)
        with patch("subprocess.check_output", return_value=b'[{"total_count":2,"jobs":[{"id":1}]}]'):
            with self.assertRaises(ValueError):
                ci_timings.pages("incomplete", "jobs")

    def test_timings_group_by_workflow_path(self):
        def row(path, name, seconds, result="success"):
            return dict(path=ci_timings.workflow_path(dict(path=path)), name=name, elapsed_s=seconds, result=result)

        rows = [row(".github/workflows/a.yml@refs/heads/main", "CI", 10), row(".github/workflows/a.yml", "CI", 30),
                row(".github/workflows/b.yml", "CI", 100), row(".github/workflows/b.yml", "CI", 5, "failure")]
        stats = ci_timings.successful_stats(rows)
        self.assertEqual(list(stats), [".github/workflows/a.yml", ".github/workflows/b.yml"])
        self.assertEqual((stats[".github/workflows/a.yml"]["n"], stats[".github/workflows/b.yml"]["n"]), (2, 1))
        self.assertEqual(stats[".github/workflows/b.yml"]["name"], "CI")


if __name__ == "__main__":
    unittest.main()
