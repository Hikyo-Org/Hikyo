import json
from pathlib import Path
import unittest
from unittest.mock import patch

import advisory
import ci_timings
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
