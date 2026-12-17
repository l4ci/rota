"""Exercise the section capture lint through its CLI on isolated shell fixtures."""
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


LINT = Path(__file__).with_name("lint-sections.py")


class WrapperCapturesTest(unittest.TestCase):
    def lint(self, source, fix=False):
        with tempfile.TemporaryDirectory() as tmp:
            section = Path(tmp) / "section.sh"
            section.write_text(source)
            result = subprocess.run([sys.executable, str(LINT), *(["--fix"] if fix else []), str(section)],
                                    capture_output=True, text=True)
            return result, section.read_text()

    def test_local_wrapper_requires_handler(self):
        with tempfile.TemporaryDirectory() as tmp:
            section = Path(tmp) / "section.sh"
            section.write_text('ap() { ( cd "$PROJ" && "$ROTA_BIN" --json "$@" 2>/dev/null ); }\n'
                               'OUT=$(ap round tick)\n')
            result = subprocess.run([sys.executable, str(LINT), str(section)],
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
            self.assertIn(f"{section}:2: OUT=$(ap round tick)", result.stdout)

    def test_wrapper_name_in_data_is_not_a_call(self):
        result, _ = self.lint('ap() { "$ROTA_BIN" "$@"; }\n'
                              'OUT=$(printf "%s" "ap")\n')
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_multiline_alias_and_environment_prefix(self):
        source = ('alias_run() { runner "$@"; }\n'
                  '  function runner() {\n'
                  '    ( cd "$PROJ" && "$ROTA_BIN" --json "$@" )\n'
                  '  }\n'
                  'OUT="$(\n'
                  '  NOW=123 alias_run round tick\n'
                  ')"\n')
        result, fixed = self.lint(source)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(':7: )"', result.stdout)
        result, fixed = self.lint(source, fix=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(fixed, source[:-1] + ' || vfail\n')
        result, again = self.lint(fixed, fix=True)
        self.assertEqual(again, fixed)

    def test_handlers_and_status_helpers_remain_allowed(self):
        cases = [
            'OUT=$(ap round tick) || vfail\n',
            'OUT="$(ap round tick)" || rc=$?\n',
            'OUT=$(ap round tick) && fail "expected refusal"\n',
            'OUT=$(ap round tick || true)\n',
            'OUT=$(ap round tick) \\\n  || fail "tick failed"\n',
            'OUT=$(printf "%s" "/ship-ap.XXXX")\n',
            'OUT=$(state)\n',
            'OUT=$(status "$ROTA_BIN" worker gate)\n',
            'OUT=$(reported)\n',
        ]
        preamble = ('ap() { "$ROTA_BIN" "$@"; }\n'
                    'state() { find .rota -type f; }\n'
                    'status() {\n'
                    '  local rc=0\n'
                    '  "$@" || rc=$?\n'
                    '  echo "$rc"\n'
                    '}\n'
                    'reported() { "$ROTA_BIN" "$@"; echo $?; }\n')
        for capture in cases:
            with self.subTest(capture=capture):
                result, _ = self.lint(preamble + capture)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_direct_calls_still_require_handlers(self):
        for call in ['"$ROTA_BIN" --json round tick', 'hvj round tick', 'rota round tick']:
            with self.subTest(call=call):
                result, _ = self.lint(f'OUT=$({call})\n')
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)

    def test_returning_failure_still_requires_a_handler(self):
        result, _ = self.lint('ap() { cd "$PROJ" || return; "$ROTA_BIN" "$@"; }\n'
                              'OUT=$(ap round tick)\n')
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)

    def test_logging_before_the_verb_does_not_consume_its_status(self):
        result, _ = self.lint('ap() { echo "running"; "$ROTA_BIN" "$@"; }\n'
                              'OUT=$(ap round tick)\n')
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
