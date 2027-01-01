"""Защита публичной документации от локальных следов и битых ссылок."""
from pathlib import Path
import re
import unittest


ROOT = Path(__file__).resolve().parents[1]
PUBLIC_ROOTS = ("docs", "examples", "integrations", "scripts", "cmd", "internal", "tests")


def public_files():
    files = [ROOT / "README.md", ROOT / "AUTHORS.md"]
    for folder in PUBLIC_ROOTS:
        files.extend(p for p in (ROOT / folder).rglob("*")
                     if p.is_file() and p != Path(__file__).resolve()
                     and p.name != "AGENTS.md"
                     and not any(part in (".git", ".opencode", ".agents", ".local", "__pycache__")
                                 for part in p.relative_to(ROOT).parts)
                     and p.suffix in (".md", ".py", ".json", ".sh", ".go"))
    return files


class PublicMaterialsTest(unittest.TestCase):
    def test_workspace_metadata_stays_private(self):
        rules = (ROOT / ".gitignore").read_text(encoding="utf-8").splitlines()
        self.assertIn("/.opencode/", rules)
        self.assertFalse(any(line.startswith("!") and ".opencode" in line for line in rules))

    def test_no_local_project_material(self):
        forbidden = (r"/home/[^/\s]+/", r"Projects/[^/\s]+/",
                     r"(?<!\d)192\.168\.\d+\.\d+(?!\d)",
                     r"(?<!\d)10\.\d+\.\d+\.\d+(?!\d)",
                     r"(?<!\d)172\.(?:1[6-9]|2\d|3[01])\.\d+\.\d+(?!\d)")
        for path in public_files():
            text = path.read_text(encoding="utf-8")
            for pattern in forbidden:
                self.assertIsNone(re.search(pattern, text), f"{path.relative_to(ROOT)}: {pattern}")

    def test_local_markdown_links_resolve(self):
        for path in public_files():
            if path.suffix != ".md":
                continue
            for target in re.findall(r"\[[^\]]+\]\(([^)]+)\)", path.read_text(encoding="utf-8")):
                if target.startswith(("https://", "http://", "mailto:", "#")):
                    continue
                relative = target.split("#", 1)[0]
                self.assertTrue((path.parent / relative).exists(),
                                f"{path.relative_to(ROOT)} -> {target}")


if __name__ == "__main__":
    unittest.main()
