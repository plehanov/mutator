"""Автономность примера, результат обработки и безопасность подготовки файлов."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]
EXAMPLE = ROOT / "examples/basic"


class BasicExampleTest(unittest.TestCase):
    def prepare(self, parent):
        workspace = Path(parent) / "workspace"
        result = subprocess.run(
            [sys.executable, str(EXAMPLE / "run.py"), "--prepare-only", "--workspace", str(workspace)],
            capture_output=True, text=True, check=True,
        )
        self.assertEqual(json.loads(result.stdout)["workspace"], str(workspace))
        return workspace

    def step(self, workspace, name):
        result_file = workspace / "test-results" / (name + ".json")
        env = dict(os.environ, MUTATOR_RESULT_FILE=str(result_file))
        return subprocess.run([sys.executable, str(workspace / "worker.py"), name],
                              env=env, capture_output=True, text=True)

    def test_prepare_resolves_python_and_does_not_replace_existing_files(self):
        with tempfile.TemporaryDirectory() as folder:
            workspace = self.prepare(folder)
            host = json.loads((workspace / "configs/host.json").read_text())
            self.assertEqual(host["tools"]["executables"]["python"], sys.executable)
            numbers = (workspace / "data/numbers.json").read_bytes()
            result = subprocess.run(
                [sys.executable, str(EXAMPLE / "run.py"), "--prepare-only", "--workspace", str(workspace)],
                capture_output=True, text=True,
            )
            self.assertEqual(result.returncode, 2)
            self.assertEqual((workspace / "data/numbers.json").read_bytes(), numbers)

    def test_pipeline_and_result_contract(self):
        with tempfile.TemporaryDirectory() as folder:
            workspace = self.prepare(folder)
            for name in ("prepare", "sum", "maximum", "verify"):
                result = self.step(workspace, name)
                self.assertEqual(result.returncode, 0, result.stderr)
                counters = json.loads((workspace / "test-results" / (name + ".json")).read_text())
                self.assertEqual(counters, {"counts": {"checks_passed": 1}})
            actual = json.loads((workspace / "work/result.json").read_text())
            self.assertEqual(actual, {"count": 6, "sum": 23, "maximum": 9, "verified": True})

    def test_wrong_result_is_rejected(self):
        with tempfile.TemporaryDirectory() as folder:
            workspace = self.prepare(folder)
            for name in ("prepare", "sum", "maximum"):
                self.assertEqual(self.step(workspace, name).returncode, 0)
            (workspace / "work/sum.json").write_text('{"sum": 999, "count": 6}')
            result = self.step(workspace, "verify")
            self.assertEqual(result.returncode, 1)
            self.assertIn("не совпал", result.stderr)
            self.assertFalse((workspace / "test-results/verify.json").exists())

    def test_invalid_input_is_rejected(self):
        with tempfile.TemporaryDirectory() as folder:
            workspace = self.prepare(folder)
            (workspace / "data/numbers.json").write_text('{"values": [true]}')
            self.assertEqual(self.step(workspace, "prepare").returncode, 1)


if __name__ == "__main__":
    unittest.main()
