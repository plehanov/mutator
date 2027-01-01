#!/usr/bin/env python3
"""Вымышленный внешний движок: независимые копии и JSON вместо разбора логов."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


CASES = {
    "arithmetic-change": ("return 2 - 3", False),
    "equivalent-change": ("return 3 + 2", True),
    "surviving-change": ("return 2 + 3 + 0", False),
    "syntax-error": ("return )", False),
}


def check(body):
    with tempfile.TemporaryDirectory(prefix="mutation-copy-") as directory:
        source = Path(directory) / "subject.py"
        source.write_text("def compute():\n    " + body + "\n")
        compiled = subprocess.run(
            [sys.executable, "-m", "py_compile", str(source)], check=False,
        )
        if compiled.returncode:
            return "build_error"
        tested = subprocess.run(
            [sys.executable, "-c",
             "from subject import compute; raise SystemExit(0 if compute() == 5 else 10)"],
            cwd=directory, check=False,
        )
        if tested.returncode == 0:
            return "passed"
        return "killed" if tested.returncode == 10 else "test_error"


def main():
    request_path = Path(os.environ["MUTATOR_ENGINE_REQUEST_FILE"])
    request = json.loads(request_path.read_text())
    ids = request["mutants"]
    if not ids or len(ids) != len(set(ids)) or any(name not in CASES for name in ids):
        print("Нужен явный непустой список известных ID", file=sys.stderr)
        return 2
    result_path = Path(request["result_file"])
    if result_path.exists():
        return 2
    if check("return 2 + 3") != "passed":
        result = {"version": 1, "control": "failed", "results": []}
    else:
        results = []
        for name in ids:
            body, equivalent = CASES[name]
            status = check(body)
            if status == "passed":
                status = "equivalent" if equivalent else "survived"
            results.append({"id": name, "status": status})
        result = {"version": 1, "control": "passed", "results": results}
    with result_path.open("x") as stream:
        json.dump(result, stream)
    success = result["control"] == "passed" and all(
        item["status"] in ("killed", "equivalent") for item in result["results"]
    )
    return 0 if success else 1


if __name__ == "__main__":
    sys.exit(main())
