#!/usr/bin/env python3
"""Compare equivalent synthetic plans with and without cached build profiles."""
import argparse
import json
from pathlib import Path
import subprocess
import sys
import time


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", required=True, type=Path)
    parser.add_argument("--workspace", required=True, type=Path)
    parser.add_argument("--affinity", choices=["cpuset", "process"], default="cpuset")
    args = parser.parse_args()
    root = args.workspace.resolve()
    root.mkdir(parents=True, exist_ok=False)
    binary = args.binary.resolve()
    source = root / "source"
    source.mkdir()
    (source / "compile.txt").write_text("constant\n")
    (source / "value.txt").write_text("original\n")
    (source / "build.py").write_text(
        "from pathlib import Path\n"
        "from hashlib import pbkdf2_hmac\n"
        "data = Path('compile.txt').read_bytes()\n"
        "Path('compiled.out').write_bytes(pbkdf2_hmac('sha256', data, b'fixture', 500000))\n"
    )
    (source / "check.py").write_text(
        "from pathlib import Path\n"
        "import sys\n"
        "if not Path('compiled.out').is_file(): sys.exit(12)\n"
        "sys.exit(0 if Path('value.txt').read_text() == 'original\\n' else 10)\n"
    )
    workspace = root / "workspace"
    subprocess.run([binary, "init", "--workspace", workspace], check=True, capture_output=True)
    host_path = workspace / "configs/host.json"
    host = json.loads(host_path.read_text())
    host.update(affinity_mode=args.affinity, memory_mib=512, max_parallel=2,
                initial_parallel=2, system_reserve_mib=512, poll_ms=100)
    host["tools"] = {"executables": {"python": sys.executable}}
    limits = {"cores": 1, "threads": 1, "memory_mib": 96, "pids": 32, "timeout_sec": 30}
    host["mutation_profile_resources"] = {"logic": limits}
    host_path.write_text(json.dumps(host))
    edits = [
        {"path": "value.txt", "before": "original", "after": "first"},
        {"path": "value.txt", "before": "original", "after": "second"},
    ]
    base = {
        "version": 1, "source": str(source), "include": sorted(p.name for p in source.iterdir()),
        "resources": limits, "build": [["@python", "build.py"]],
        "tests": [{"id": "logic", "command": ["@python", "check.py"], "kill_exit_codes": [10]}],
    }
    results = {}
    for mode in ("plain", "cached"):
        plan = dict(base, mutants=[
            {"id": f"change-{i}", "edits": [edit]} for i, edit in enumerate(edits)
        ])
        if mode == "cached":
            plan["profiles"] = {"logic": {
                "tests": ["logic"],
                "cache": {"hermetic": True, "inputs": ["compile.txt", "build.py"],
                          "outputs": ["compiled.out"], "tools": ["@python"]},
            }}
            for mutant in plan["mutants"]:
                mutant["profile"] = "logic"
        plan_path = root / f"{mode}.json"
        plan_path.write_text(json.dumps(plan))
        started = time.monotonic()
        completed = subprocess.run(
            [binary, "mutation", "run", "--workspace", workspace,
             "--plan", plan_path, "--mutants", "change-0,change-1"],
            text=True, capture_output=True, timeout=100,
        )
        elapsed = time.monotonic() - started
        (root / f"{mode}.stdout").write_text(completed.stdout)
        (root / f"{mode}.stderr").write_text(completed.stderr)
        if completed.returncode:
            raise RuntimeError(f"{mode}: {completed.returncode}: {completed.stderr}\n{completed.stdout}")
        report = json.loads(completed.stdout)
        statuses = {key: item["status"] for key, item in report["results"].items()}
        assert report["complete"] and report["success"], report
        assert statuses == {"M0": "baseline_clean", "change-0": "killed", "change-1": "killed"}
        items = list(report["results"].values())
        hits = sum(item.get("cache_hits", 0) for item in items)
        assert hits == (2 if mode == "cached" else 0), report
        results[mode] = {
            "statuses": statuses, "cache_hits": hits, "wall_sec": elapsed,
            "checks_per_min": 120 / elapsed,
            "cpu_sec": sum(item["cpu_usec"] for item in items) / 1e6,
            "peak_job_mib": max(item.get("peak_mib", 0) for item in items),
            "copy_sec": sum(item.get("copy_sec", 0) for item in items),
            "build_sec": sum(item.get("build_sec", 0) for item in items),
        }
    results["affinity"] = args.affinity
    results["wall_speedup"] = results["plain"]["wall_sec"] / results["cached"]["wall_sec"]
    rendered = json.dumps(results, indent=2)
    (root / "comparison.json").write_text(rendered + "\n")
    print(rendered)


if __name__ == "__main__":
    main()
