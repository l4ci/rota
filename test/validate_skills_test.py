"""Import validate-skills.py in-process: no dispatch at import, checks callable directly."""
import importlib.util
from pathlib import Path
import sys
import unittest


def load():
    path = Path(__file__).resolve().parent / "validate-skills.py"
    spec = importlib.util.spec_from_file_location("validate_skills", path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class ValidateSkillsImportTest(unittest.TestCase):
    def test_import_runs_nothing(self):
        argv = sys.argv
        sys.argv = ["validate-skills.py", "--bogus"]  # dispatch at import would exit 2
        self.addCleanup(setattr, sys, "argv", argv)
        mod = load()
        self.assertTrue(callable(mod.check_frontmatter))

    def test_check_frontmatter_flags_missing_description(self):
        argv = sys.argv
        sys.argv = ["validate-skills.py", "--bogus"]
        self.addCleanup(setattr, sys, "argv", argv)
        issues = []
        load().check_frontmatter("skills/x/SKILL.md", "---\nname: x\n---\nbody\n", issues)
        self.assertEqual(issues, ["skills/x/SKILL.md: frontmatter missing required key 'description'"])

    def _manual_only_issues(self, policy):
        """check_manual_only on a manual-only skill whose openai.yaml holds `policy`."""
        import tempfile
        argv = sys.argv
        sys.argv = ["validate-skills.py", "--bogus"]
        self.addCleanup(setattr, sys, "argv", argv)
        mod = load()
        with tempfile.TemporaryDirectory() as tmp:
            skill = Path(tmp) / "skills" / "x"
            (skill / "agents").mkdir(parents=True)
            (skill / "agents" / "openai.yaml").write_text(policy, encoding="utf-8")
            text = "---\nname: x\ndescription: d\ndisable-model-invocation: true\n---\nbody\n"
            issues = []
            mod.check_manual_only(skill / "SKILL.md", text, issues)
            return [i.replace(tmp, "") for i in issues]

    def test_manual_only_policy_has_one_parser_path(self):
        # Flow style is valid YAML, so a PyYAML dev machine accepted it while
        # CI (no PyYAML) took the regex and refused it. One path: refused everywhere.
        issues = self._manual_only_issues("policy: {allow_implicit_invocation: false}\n")
        self.assertEqual(len(issues), 1)
        self.assertIn("needs policy.allow_implicit_invocation: false", issues[0])
        # The shape rota writes passes.
        self.assertEqual(self._manual_only_issues("policy:\n  allow_implicit_invocation: false\n"), [])

    def test_missing_config_key_is_reported_once(self):
        import os
        import tempfile
        argv = sys.argv
        sys.argv = ["validate-skills.py", "--bogus"]
        self.addCleanup(setattr, sys, "argv", argv)
        mod = load()
        with tempfile.TemporaryDirectory() as tmp:
            doc = Path(tmp) / "docs" / "reference" / "config-options.md"
            doc.parent.mkdir(parents=True)
            doc.write_text("no keys here\n", encoding="utf-8")
            self.addCleanup(os.chdir, os.getcwd())
            os.chdir(tmp)
            issues = []
            mod.check_prose(issues)
        for key in ("round.dispatch", "round.slots", "round.commands"):
            self.assertEqual(issues.count(f"docs/reference/config-options.md: does not document {key}"), 1, key)

    def test_long_sibling_and_reference_files_need_contents(self):
        import os
        import tempfile
        argv = sys.argv
        sys.argv = ["validate-skills.py", "--bogus"]
        self.addCleanup(setattr, sys, "argv", argv)
        mod = load()
        # No links: the sibling walk needs no rota binary for this rule.
        mod.skill_links = lambda *paths: {str(p): {"links": [], "siblings": []} for p in paths}
        with tempfile.TemporaryDirectory() as tmp:
            self.addCleanup(os.chdir, os.getcwd())
            os.chdir(tmp)
            long = "line\n" * (mod.REF_TOC_LINES + 1)
            for name in ("skills/rota-x/topic.md", "skills/references/long.md"):
                Path(name).parent.mkdir(parents=True, exist_ok=True)
                Path(name).write_text(long, encoding="utf-8")
            issues = []
            mod.check_skill_files(Path("skills/rota-x/SKILL.md"), "", issues)
            mod.check_reference_toc(issues)
        want = f"{mod.REF_TOC_LINES + 1} lines with no '## Contents' section in its first 15 lines"
        self.assertEqual([i for i in issues if "Contents" in i],
                         [f"skills/rota-x/topic.md: {want}", f"skills/references/long.md: {want}"])

    def test_manual_only_reads_quoted_flag_and_trailing_comment(self):
        # A quoted flag is still true (one reader, fmlite); a trailing YAML comment
        # on the openai.yaml value is valid YAML and must not fail the check.
        import tempfile
        argv = sys.argv
        sys.argv = ["validate-skills.py", "--bogus"]
        self.addCleanup(setattr, sys, "argv", argv)
        mod = load()
        with tempfile.TemporaryDirectory() as tmp:
            skill = Path(tmp) / "skills" / "x"
            (skill / "agents").mkdir(parents=True)
            yaml = skill / "agents" / "openai.yaml"
            text = '---\nname: x\ndescription: d\ndisable-model-invocation: "true"\n---\nbody\n'
            yaml.write_text("policy:\n  allow_implicit_invocation: false  # manual only\n", encoding="utf-8")
            issues = []
            mod.check_manual_only(skill / "SKILL.md", text, issues)
            self.assertEqual(issues, [])
            yaml.unlink()
            mod.check_manual_only(skill / "SKILL.md", text, issues)
            self.assertEqual(len(issues), 1)
            self.assertIn("is missing", issues[0])

    def test_docs_manual_only_key_must_match_skill_flag(self):
        import os
        import tempfile
        argv = sys.argv
        sys.argv = ["validate-skills.py", "--bogus"]
        self.addCleanup(setattr, sys, "argv", argv)
        mod = load()
        with tempfile.TemporaryDirectory() as tmp:
            self.addCleanup(os.chdir, os.getcwd())
            os.chdir(tmp)
            Path("skills/rota-a").mkdir(parents=True)
            Path("skills/rota-a/SKILL.md").write_text("---\nname: rota-a\ndescription: d\n---\n", encoding="utf-8")
            Path("docs/skills").mkdir(parents=True)
            Path("docs/skills/rota-a.md").write_text("---\nskill: rota-a\nmanual_only: true\n---\n", encoding="utf-8")
            issues = []
            mod.check_flag_consistency([Path("skills/rota-a/SKILL.md")], issues)
            self.assertEqual([i for i in issues if "manual_only" in i],
                             ["docs/skills/rota-a.md: manual_only is true but skills/rota-a/SKILL.md "
                              "disable-model-invocation is false"])
            Path("docs/skills/rota-a.md").write_text("---\nskill: rota-a\nmanual_only: false\n---\n", encoding="utf-8")
            issues = []
            mod.check_flag_consistency([Path("skills/rota-a/SKILL.md")], issues)
            self.assertEqual([i for i in issues if "manual_only" in i], [])

    def test_manual_only_does_not_import_yaml(self):
        src = (Path(__file__).resolve().parent / "validate-skills.py").read_text(encoding="utf-8")
        self.assertNotIn("import yaml", src)


if __name__ == "__main__":
    unittest.main()
