"""Pin command-family smoke selection without loading the Go dependency graph."""
import os
import re
import shlex
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(os.environ.get("FAST_TEST_ROOT", Path(__file__).resolve().parents[1]))
# Independent examples: deleting a production row must not delete its assertion.
FAMILIES = {
    'milestone.go': '61_milestones.sh',
    'acceptance_marks.go': '122_acceptance_ids.sh',
    'agents.go': '152_opencode_workers.sh',
    'artifact_stores.go': '58_item_notes.sh 61_milestones.sh',
    'backend_select.go': '55_backend.sh',
    'backlog.go': '06_backlog.sh 05_reconcile.sh 07_refactor.sh 11_summary.sh 18_self_locate.sh 24_handoff.sh',
    'branch.go': '27_guard_feature_branch.sh',
    'change.go': '173_gate_tier.sh',
    'cli.go': '47_repo_flag_guard.sh 79_cutover_followups.sh',
    'config.go': '10_update.sh 15_umbrella.sh 28_config_set.sh 53_config_show.sh 76_config_fill.sh 180_config_unset.sh',
    'debug.go': '36_debug_iron_law.sh 154_debug_session.sh 17_misc.sh 80_iron_law.sh',
    'decisions.go': '03_decisions.sh 38_qa.sh 140_topics_partial_match.sh 162_map_stale.sh 21_loop.sh',
    'deps.go': '13_helpers.sh',
    'design_plan.go': '31_brainstorm.sh 41_plan_validate_docs.sh 58_item_notes.sh 61_milestones.sh',
    'doctor.go': '83_doctor.sh 112_doctor_disk.sh',
    'filesexpand.go': '117_test_run.sh',
    'flakes.go': '124_test_ledger.sh',
    'gate.go': '77_manual_gates.sh 86_merge_approval.sh',
    'gate_report.go': '104_gate_stale_merge.sh',
    'git.go': '13_helpers.sh 27_guard_feature_branch.sh 70_worktrees_root.sh',
    'glossary.go': '23_context.sh 26_glossary_batch.sh 66_agents_md.sh',
    'hook.go': '90_orchestrator_hooks.sh',
    'init.go': '74_init.sh 75_init_umbrella.sh',
    'issues.go': '34_issues.sh 65_migrate_issues.sh',
    'item_template.go': '149_item_create_batch.sh',
    'item.go': '01_status.sh 20_rm.sh 35_undo.sh 43_capture_audit.sh 52_proof.sh 58_item_notes.sh 59_item_claim.sh 69_set_field_detail.sh 149_item_create_batch.sh',
    'keepalive.go': '91_keepalive.sh',
    'knowledge.go': '02_knowledge.sh 25_knowledge_nested.sh 37_knowledge_lifecycle.sh 45_knowledge_rename.sh 46_umbrella_knowledge.sh 99_knowledge_replace.sh 140_topics_partial_match.sh',
    'knowledge_external.go': '170_external_knowledge.sh 45_knowledge_rename.sh 46_umbrella_knowledge.sh',
    'knowledge_harvest.go': '45_knowledge_rename.sh 46_umbrella_knowledge.sh',
    'labels.go': '150_migrate_milestones.sh',
    'limit.go': '92_limits.sh',
    'migrate.go': '65_migrate_issues.sh 98_migrate_hv.sh 150_migrate_milestones.sh',
    'migrate_external.go': '170_external_knowledge.sh',
    'migrate_milestones.go': '150_migrate_milestones.sh 165_migrate_milestone_files.sh',
    'orchestrate.go': '103_orchestrate.sh',
    'plan_check.go': '125_plan_check.sh',
    'plan_pass.go': '122_acceptance_ids.sh',
    'plan_split.go': '182_plan_split.sh',
    'projects.go': '102_projects_registry.sh 139_projects_remove_ui.sh',
    'proof.go': '22_uncertain.sh 52_proof.sh 119_proof_record.sh',
    'quota_reporting.go': '92_limits.sh',
    'reap.go': '84_reap.sh',
    'receipt_show.go': '158_receipt_show.sh',
    'release.go': '14_release.sh 17_misc.sh 62_release_issues.sh 96_release_order.sh',
    'repo_edit.go': '15_umbrella.sh',
    'review_probe.go': '09_review.sh',
    'review.go': '09_review.sh 60_review_queue.sh 141_review_depth.sh',
    'root.go': '18_self_locate.sh',
    'round_bounce.go': '82_round_status.sh',
    'round_landing.go': '114_round_autopilot.sh',
    'round.go': '81_round_wait.sh 82_round_status.sh 85_round_start.sh',
    'round_architecture.go': '109_architecture_review.sh',
    'round_assign.go': '85_round_start.sh 88_round_tier.sh 163_round_batch.sh 167_round_bundle.sh',
    'round_escalate.go': '84_round_escalate.sh',
    'round_freeze.go': '172_round_freeze.sh',
    'round_reclaim.go': '87_round_return.sh 157_stale_attempt_fence.sh',
    'round_report.go': '89_solo_mode.sh 157_stale_attempt_fence.sh',
    'round_return.go': '87_round_return.sh',
    'round_review_relay.go': '49_worker_dispatch.sh',
    'round_scope.go': '153_round_scope_inferred.sh',
    'round_start.go': '85_round_start.sh 106_round_start_no_milestone.sh',
    'round_summary.go': '82_round_status.sh 172_round_freeze.sh',
    'round_switch.go': '95_orchestrator_switch.sh',
    'round_tick.go': '114_round_autopilot.sh 115_autopilot_architecture.sh',
    'round_verify_base.go': '172_round_freeze.sh',
    'round_watch.go': '108_round_watch.sh',
    'round_winddown.go': '89_dry_round.sh',
    'setup.go': '101_setup.sh',
    'ship.go': '08_ship.sh 35_undo.sh 60_review_queue.sh 63_pr.sh 80_iron_law.sh 86_merge_approval.sh',
    'skills.go': '04_skills.sh 94_agent_skills_spec.sh 148_skills_get.sh',
    'temproot.go': '171_projects_temp_dirs.sh',
    'testledger.go': '124_test_ledger.sh',
    'testlock.go': '168_test_lock.sh',
    'testrun.go': '117_test_run.sh 168_test_lock.sh',
    'tracker.go': '19_issue_release.sh 54_tracker_call.sh 57_tracker_adapters.sh',
    'tree.go': '75_init_umbrella.sh',
    'verdict.go': '78_verdicts.sh',
    'worker.go': '49_worker_dispatch.sh 67_worker_reset_guard.sh 131_gate_closes.sh 146_gate_review_missing.sh 118_worker_ci_gate.sh 123_worker_env_setup.sh 126_worker_no_verify.sh 143_slot_ports.sh',
    'worker_adopt.go': '134_gate_external_pr.sh',
    'worker_dispatch_task.go': '49_worker_dispatch.sh 110_dispatch_submit.sh',
    'worker_done.go': '121_worker_done.sh',
    'worker_inbox.go': '121_worker_done.sh',
    'worker_refs.go': '68_gate_pushed_refs.sh',
    'worker_reply.go': '49_worker_dispatch.sh',
    'worker_train.go': '111_worker_train.sh 142_worker_train_order.sh 118_worker_ci_gate.sh 126_worker_no_verify.sh',
    'worker_verified.go': '89_dry_round.sh',
}
EXAMPLES = {'internal/cli/' + name: sections.split() for name, sections in FAMILIES.items()}
EXAMPLES.update({
    'internal/extknowledge/extknowledge.go': ['170_external_knowledge.sh'],
    'internal/knowledge/ops.go': ['45_knowledge_rename.sh', '46_umbrella_knowledge.sh'],
    'internal/knowledge/decisions.go': ['03_decisions.sh'],
    'internal/knowledge/glossary.go': ['23_context.sh', '26_glossary_batch.sh'],
    'internal/knowledge/instructions.go': ['66_agents_md.sh'],
    'internal/hook/guard.go': ['90_orchestrator_hooks.sh'],
    'internal/pushhook/install.go': ['90_orchestrator_hooks.sh'],
})


