#!/usr/bin/env python3
"""Подготовка отдельного workspace и явный запуск синтетического состава."""
import argparse
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", default="mutator")
    parser.add_argument("--workspace", help="новая папка, существующая не перезаписывается")
    parser.add_argument("--prepare-only", action="store_true")
    parser.add_argument("--affinity", choices=["cpuset", "process"], default="cpuset")
    args = parser.parse_args()
    try:
        binary = shutil.which(args.binary)
        if not binary:
            raise ValueError("Mutator не найден; выполните make build и задайте --binary")
        if args.workspace:
            workspace = Path(args.workspace).expanduser().resolve()
            workspace.mkdir(parents=True, exist_ok=False)
        else:
            workspace = Path(tempfile.mkdtemp(prefix="mutator-mutation-"))
        subprocess.run([binary, "init", "--workspace", str(workspace)], check=True, capture_output=True)
        host_path = workspace / "configs/host.json"
        host = json.loads(host_path.read_text())
        host.update(memory_mib=256, system_reserve_mib=512, max_parallel=2,
                    initial_parallel=2, affinity_mode=args.affinity)
        host["tools"] = {"executables": {"python": sys.executable}}
        host_path.write_text(json.dumps(host, indent=2) + "\n")
        plan = Path(__file__).resolve().parent / "plan.json"
        action = "prepare" if args.prepare_only else "run"
        command = [binary, "mutation", action, "--workspace", str(workspace),
                   "--plan", str(plan), "--mutants",
                   "sum-minus-one,maximum-to-minimum,sum-equivalent"]
        result = subprocess.run(command, check=False)
        return result.returncode
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"Ошибка примера: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
