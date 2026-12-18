"""Pure source-generation boundaries; no release/fixture/database execution.

Run with python3 -B deploy/tools/test_parameter_release_sources.py.
"""
import contextlib
import copy
import importlib.util
import io
import json
import os
from pathlib import Path
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location(
    'parameter_release_sources', Path(__file__).with_name('parameter_release_sources.py'))
subject = importlib.util.module_from_spec(spec)
spec.loader.exec_module(subject)


class ParameterReleaseSourceTests(unittest.TestCase):
    @unittest.skipUnless(os.environ.get('PARAMETER_RELEASE_TEMPLATE_PATH'), 'explicit frozen template source not supplied')
    def test_exact_pinned_component_gets_only_pure_source_hooks(self):
        config = {'template_generator': {'path': os.environ['PARAMETER_RELEASE_TEMPLATE_PATH'],
                                          'sha256': subject.R09_GENERATOR_SHA}}
        with patch.object(subject, 'validate_inputs') as validate:
            module = subject.load_component(config)
        validate.assert_called_once_with(config, module)
        self.assertIn('validate_approved_diff', module.validate_evidence.__code__.co_names)
        self.assertIn('parameter_reviewed_closures', module.generate.__code__.co_names)
        self.assertNotEqual(module.__name__, '__main__')

    def test_default_does_not_read_load_write_or_generate(self):
        stream = io.StringIO()
        with patch.object(subject, 'read', side_effect=AssertionError('unexpected input read')), \
                patch.object(subject, 'generate', side_effect=AssertionError('unexpected generation')), \
                contextlib.redirect_stdout(stream):
            subject.main([])
        result = json.loads(stream.getvalue())
        self.assertEqual(result, {'status': 'SOURCE_ONLY_NO_INPUT_READ_OR_ACTION', 'execution': 0, 'approvals': 0})

    def test_unbound_nondefault_modes_do_not_read(self):
        for args in (['--emit'], ['--check-only'], ['--output', '/not-written']):
            with self.subTest(args=args), patch.object(subject, 'read', side_effect=AssertionError('unexpected read')):
                with self.assertRaisesRegex(ValueError, 'bindings_required'):
                    subject.main(args)

    def test_complete_source_diff_not_whitelist_prefix(self):
        before = {'main.go': 'a' * 64, 'pkg/ycapi/a.go': 'b' * 64}
        after = {**before, 'pkg/ycapi/a.go': 'c' * 64, 'new.go': 'd' * 64}
        rows = subject.changed_rows(before, after)
        review = {'status': subject.DIFF_STATUS, 'base_source': subject.BASE_SOURCE,
                  'candidate_source': 'e' * 40, 'stage1_policy_unchanged': True,
                  'production_execution': False, 'changed_files': rows}
        with patch.object(subject, 'ref', return_value=(b'review', review)):
            self.assertEqual(subject.validate_approved_diff({'approved_diff_review': {}}, before, after, 'e' * 40), subject.sha(b'review'))
            with self.assertRaisesRegex(ValueError, 'every_changed_source'):
                subject.validate_approved_diff({'approved_diff_review': {}}, before,
                                               {**after, 'unreviewed.go': 'f' * 64}, 'e' * 40)
            review['changed_files'] = rows[:-1]
            with self.assertRaisesRegex(ValueError, 'every_changed_source'):
                subject.validate_approved_diff({'approved_diff_review': {}}, before, after, 'e' * 40)

    def test_source_pair_is_bound_to_both_manifest_hashes(self):
        old_hash, new_hash = subject.sha(b'old'), subject.sha(b'new')
        refs = {'old': {'path': '/old', 'sha256': old_hash},
                'candidate': {'path': '/new', 'sha256': new_hash}}
        with patch.object(subject, 'read', side_effect=[b'old', b'new']):
            self.assertEqual(subject.source_pair(refs, old_hash, new_hash), (b'old', b'new'))
        refs['candidate']['sha256'] = 'f' * 64
        with patch.object(subject, 'read', side_effect=[b'old', b'new']):
            with self.assertRaisesRegex(ValueError, 'bound_to_manifests'):
                subject.source_pair(refs, old_hash, new_hash)

    def test_strict_resource_formula_preserves_equality_and_floor(self):
        gib = 1 << 30
        subject.strict_resource_inputs({'used': 91 * gib, 'available': 9 * gib})
        for live in ({'used': 92 * gib, 'available': 8 * gib},
                     {'used': 0, 'available': 3 * gib},
                     {'used': 90.0, 'available': 10 * gib}):
            with self.subTest(live=live), self.assertRaises(ValueError):
                subject.strict_resource_inputs(live)

    def test_cleanup_full_body_ignores_string_comment_and_rune_braces(self):
        function = b'''func CleanupExpiredMediaGenerationAssets(x int) (int, error) {
            text := `
func misleading() { }
            `
            quoted := "escaped \\\" }"
            runeValue := '{'
            // } ignored comment
            /* } ignored block */
            if x > 0 { return x, nil }
            return len(text + quoted) + int(runeValue), nil
        }'''
        self.assertEqual(subject.cleanup_function(b'package x\n' + function + b'\nfunc later() {}'), function)
        with self.assertRaisesRegex(ValueError, 'complete_asset_cleanup_function'):
            subject.cleanup_function(function[:-1])

    def closure_fixture(self):
        before = {'main.go': 'a' * 64, 'auth.go': 'b' * 64,
                  subject.SESSION_ROUTE: 'c' * 64, subject.ASSET_SOURCE: 'd' * 64,
                  'service/task_polling.go': 'e' * 64}
        after = {**before, subject.SESSION_ROUTE: 'f' * 64, subject.ASSET_SOURCE: '0' * 64}
        auth = {'old': {key: before[key] for key in ('main.go', 'auth.go')},
                'candidate': {key: before[key] for key in ('main.go', 'auth.go')}}
        asset = {'old': {key: before[key] for key in (subject.ASSET_SOURCE, 'service/task_polling.go')},
                 'candidate': {key: before[key] for key in (subject.ASSET_SOURCE, 'service/task_polling.go')}}
        old_auth = {**auth['old'], subject.SESSION_ROUTE: before[subject.SESSION_ROUTE]}
        new_auth = {key: after[key] for key in old_auth}
        new_asset = {key: after[key] for key in asset['old']}
        old_routes = b'package middleware\nvar routes = map[string]int{\n}\n'
        new_routes = old_routes.replace(b'}\n', subject.SESSION_DECLARATION.encode() + b'}\n')
        old_asset = b'package service\nfunc before() {}\nfunc CleanupExpiredMediaGenerationAssets(x int) (int, error) {\n return x, nil\n}\n'
        new_asset_source = old_asset.replace(b'func before() {}', b'func before() { /* new published contract path */ }')
        review = {'status': subject.CLOSURE_STATUS, 'base_source': subject.BASE_SOURCE,
                  'candidate_source': '1' * 40, 'stage1_policy_options_channels_abilities_unchanged': True,
                  'auth_predicates_and_asset_cleanup_unchanged': True, 'production_execution': False,
                  'auth_source_closure': {'old': old_auth, 'candidate': new_auth},
                  'asset_source_closure': {'old': asset['old'], 'candidate': new_asset},
                  'changed_source_pairs': {subject.SESSION_ROUTE: {}, subject.ASSET_SOURCE: {}},
                  'asset_cleanup_function_sha256': subject.sha(subject.cleanup_function(old_asset))}
        pairs = {subject.SESSION_ROUTE: (old_routes, new_routes),
                 subject.ASSET_SOURCE: (old_asset, new_asset_source)}
        return before, after, auth, asset, review, pairs

    def test_reviewed_closures_add_new_route_without_ignoring_auth(self):
        before, after, auth, asset, review, pairs = self.closure_fixture()
        config = {'protection_source_review': {}, '_candidate_source': '1' * 40}
        with patch.object(subject, 'ref', return_value=(b'review', review)), \
                patch.object(subject, 'source_pair', side_effect=lambda row, old, new:
                             pairs[subject.SESSION_ROUTE] if old == before[subject.SESSION_ROUTE] else pairs[subject.ASSET_SOURCE]):
            actual_auth, actual_asset = subject.reviewed_closures(config, before, after, auth, asset)
            self.assertEqual(actual_auth, review['auth_source_closure'])
            self.assertEqual(actual_asset, review['asset_source_closure'])
            self.assertIn(subject.SESSION_ROUTE, actual_auth['old'])
            self.assertEqual(actual_auth['candidate']['auth.go'], before['auth.go'])

    def test_extra_auth_change_and_modified_cleanup_are_rejected(self):
        before, after, auth, asset, review, pairs = self.closure_fixture()
        config = {'protection_source_review': {}, '_candidate_source': '1' * 40}
        with patch.object(subject, 'ref', return_value=(b'review', review)):
            with self.assertRaisesRegex(ValueError, 'unexpected_auth'):
                subject.reviewed_closures(config, before, {**after, 'auth.go': '2' * 64}, auth, asset)
        old_routes, new_routes = pairs[subject.SESSION_ROUTE]
        old_asset, new_asset = pairs[subject.ASSET_SOURCE]
        for pair_values, label in (([(old_routes, new_routes + b'// different auth logic\n'), (old_asset, new_asset)], 'only_session_only'),
                                   ([(old_routes, new_routes), (old_asset, new_asset.replace(b'return x, nil', b'return 0, nil'))], 'cleanup_function')):
            with self.subTest(label=label), patch.object(subject, 'ref', return_value=(b'review', copy.deepcopy(review))), \
                    patch.object(subject, 'source_pair', side_effect=pair_values):
                with self.assertRaisesRegex(ValueError, label):
                    subject.reviewed_closures(config, before, after, auth, asset)


if __name__ == '__main__':
    unittest.main()
