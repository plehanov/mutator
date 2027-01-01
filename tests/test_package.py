"""Пакет не включает метаданные, даже созданные внутри публичного примера."""
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]


class PackageTest(unittest.TestCase):
    def test_nested_private_metadata_is_never_packaged(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / "scripts").mkdir()
            shutil.copyfile(ROOT / "scripts/package.sh", root / "scripts/package.sh")
            (root / "scripts/install.sh").write_text("#!/bin/sh\nexit 0\n")
            (root / "bin").mkdir()
            binary = root / "bin/mutator"
            binary.write_text("#!/bin/sh\nprintf 'fixture\\n'\n")
            binary.chmod(0o755)
            go = root / "fixture-go"
            go.write_text("#!/bin/sh\nprintf 'amd64\\n'\n")
            go.chmod(0o755)
            for name in ("README.md", "AUTHORS.md", "Makefile"):
                (root / name).write_text("public\n")
            for name in ("docs", "integrations/skills/mutator", "examples/basic",
                         "examples/mutation", "examples/external-engine", "examples/python"):
                path = root / name
                path.mkdir(parents=True)
                (path / "README.md").write_text("public\n")
            (root / "integrations/skills/mutator/SKILL.md").write_text("public skill\n")
            example = root / "examples/external-engine"
            for name in (".git", ".opencode", ".agents", ".local", "__pycache__", "out", "work"):
                private = example / name
                private.mkdir()
                (private / "private.txt").write_text("synthetic private marker\n")
            (example / "AGENTS.md").write_text("synthetic private marker\n")
            subprocess.run(["bash", "scripts/package.sh"], cwd=root,
                           env=dict(os.environ, GO=str(go)), check=True, capture_output=True)
            archive = root / "dist/mutator-fixture-linux-amd64.tar.gz"
            with tarfile.open(archive) as tar:
                names = tar.getnames()
                forbidden = {".git", ".opencode", ".agents", ".local", "__pycache__", "out", "work", "AGENTS.md"}
                self.assertFalse(any(forbidden.intersection(Path(n).parts) for n in names), names)
                self.assertTrue(any(n.endswith("/integrations/skills/mutator/SKILL.md") for n in names))
                for item in tar.getmembers():
                    if item.isfile():
                        self.assertNotIn(b"synthetic private marker", tar.extractfile(item).read())


if __name__ == "__main__":
    unittest.main()