def probe(root, paths, env=None):
    return subprocess.run(['bash', 'test/fast.sh', *paths], cwd=root,
                          env=dict(os.environ, FAST_DRY_RUN='1', FAST_PRINT_PATH_CHECKS='1', **(env or {})),
                          text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=60)


def checks(output):
    result = {}
    for line in output.splitlines():
        path, sep, check = line.partition('|')
        if sep:
            result.setdefault(path, set()).add(check)
    return result


# These exemptions name helpers rather than a CLI command. Their absence of a
# dedicated smoke scenario is reviewed explicitly; the literal-call check below
# applies to every command exemption, without an open-ended prose escape hatch.
HELPER_EXEMPTIONS = {'harvest_hint.go', 'report_keys.go', 'termstatus.go'}


def literal_smoke_references(commands, scripts):
    """Find literal command arguments through arbitrary wrappers, cheaply.

    This is a conservative reference check, not a shell interpreter: commands
    assembled from variables and indirect Go helper calls still need review.
    """
    words = {command: command.split() for command in commands}
    found = {command: set() for command in commands}
    separators = {'(', ')', ';', '&&', '||', '|', '&', '{', '}'}
    messages = {'echo', 'printf', 'pass', 'fail', 'grep', 'rg', 'sed', 'awk'}
    keywords = {'if', 'then', 'elif', 'else', 'do', '!'}
    for script in scripts:
        text = script.read_text().replace('\\\n', ' ')
        for line in text.splitlines():
            if line.lstrip().startswith('#') or not any(w[0] in line for w in words.values()):
                continue
            # Quoted command substitutions can be one shlex token; inspect
            # their contents too. Preserve tokens before an open multi-line quote.
            fragments = [line] + [line[m.end():] for m in re.finditer(r'\$\(', line)]
            for fragment in fragments:
                lexer = shlex.shlex(fragment, posix=True, punctuation_chars=True)
                lexer.whitespace_split = True
                tokens = []
                try:
                    tokens.extend(lexer)
                except ValueError:
                    pass
                for command, command_words in words.items():
                    for i in range(1, len(tokens) - len(command_words) + 1):
                        if tokens[i:i + len(command_words)] != command_words:
                            continue
                        start = max((j + 1 for j in range(i) if tokens[j] in separators), default=0)
                        prefix = [t for t in tokens[start:i] if t not in keywords and not re.match(r'^[A-Za-z_][A-Za-z0-9_]*=', t)]
                        if prefix and prefix[0] not in messages:
                            found[command].add(script.name)
    return found


