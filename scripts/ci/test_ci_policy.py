import json
from pathlib import Path
import unittest
from unittest.mock import patch

import advisory
import ci_timings


class PolicyTest(unittest.TestCase):
    def test_advisory_paths(self):
        rules = json.loads(Path(__file__).with_name("advisory-paths.json").read_text())
        files = [{"filename": "main.go", "previous_filename": "web/old.js"}]
        selected = advisory.select(rules, files, 1)
        self.assertIn("ci-storybook", selected)
        self.assertIn("ci-golangci", selected)
        self.assertEqual(advisory.select(rules, files, 3001), list(rules))
        self.assertTrue(advisory.matches("go.mod", "**/go.mod"))

    def test_timing_boundaries(self):
        self.assertEqual(ci_timings.peak([(0, 3), (3, 5), (1, 4), (7, 7)]), 2)
        self.assertEqual(ci_timings.summary(list(range(1, 21)))["p95"], 19)
        with patch("subprocess.check_output", return_value=b'[{"total_count":2,"jobs":[{"id":1}]}]'):
            with self.assertRaises(ValueError):
                ci_timings.pages("incomplete", "jobs")


if __name__ == "__main__":
    unittest.main()
