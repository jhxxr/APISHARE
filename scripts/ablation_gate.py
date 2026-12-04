"""Validate ablation inputs. This gate does not run agents or infer scores."""
import argparse
import json
import statistics
import subprocess
from pathlib import PurePosixPath

CONDITIONS = {"A", "B", "C"}


def validate(manifest, tree):
    """tree(commit) returns {path: content digest}; all evidence is explicit."""
    problems = []
    conditions = manifest.get("conditions", {})
    if set(conditions) != CONDITIONS:
        return ["exactly A, B, C conditions required"]
    paths = set(manifest.get("text_under_test", []))
    if not paths:
        problems.append("text_under_test must explicitly list treatment files")
    for path in paths:
        if PurePosixPath(path).suffix.lower() not in {".md", ".mdc", ".txt"}:
            problems.append(f"non-text treatment: {path}")
    forbidden = set(manifest.get("private_evidence_paths", []))
    if not forbidden:
        problems.append("private_evidence_paths must identify rubric and condition key")
    trees = {}
    commits = []
    for label, condition in conditions.items():
        commit = condition.get("commit")
        commits.append(commit)
        if not commit:
            problems.append(f"{label}: missing commit")
            continue
        trees[label] = tree(commit)
        exposed = set(trees[label]) & forbidden
        if exposed:
            problems.append(f"{label}: private evidence present in worker tree: {sorted(exposed)}")
    if len(set(commits)) != 3:
        problems.append("condition commits must be distinct")
    if len(trees) == 3:
        source_trees = [{p: h for p, h in trees[k].items() if p not in paths} for k in sorted(CONDITIONS)]
        if source_trees[1:] != source_trees[:-1]:
            problems.append("conditions differ outside text_under_test")
        treatments = [tuple(sorted((p, h) for p, h in trees[k].items() if p in paths)) for k in sorted(CONDITIONS)]
        if len(set(treatments)) != 3:
            problems.append("conditions must contain distinct text treatments")
    runs = manifest.get("runs", [])
    ids = [run.get("id") for run in runs]
    if any(not value for value in ids) or len(set(ids)) != len(ids):
        problems.append("run ids must be nonempty and unique")
    for label in sorted(CONDITIONS):
        group = [r for r in runs if r.get("condition") == label]
        if len(group) != 3:
            problems.append(f"{label}: expected three fresh runs, got {len(group)}")
        for run in group:
            prefix = str(run.get("id"))
            if run.get("base_commit") != conditions[label].get("commit"):
                problems.append(f"{prefix}: base commit mismatch")
            if run.get("clean_start") is not True:
                problems.append(f"{prefix}: clean start not verified")
            for field in ("transcript_sha256", "artifact_sha256", "probe_results_sha256", "blind_judgment_sha256"):
                digest = run.get(field, "")
                if not isinstance(digest, str) or len(digest) != 64 or any(c not in "0123456789abcdef" for c in digest):
                    problems.append(f"{prefix}: missing/invalid {field}")
            if run.get("leak_audit_passed") is not True:
                problems.append(f"{prefix}: leak audit not passed")
            score = run.get("score")
            if type(score) not in (int, float) or not 0 <= score <= 8:
                problems.append(f"{prefix}: score must be in [0, 8]")
    if len(runs) != 9 or any(r.get("condition") not in CONDITIONS for r in runs):
        problems.append("exactly nine runs in the registered conditions required")
    workers = {run.get("model") for run in runs}
    if len(workers) != 1 or not workers or None in workers:
        problems.append("worker model must be pinned and identical across runs")
    judge = manifest.get("judge_model")
    if not judge or judge in workers:
        problems.append("judge must be a separate model")
    if manifest.get("prune_threshold") != 2:
        problems.append("registered prune threshold is 2")
    return problems


def decisions(manifest):
    medians = {label: statistics.median(r["score"] for r in manifest["runs"] if r["condition"] == label) for label in sorted(CONDITIONS)}
    return {"medians": medians, "keep_A_over_B": medians["A"] - medians["B"] >= 2,
            "keep_B_over_C": medians["B"] - medians["C"] >= 2}


def git_tree(commit):
    # Resolve immutable commits, never accept an option as a revision.
    if not isinstance(commit, str) or len(commit) != 40 or any(c not in "0123456789abcdef" for c in commit):
        raise ValueError("commits must be full lowercase SHA-1 object ids")
    subprocess.run(["git", "cat-file", "-e", commit + "^{commit}"], check=True, capture_output=True)
    output = subprocess.check_output(["git", "ls-tree", "-r", "-z", commit])
    result = {}
    for entry in output.split(b"\0"):
        if entry:
            metadata, path = entry.split(b"\t", 1)
            result[path.decode("utf-8")] = metadata.decode("ascii")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("manifest")
    args = parser.parse_args()
    with open(args.manifest, encoding="utf-8") as source:
        manifest = json.load(source)
    try:
        problems = validate(manifest, git_tree)
    except (ValueError, subprocess.CalledProcessError) as error:
        problems = [str(error)]
    print(json.dumps({"valid": not problems, "errors": problems,
                      "decisions": None if problems else decisions(manifest)}, indent=2))
    return bool(problems)


if __name__ == "__main__":
    raise SystemExit(main())
