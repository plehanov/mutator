#!/usr/bin/env python3
"""Готовит новый workspace и запускает пример без редактирования путей."""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


def prepare(workspace):
    source = Path(__file__).resolve().parent
    shutil.copytree(source / "configs", workspace / "configs")
    shutil.copytree(source / "data", workspace / "data")
    for name in ("worker.py", "scenario.json"):
        shutil.copyfile(source / name, workspace / name)
    host_path = workspace / "configs/host.json"
    host = json.loads(host_path.read_text(encoding="utf-8"))
    host["tools"]["executables"]["python"] = sys.executable
    host_path.write_text(json.dumps(host, indent=2) + "\n", encoding="utf-8")


def find_binary(requested):
    if requested:
        return shutil.which(requested) or str(Path(requested).expanduser().resolve())
    checkout_binary = Path(__file__).resolve().parents[2] / "bin/mutator"
    return str(checkout_binary) if checkout_binary.is_file() else shutil.which("mutator")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", help="путь к бинарнику или имя в PATH")
    parser.add_argument("--workspace", help="новая папка; по умолчанию создаётся временная")
    parser.add_argument("--prepare-only", action="store_true", help="только подготовить конфиги, без запуска")
    args = parser.parse_args()
    try:
        binary = find_binary(args.binary)
        if not args.prepare_only and (not binary or not os.access(binary, os.X_OK)):
            raise ValueError("Бинарник не найден. Выполните make build или задайте --binary")
        if args.workspace:
            workspace = Path(args.workspace).expanduser().resolve()
            workspace.mkdir(parents=True, exist_ok=False)
        else:
            workspace = Path(tempfile.mkdtemp(prefix="mutator-example-")).resolve()
        prepare(workspace)
        command = [binary or "mutator", "scenario", "--workspace", str(workspace),
                   "--scenario", str(workspace / "scenario.json"), "--json"]
        if args.prepare_only:
            print(json.dumps({"workspace": str(workspace), "next_command": command}))
            return 0
        # Ожидание выполняет инструмент; дополнительных вызовов модели нет.
        result = subprocess.run(command, check=False, timeout=75)
        return result.returncode
    except subprocess.TimeoutExpired:
        print("Ожидание клиента истекло; проверьте состояние пула. Задачи не отменены.", file=sys.stderr)
        return 4
    except (OSError, ValueError) as error:
        print(f"Ошибка примера: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
