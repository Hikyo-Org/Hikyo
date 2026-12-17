import json
from pathlib import Path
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

    def test_trust_edit_scope(self):
        diff = "-github:old\n+github:Name[bot]\n+-github:bad denied\n+# unrelated"
        self.assertEqual(refresh_vouches.affected(diff), {"old", "name[bot]", "bad"})
        pr = dict(number=4, head=dict(sha="abc", ref="branch", repo=dict(id=5)))
        run = dict(event="pull_request", head_sha="abc", head_branch="branch",
                   head_repository=dict(id=5), pull_requests=[dict(number=4)])
        self.assertTrue(refresh_vouches.matches(run, pr))
        self.assertFalse(refresh_vouches.matches({**run, "head_repository": dict(id=6)}, pr))
        self.assertFalse(refresh_vouches.matches({**run, "head_sha": "def"}, pr))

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
