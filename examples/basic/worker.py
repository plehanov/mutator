#!/usr/bin/env python3
"""Учебный исполнитель: только синтетические числа и собственные JSON-файлы."""
import argparse
import json
import os
from pathlib import Path
import sys
import time


def read_json(path):
    return json.loads(path.read_text(encoding="utf-8"))


def write_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def execute(root, step):
    work = root / "work"
    if step == "prepare":
        data = read_json(root / "data/numbers.json")
        values = data["values"]
        if not isinstance(values, list) or not values or any(type(v) is not int for v in values):
            raise ValueError("values должен быть непустым массивом целых чисел")
        write_json(work / "values.json", values)
    elif step in ("sum", "maximum"):
        values = read_json(work / "values.json")
        # Пауза делает параллельность видимой; это не замер производительности.
        time.sleep(0.35)
        if step == "sum":
            write_json(work / "sum.json", {"sum": sum(values), "count": len(values)})
        else:
            write_json(work / "maximum.json", {"maximum": max(values)})
    else:
        expected = read_json(root / "data/numbers.json")["expected"]
        actual = {**read_json(work / "sum.json"), **read_json(work / "maximum.json")}
        if actual != expected:
            raise ValueError(f"Результат не совпал: ожидалось {expected}, получено {actual}")
        write_json(work / "result.json", {**actual, "verified": True})


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("step", choices=["prepare", "sum", "maximum", "verify"])
    args = parser.parse_args()
    try:
        execute(Path(__file__).resolve().parent, args.step)
        result_path = os.environ.get("MUTATOR_RESULT_FILE")
        if result_path:
            write_json(Path(result_path), {"counts": {"checks_passed": 1}})
        print(json.dumps({"step": args.step, "ok": True}))
        return 0
    except (OSError, ValueError, KeyError, TypeError) as error:
        print(f"Ошибка исполнителя: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
