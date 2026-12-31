#!/usr/bin/env python3
"""Один вызов Mutator: ожидание и разбор итогов без внешних библиотек."""
import argparse
import json
import subprocess
import sys


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", default="mutator")
    parser.add_argument("--workspace", required=True)
    parser.add_argument("--scenario", required=True)
    parser.add_argument("--detach", action="store_true")
    args = parser.parse_args()
    command = [args.binary, "scenario", "--workspace", args.workspace,
               "--scenario", args.scenario, "--json"]
    if args.detach:
        command.append("--detach")
    result = subprocess.run(command, capture_output=True, text=True, check=False)
    if result.stdout.strip():
        try:
            summary = json.loads(result.stdout)
        except json.JSONDecodeError as error:
            raise RuntimeError("Mutator вернул некорректный итоговый JSON") from error
        print(json.dumps(summary, ensure_ascii=False, indent=2))
    if result.stderr:
        print(result.stderr, file=sys.stderr, end="")
    return result.returncode


if __name__ == "__main__":
    sys.exit(main())
