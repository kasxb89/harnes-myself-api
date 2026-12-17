"""Compile the pinned actual generators and compare complete SQL; no DB/IO."""
import ast
from hashlib import sha256
from pathlib import Path
import sys
from types import ModuleType
import unittest
from unittest import mock

import protection_join_plan as patch


REFERENCE_SHA256 = '71c9b7e91adb62dbb9934404221d86540bad9305ef5d885b176652016fced45e'
OUTPUT_SHA256 = '7c3955b15c2fc1b0c238963498de5c26514bde92b6e0845628659916a28a159c'


def schema_fixture():
    # Include an unknown future authority column: the original full-schema
    # generator must continue to include it in the protected task identity.
    names = ['id', 'task_id', 'user_id', 'channel_id', 'quota', 'status',
             'start_time', 'finish_time', 'updated_at', 'progress', 'fail_reason',
             'data', 'private_data', 'created_at', 'submit_time', 'platform',
             'group', 'action', 'properties', 'future_private_authority']
    relations = []
    for name, columns, oid in (('tasks', names, 100), ('wallet_funding_requests', ['id', 'request_id'], 101)):
        relations.append({'name': name, 'namespace': 'public', 'oid': oid, 'relkind': 'r',
            'columns': [{'name': column, 'number': index+1, 'type_oid': 20 if column == 'id' else 25,
                'typmod': -1, 'collation_oid': 0, 'not_null': column == 'id', 'dropped': False,
                'attribute_sha256': 'a'*64, 'default_sha256': 'b'*64}
                for index, column in enumerate(columns)],
            'primary_key': {'valid': True, 'columns': ['id'], 'index_sha256': 'c'*64}})
    return {'schema_version': 1, 'relations': relations}


class ProtectionJoinPlanTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        fixtures = Path(__file__).with_name('fixtures')
        cls.original = (fixtures/'protection_r07_reference.py.txt').read_text(encoding='utf-8')
        reference = (fixtures/'reference_protection_r07_reference.py.txt').read_bytes()
        if sha256(reference).hexdigest() != REFERENCE_SHA256:
            raise AssertionError('frozen reference source changed')
        cls.modified = patch.transform(cls.original)
        cls.reference = ModuleType('reference_protection')
        exec(compile(reference, 'pinned-reference-protection', 'exec'), cls.reference.__dict__)
        cls.before, cls.after = {}, {}
        with mock.patch.dict(sys.modules, {'reference_protection': cls.reference}):
            exec(compile(cls.original, 'pinned-original-protection', 'exec'), cls.before)
            exec(compile(cls.modified, 'pinned-modified-protection', 'exec'), cls.after)

    def test_source_delta_is_only_the_three_local_settings(self):
        self.assertEqual(sha256(self.original.encode()).hexdigest(), patch.REVIEWED_SOURCE_SHA256)
        self.assertEqual(sha256(self.modified.encode()).hexdigest(), OUTPUT_SHA256)
        self.assertEqual(self.modified.count(patch.CAPTURE_JOIN_PLAN_SQL_PREFIX), 1)
        self.assertEqual(self.modified.replace(patch.CAPTURE_JOIN_PLAN_SQL_PREFIX, '', 1), self.original)

    def test_actual_compiled_generator_full_sql_is_exact_after_prefix_removal(self):
        schema = schema_fixture()
        original = self.before['capture_sql'](schema)
        modified = self.after['capture_sql'](schema)
        self.assertEqual(modified, patch.pin_capture_join_plan(original))
        self.assertEqual(modified[len(patch.CAPTURE_JOIN_PLAN_SQL_PREFIX):], original)
        self.assertEqual(self.after['protection_sql'](schema), self.before['protection_sql'](schema))

    def test_source_guards_and_all_protected_outputs_are_unchanged(self):
        sql = self.after['capture_sql'](schema_fixture())
        for guard in ("current_setting('transaction_read_only') <> 'on'",
                      "current_setting('transaction_isolation') <> 'repeatable read'",
                      'source_bound_readonly_snapshot_required',
                      'complete_schema_closure_changed_before_capture',
                      'complete_schema_closure_changed_after_capture',
                      'pg_column_size(ledger)>33554432',
                      'SELECT current_setting(\'harnes.task_capture_envelope\')::json'):
            self.assertIn(guard, sql)
        for field in ('future_private_authority', 'private_identity', 'identity_hash',
                      'lot_identity_hash', 'policy_options', 'uid277_tasks', 'uid277_events',
                      '4208,4209,4214,4215', '733227,733229,733435,733563'):
            self.assertIn(field, sql)
        for validator in ('validate_protection', 'compare_protection', 'task_private_identity_shape'):
            self.assertIs(self.after[validator], self.before[validator])

    def test_no_extra_remote_import_or_changed_ledger_function(self):
        before = ast.parse(self.original)
        after = ast.parse(self.modified)
        imports = lambda tree: [ast.dump(n, include_attributes=False) for n in tree.body
                                if isinstance(n, (ast.Import, ast.ImportFrom))]
        self.assertEqual(imports(before), imports(after))
        for name in ('schema_closure_sql', 'validate_schema_closure', 'assert_schema_pair',
                     '_optimized_sql', 'protection_sql'):
            node = lambda tree: next(n for n in tree.body if isinstance(n, ast.FunctionDef) and n.name == name)
            self.assertEqual(ast.dump(node(before), include_attributes=False),
                             ast.dump(node(after), include_attributes=False))

    def test_wrong_or_repeated_source_fails_closed(self):
        for source in (self.original+'\n', self.original.replace('transaction_read_only', 'transaction_read_write'),
                       self.modified, '', b'not-text'):
            with self.subTest(source_type=type(source).__name__):
                with self.assertRaisesRegex(ValueError, 'unreviewed_protection_generator_source'):
                    patch.transform(source)

    def test_partial_or_altered_ro_rr_capture_is_not_supported_by_query_helper(self):
        original = self.before['capture_sql'](schema_fixture())
        for query in (self.before['protection_sql'](schema_fixture()),
                      original.replace("transaction_read_only') <> 'on'", "transaction_read_only') <> 'off'"),
                      original.replace("transaction_isolation') <> 'repeatable read'", "transaction_isolation') <> 'read committed'"),
                      patch.pin_capture_join_plan(original), None):
            with self.assertRaisesRegex(ValueError, 'reviewed_complete_ro_rr_capture_required'):
                patch.pin_capture_join_plan(query)


if __name__ == '__main__':
    unittest.main()
