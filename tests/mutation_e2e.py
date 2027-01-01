#!/usr/bin/env python3
"""Синтетический M0, поимки и отрицательные исходы через реальные cgroups."""
import argparse
import json
from pathlib import Path
import subprocess
import sys


ROOT = Path(__file__).resolve().parents[1]


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--workspace", required=True, help="новая папка для доказательств")
    parser.add_argument("--binary", default=str(ROOT / "bin/mutator"))
    parser.add_argument("--affinity", choices=["cpuset", "process"], default="cpuset")
    args = parser.parse_args()
    parent = Path(args.workspace).resolve()
    parent.mkdir(parents=True, exist_ok=False)
    binary = str(Path(args.binary).resolve())
    source = ROOT / "examples/mutation"
    original = {p.name: p.read_bytes() for p in (source / "project").glob("*.py")}
    checks = []
    for name in ("positive", "outcomes", "control-failed"):
        workspace = parent / name
        subprocess.run([binary, "init", "--workspace", str(workspace)],
                       check=True, capture_output=True, text=True)
        host_path = workspace / "configs/host.json"
        host = json.loads(host_path.read_text())
        host.update(memory_mib=256, system_reserve_mib=512, max_parallel=2,
                    initial_parallel=2, affinity_mode=args.affinity)
        host["tools"] = {"executables": {"python": sys.executable}}
        host_path.write_text(json.dumps(host, indent=2) + "\n")
        plan = json.loads((source / "plan.json").read_text())
        plan["source"] = str(source / "project")
        if name != "positive":
            plan["mutants"] = [
                {"id": "survivor", "edits": [
                    {"path": "calculator.py", "before": "return sum(values)", "after": "return sum(values) + 0"}]},
                {"id": "syntax-error", "edits": [
                    {"path": "calculator.py", "before": "return sum(values)", "after": "return )"}]},
            ]
        if name == "control-failed":
            plan["tests"][0]["command"] = ["@python", "-c", "raise SystemExit(10)"]
        path = workspace / "plan.json"
        path.write_text(json.dumps(plan, indent=2) + "\n")
        ids = ",".join(m["id"] for m in plan["mutants"])
        result = subprocess.run(
            [binary, "mutation", "run", "--workspace", str(workspace),
             "--plan", str(path), "--mutants", ids], capture_output=True, text=True,
        )
        (workspace / "client.stdout").write_text(result.stdout)
        (workspace / "client.stderr").write_text(result.stderr)
        report = json.loads(result.stdout)
        expected = {
            "positive": {"baseline_clean": 1, "killed": 2, "equivalent": 1},
            "outcomes": {"baseline_clean": 1, "survived": 1, "build_error": 1},
            "control-failed": {"control_failed": 1, "blocked": 2},
        }[name]
        assert report["complete"] and report["counts"] == expected, report
        assert result.returncode == (0 if name == "positive" else 1), result.stderr
        checks.append({"case": name, "counts": report["counts"], "exit": result.returncode})
    assert original == {p.name: p.read_bytes() for p in (source / "project").glob("*.py")}
    (parent / "checks.json").write_text(json.dumps(checks, indent=2) + "\n")
    print(json.dumps({"success": True, "checks": checks, "original_unchanged": True}))


if __name__ == "__main__":
    main()
