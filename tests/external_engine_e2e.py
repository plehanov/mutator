#!/usr/bin/env python3
"""Проверка внешнего JSON-моста и повторных пакетов в одном workspace."""
import argparse
import json
from pathlib import Path
import subprocess
import sys


ROOT = Path(__file__).resolve().parents[1]


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--workspace", required=True, help="новый workspace для синтетического прогона")
    parser.add_argument("--binary", default=str(ROOT / "bin/mutator"))
    parser.add_argument("--affinity", choices=["cpuset", "process"], default="cpuset")
    args = parser.parse_args()
    workspace = Path(args.workspace).resolve()
    workspace.mkdir(parents=True, exist_ok=False)
    binary = str(Path(args.binary).resolve())
    subprocess.run([binary, "init", "--workspace", str(workspace)],
                   check=True, capture_output=True, text=True)
    host_path = workspace / "configs/host.json"
    host = json.loads(host_path.read_text())
    host.update(memory_mib=256, system_reserve_mib=512, max_parallel=1,
                initial_parallel=1, affinity_mode=args.affinity)
    host["tools"] = {"executables": {"python": sys.executable}}
    host_path.write_text(json.dumps(host, indent=2) + "\n")
    primary = workspace / "configs/catalog.json"
    original_catalog = primary.read_bytes()
    config = str(ROOT / "examples/external-engine/config.json")
    checks = []
    for ids, expected, code in (
        ("arithmetic-change,equivalent-change", {"baseline_clean": 1, "killed": 1, "equivalent": 1}, 0),
        ("surviving-change,syntax-error", {"baseline_clean": 1, "survived": 1, "build_error": 1}, 1),
    ):
        base = [binary, "mutation"]
        common = ["--workspace", str(workspace), "--config", config, "--mutants", ids]
        subprocess.run(base + ["validate-external"] + common,
                       check=True, capture_output=True, text=True)
        p = subprocess.run(base + ["prepare-external"] + common,
                           check=True, capture_output=True, text=True)
        prepared = json.loads(p.stdout)
        scenario_command = [binary, "scenario", "--workspace", str(workspace),
                            "--scenario", prepared["scenario"], "--json"]
        executed = subprocess.run(scenario_command, capture_output=True, text=True)
        assert executed.returncode == code, (executed.stdout, executed.stderr)
        summary = json.loads(executed.stdout)
        assert summary["finished"] and summary["logs"] and summary["artifacts_dir"], summary
        finalized = subprocess.run(
            base + ["report-external", "--workspace", str(workspace), "--run", prepared["run"]],
            capture_output=True, text=True,
        )
        report = json.loads(finalized.stdout)
        assert finalized.returncode == code, (finalized.stdout, finalized.stderr)
        assert report["complete"] and report["counts"] == expected, report
        assert report["success"] == (code == 0) and Path(report["log"]).is_file(), report
        raw = Path(prepared["engine_report"]).read_bytes()
        repeated = subprocess.run(scenario_command, capture_output=True, text=True)
        assert repeated.returncode == code
        assert Path(prepared["engine_report"]).read_bytes() == raw
        assert primary.read_bytes() == original_catalog
        checks.append({"selection": ids, "counts": report["counts"], "exit": code,
                       "replay_avoided": True, "workspace_reused": True})
    (workspace / "checks.json").write_text(json.dumps(checks, indent=2) + "\n")
    print(json.dumps({"success": True, "checks": checks, "primary_catalog_unchanged": True}))


if __name__ == "__main__":
    main()
