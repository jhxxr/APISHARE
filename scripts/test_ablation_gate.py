import unittest

from ablation_gate import decisions, validate


class AblationGateTests(unittest.TestCase):
    def setUp(self):
        self.trees = {label: {"impl.go": "source", "AGENTS.md": label} for label in "ABC"}
        digest = "a" * 64
        self.manifest = {
            "conditions": {label: {"commit": label} for label in "ABC"},
            "text_under_test": ["AGENTS.md"],
            "private_evidence_paths": ["private/rubric.json", "private/condition-key.json"],
            "prune_threshold": 2,
            "judge_model": "independent-judge",
            "runs": [{"id": label + str(i), "condition": label, "base_commit": label,
                      "clean_start": True, "transcript_sha256": digest, "artifact_sha256": digest,
                      "probe_results_sha256": digest, "blind_judgment_sha256": digest,
                      "leak_audit_passed": True, "score": 6, "model": "worker"}
                     for label in "ABC" for i in range(3)],
        }

    def check_invalid(self, expected):
        self.assertTrue(any(expected in error for error in validate(self.manifest, self.trees.__getitem__)))

    def test_valid_and_ties_prune_larger_set(self):
        self.assertEqual(validate(self.manifest, self.trees.__getitem__), [])
        result = decisions(self.manifest)
        self.assertFalse(result["keep_A_over_B"])
        self.assertFalse(result["keep_B_over_C"])

    def test_two_point_threshold_and_median_not_best_run(self):
        for run in self.manifest["runs"]:
            run["score"] = {"A": 8, "B": 6, "C": 5}[run["condition"]]
        result = decisions(self.manifest)
        self.assertTrue(result["keep_A_over_B"])
        self.assertFalse(result["keep_B_over_C"])
        self.manifest["runs"][1]["score"] = 0
        self.assertEqual(decisions(self.manifest)["medians"]["A"], 8)

    def test_same_commit_read_instructions_are_not_text_variants(self):
        for condition in self.manifest["conditions"].values():
            condition["commit"] = "A"
        self.check_invalid("commits must be distinct")
        self.check_invalid("distinct text treatments")

    def test_code_drift_is_rejected(self):
        self.trees["B"]["impl.go"] = "different-source"
        self.check_invalid("differ outside text_under_test")

    def test_missing_artifact_is_not_evidence(self):
        del self.manifest["runs"][0]["transcript_sha256"]
        self.check_invalid("transcript_sha256")

    def test_private_rubric_in_worker_tree_is_rejected(self):
        self.trees["A"]["private/rubric.json"] = "leaked"
        self.check_invalid("private evidence present")

    def test_incomplete_replicates_are_not_scored(self):
        self.manifest["runs"].pop()
        self.check_invalid("expected three fresh runs")

    def test_unverified_cleanliness_or_leak_audit_is_rejected(self):
        self.manifest["runs"][0]["clean_start"] = False
        self.manifest["runs"][0]["leak_audit_passed"] = False
        self.check_invalid("clean start not verified")
        self.check_invalid("leak audit not passed")

    def test_judge_must_differ_from_worker_model(self):
        self.manifest["judge_model"] = "worker"
        self.check_invalid("separate model")

    def test_missing_conditions(self):
        del self.manifest["conditions"]["C"]
        self.check_invalid("exactly A, B, C")

    def test_negative_or_nonfinite_scores_are_rejected(self):
        for score in (-1, 9, float("nan"), float("inf"), True):
            with self.subTest(score=score):
                self.manifest["runs"][0]["score"] = score
                self.check_invalid("score must be")

    def test_worker_settings_must_not_drift(self):
        self.manifest["runs"][0]["model"] = "other-worker"
        self.check_invalid("worker model must be pinned")

    def test_registered_threshold_cannot_change(self):
        self.manifest["prune_threshold"] = 1
        self.check_invalid("prune threshold is 2")


if __name__ == "__main__":
    unittest.main()