class FastPathMappingTest(unittest.TestCase):
    def test_command_family_sections(self):
        result = probe(ROOT, EXAMPLES)
        self.assertEqual(result.returncode, 0, result.stdout)
        selected = checks(result.stdout)
        for path, sections in EXAMPLES.items():
            for section in sections:
                self.assertIn('section:' + section, selected.get(path, set()), path + '\n' + result.stdout)
        self.assertNotIn('section:66_agents_md.sh', selected['internal/cli/agents.go'])
        self.assertEqual(selected['internal/cli/labels.go'], {'grep-gate', 'section:150_migrate_milestones.sh'})

    def test_test_only_changes_skip_mapped_smoke_but_keep_grep(self):
        paths = ['internal/knowledge/hit_test.go', 'internal/plan/plan_test.go',
                 'internal/cli/milestone_test.go', 'internal/plan/testdata/golden/x.json',
                 'internal/knowledge/testdata/fixture.go']
        result = probe(ROOT, paths)
        self.assertEqual(result.returncode, 0, result.stdout)
        selected = checks(result.stdout)
        for path in paths:
            with self.subTest(path=path):
                self.assertIn('grep-gate', selected.get(path, set()), result.stdout)
                self.assertFalse(any(c.startswith('section:') for c in selected[path]), result.stdout)

    def test_cli_inventory_has_sections_or_a_reason(self):
        rows = {}
        exemptions = {}
        for line in (ROOT / 'test/fast-cli-sections.txt').read_text().splitlines():
            if not line or line.startswith('#'):
                continue
            name, value = line.split('|', 1)
            self.assertNotIn(name, rows)
            rows[name] = value
            if value.startswith('none:'):
                self.assertGreater(len(value.removeprefix('none:').strip()), 15, line)
                command = re.fullmatch(r'none: no smoke section invokes ([\w -]+); .+', value)
                if command:
                    exemptions[name] = command[1]
                else:
                    self.assertIn(name, HELPER_EXEMPTIONS, 'command exemptions must name the command: ' + line)
            else:
                self.assertTrue(value.split(), line)
                for section in value.split():
                    self.assertTrue((ROOT / 'test/sections' / section).is_file(), line)
        files = {p.name for p in (ROOT / 'internal/cli').glob('*.go') if not p.name.endswith('_test.go')}
        self.assertEqual(set(rows), files, 'classify every CLI source file; remove stale rows')
        references = literal_smoke_references(exemptions.values(), sorted((ROOT / 'test/sections').glob('*.sh')))
        for name, command in exemptions.items():
            self.assertFalse(references[command], f'{name}: false none: exemption for {command}: {sorted(references[command])}')

    def test_literal_reference_check_handles_wrappers_and_quoted_substitutions(self):
        with tempfile.TemporaryDirectory() as scratch:
            script = Path(scratch) / 'calls.sh'
            script.write_text('''# helper item template --kind bugs
pass "item template exists"
printf '%s' 'item template'
echo "prompts"
OUT=$(bc item template --kind bugs)
OUT="$(helper review probe -- true)"
"$ROTA_BIN" --json round \\\n  bounce 58
''')
            self.assertEqual(literal_smoke_references(['item template', 'review probe', 'round bounce', 'prompts'], [script]), {
                'item template': {'calls.sh'}, 'review probe': {'calls.sh'},
                'round bounce': {'calls.sh'}, 'prompts': set(),
            })
            script.write_text('# bc item template\necho "item template"\npass "review probe works"\n')
            self.assertEqual(literal_smoke_references(['item template', 'review probe'], [script]), {
                'item template': set(), 'review probe': set(),
            })

    def test_all_table_rows_use_the_real_mapper_without_go_discovery(self):
        result = subprocess.run(['bash', 'test/fast.sh'], cwd=ROOT, text=True,
                                env=dict(os.environ, FAST_PRINT_SECTION_MAP='1'),
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=True)
        witnesses = []
        for row in result.stdout.splitlines():
            pattern, section = row.split('|')
            self.assertTrue((ROOT / 'test/sections' / section).is_file(), row)
            matches = [p for p in ROOT.glob(pattern) if p.is_file() and not p.name.endswith('_test.go') and 'testdata' not in p.parts]
            self.assertTrue(matches, row)
            witnesses.append((str(matches[0].relative_to(ROOT)), 'section:' + section))
        with tempfile.TemporaryDirectory() as scratch:
            fake_go = Path(scratch) / 'go'
            fake_go.write_text('#!/bin/sh\necho unexpected-go-discovery >&2\nexit 99\n')
            fake_go.chmod(0o755)
            result = probe(ROOT, sorted({p for p, _ in witnesses}), {'PATH': scratch + os.pathsep + os.environ['PATH']})
        self.assertEqual(result.returncode, 0, result.stdout)
        selected = checks(result.stdout)
        for path, expected in witnesses:
            self.assertIn(expected, selected.get(path, set()), (path, expected, result.stdout))

    def test_new_cli_source_requires_a_mapping_or_explicit_reason(self):
        with tempfile.TemporaryDirectory() as scratch:
            root = Path(scratch)
            (root / 'test').mkdir()
            shutil.copyfile(ROOT / 'test/fast.sh', root / 'test/fast.sh')
            (root / 'internal/cli').mkdir(parents=True)
            (root / 'internal/cli/new_command.go').write_text('package cli\n')
            (root / 'test/fast-cli-sections.txt').write_text('')
            # Keep the old implementation's dependency boundary valid too:
            # the missing classification must fail on an assertion, not setup.
            (root / 'bin').mkdir()
            fake_go = root / 'bin/go'
            fake_go.write_text('#!/bin/sh\nexit 0\n')
            fake_go.chmod(0o755)
            env = {'PATH': str(root / 'bin') + os.pathsep + os.environ['PATH']}
            for fast_env in ({'FAST_PRINT_PATH_CHECKS': '1'}, {'FAST_DRY_RUN': '1'}):
                with self.subTest(mode=fast_env):
                    result = subprocess.run(['bash', 'test/fast.sh', 'internal/cli/new_command.go'], cwd=root,
                                            env=dict(os.environ, **env, **fast_env), text=True,
                                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=30)
                    self.assertNotEqual(result.returncode, 0, result.stdout)
                    self.assertIn('unmapped CLI source: internal/cli/new_command.go', result.stdout)
            (root / 'test/fast-cli-sections.txt').write_text('new_command.go|none: no smoke section invokes new command; covered by CLI package tests\n')
            result = probe(root, ['internal/cli/new_command.go'], env)
            self.assertEqual(result.returncode, 0, result.stdout)
            self.assertEqual(checks(result.stdout)['internal/cli/new_command.go'], {'grep-gate'})


if __name__ == '__main__':
    unittest.main()
