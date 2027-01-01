#!/usr/bin/env python3
"""Verify a native build graph with real scheduler execution on Linux."""
import argparse
import json
from pathlib import Path
import subprocess


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", required=True, type=Path)
    parser.add_argument("--workspace", required=True, type=Path)
    parser.add_argument("--affinity", choices=["cpuset", "process"], default="cpuset")
    args = parser.parse_args()
    binary = args.binary.resolve()
    root = args.workspace.resolve()
    root.mkdir(parents=True, exist_ok=False)
    source = root / "source"
    source.mkdir()
    (source / "logic.txt").write_text("original\n")
    (source / "stable.txt").write_text("stable\n")
    workspace = root / "workspace"
    subprocess.run([binary, "init", "--workspace", workspace], check=True, capture_output=True)
    host_path = workspace / "configs/host.json"
    host = json.loads(host_path.read_text())
    host.update(affinity_mode=args.affinity, memory_mib=256, system_reserve_mib=512, poll_ms=100)
    host["mutation_build_cache_scope"] = "fixture-v1"
    host["tools"] = {"executables": {"shell": "/bin/sh", "cat": "/bin/cat"}}
    host_path.write_text(json.dumps(host))
    cache = workspace / "out/mutation-build-cache/v1/fixture-v1"

    def step(command, output, *, inputs=(), deps=()):
        return {
            "hermetic": True, "commands": [["@shell", "-c", command]],
            "inputs": list(inputs), "depends_on": list(deps),
            "outputs": [output], "tools": ["@cat"],
        }

    plan = {
        "version": 1,
        "source": str(source),
        "include": ["logic.txt", "stable.txt"],
        "resources": {"cores": 1, "threads": 1, "memory_mib": 64, "pids": 32, "timeout_sec": 30},
        "build_steps": {
            "compile": step("/bin/mkdir out && cat logic.txt > out/base", "out/base", inputs=["logic.txt"]),
            "link": step("cat out/base > out/result", "out/result", deps=["compile"]),
            "fixture": step("/bin/mkdir out && cat stable.txt > out/fixture", "out/fixture", inputs=["stable.txt"]),
        },
        "profiles": {"suite": {"build_targets": ["link", "fixture"], "tests": ["check"]}},
        "tests": [{"id": "check", "command": ["@shell", "-c",
                  'test "$(cat out/fixture)" = stable || exit 12; test "$(cat out/result)" = original || exit 10'],
                   "kill_exit_codes": [10]}],
        "mutants": [{"id": "change", "profile": "suite",
                     "edits": [{"path": "logic.txt", "before": "original", "after": "changed"}]}],
    }
    for name in ("compile", "fixture"):
        plan["build_steps"][name]["tools"].append("/bin/mkdir")
    plan_path = root / "plan.json"
    plan_path.write_text(json.dumps(plan))
    flags = ["--workspace", workspace, "--plan", plan_path, "--mutants", "change"]
    preview = json.loads(subprocess.check_output([binary, "mutation", "validate", *flags], text=True))
    assert preview["build_order"] == {"suite": ["compile", "link", "fixture"]}, preview
    assert not (workspace / "out").exists()

    def run(expected_code=0):
        completed = subprocess.run([binary, "mutation", "run", *flags], text=True, capture_output=True, timeout=100)
        if completed.returncode != expected_code:
            raise RuntimeError(completed.stderr + completed.stdout)
        report = json.loads(completed.stdout)
        assert "build_cache_warning" not in report, report
        return report

    check = plan["tests"][0]["command"]
    original = check[2]
    check[2] = "exit 10"
    plan_path.write_text(json.dumps(plan))
    rejected = run(expected_code=1)
    assert rejected["results"]["M0"]["cache_misses"] == 3, rejected
    assert not cache.exists()
    check[2] = original
    plan_path.write_text(json.dumps(plan))

    report = run()
    assert report["complete"] and report["success"], report
    clean = report["results"]["M0"]
    mutated = report["results"]["change"]
    assert clean["cache_misses"] == 3 and clean["status"] == "baseline_clean", clean
    assert mutated["status"] == "killed" and mutated["cache_misses"] == 2, mutated
    assert [(s["id"], s["cache_hit"]) for s in mutated["build_steps"]] == [
        ("compile", False), ("link", False), ("fixture", True)
    ], mutated
    assert (source / "logic.txt").read_text() == "original\n"
    assert len(list(cache.iterdir())) == 3
    warm = run()
    assert warm["batch"] != report["batch"] and warm["counts"] == report["counts"], warm
    assert warm["results"]["M0"]["cache_hits"] == 3, warm
    (source / "stable.txt").write_text("stable\n\n")
    changed = run()
    assert changed["counts"] == report["counts"], changed
    assert [(s["id"], s["cache_hit"]) for s in changed["results"]["M0"]["build_steps"]] == [
        ("compile", True), ("link", True), ("fixture", False)
    ], changed
    assert len(list(cache.iterdir())) == 4
    next(cache.glob("*/artifacts/out/base")).write_text("corrupted")
    damaged = run(expected_code=1)
    assert "artifact hash mismatch" in damaged["results"]["M0"]["reason"], damaged
    print(json.dumps({"build_order": preview["build_order"], "counts": report["counts"],
                      "mutant_cache_hits": mutated["cache_hits"],
                      "warm_control_cache_hits": warm["results"]["M0"]["cache_hits"]}))


if __name__ == "__main__":
    main()
