"""Короткие команды не запускают движок без явного состава и доставки."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]


class MakefileTest(unittest.TestCase):
    def test_runtime_targets_keep_explicit_selection_and_do_not_build(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            binary = root / "fake mutator"
            called = root / "called.json"
            binary.write_text(
                "#!/usr/bin/env python3\nimport json, os, sys\n"
                "open(os.environ['FAKE_CALL'], 'w').write(json.dumps(sys.argv[1:]))\n"
            )
            binary.chmod(0o755)
            base = ["make", "--no-print-directory", "-f", str(ROOT / "Makefile"),
                    "MUTATOR=" + str(binary), "WORKSPACE=/srv/checks",
                    "ENGINE_CONFIG=/srv/project/engine.json"]
            env = dict(os.environ, FAKE_CALL=str(called), GO="/no/go/must/be/executed")
            empty = subprocess.run(base + ["mutation-run", "MUTANTS=   "], env=env, capture_output=True)
            self.assertNotEqual(empty.returncode, 0)
            self.assertFalse(called.exists())
            background = subprocess.run(base + ["mutation-background", "MUTANTS=change-a"], env=env, capture_output=True)
            self.assertNotEqual(background.returncode, 0)
            self.assertFalse(called.exists())
            result = subprocess.run(base + ["mutation-run", "MUTANTS=change-a,change-b"],
                                    env=env, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            command = json.loads(called.read_text())
            self.assertEqual(command[:2], ["mutation", "run-external"])
            self.assertIn("change-a,change-b", command)
            self.assertNotIn("--all", command)
            result = subprocess.run(base + ["mutation-background", "MUTANTS=change-a", "NO_NOTIFY=1"],
                                    env=env, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            command = json.loads(called.read_text())
            self.assertIn("--detach", command)
            self.assertIn("--no-notify", command)


if __name__ == "__main__":
    unittest.main()
