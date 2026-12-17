"""Run actual transformed Driver methods with synthetic clocks/PG; no IO/DB."""
import ast
import hashlib
import json
import os
from pathlib import Path
from types import SimpleNamespace
import unittest
from unittest import mock

import prehold_read_budget as patch


class GateError(RuntimeError):
    pass


def need(value, code):
    if not value:
        raise GateError(code)


class Clock:
    def __init__(self):
        self.elapsed = 0.0

    def monotonic(self):
        return 100.0 + self.elapsed

    def time(self):
        return 2000000.0 + self.elapsed

    def time_ns(self):
        return int(self.time() * 1e9)


class Journal:
    path = Path("/synthetic-not-created")

    def __init__(self):
        self.events = []
        self.snapshots = []

    def event(self, label, value):
        self.events.append((label, value))

    def snapshot(self, label, value):
        self.snapshots.append((label, value))
        return value


class PreholdReadBudgetTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        path = os.environ.get("HARNES_PREHOLD_DRIVER_SOURCE") or (
            Path(__file__).with_name("fixtures") / "prehold_driver_reference.py.txt")
        cls.original = Path(path).read_bytes().decode("utf-8")
        cls.modified = patch.transform(cls.original)

    def setUp(self):
        self.clock = Clock()
        self.auth = {"observed_counts": {"auth_sessions": 3, "auth_users": 2, "auth_tokens": 4}}
        self.ledger = {"tasks": [{"id": 7, "private_authority": "synthetic-secret"}],
                       "funding": [1], "events": [2], "allocations": [3], "future_field": {"all": True}}
        self.envelope = {"schema_before": {"schema": 1}, "ledger": self.ledger, "schema_after": {"schema": 1}}
        self.source_closure = {"old": {"main.go": "same"}, "candidate": {"main.go": "same"}}
        self.auth_calls = 0
        self.query_times = []
        self.query_durations = [0.0, 0.0]
        self.query_errors = {}
        self.query_after = None
        self.protected_calls = 0
        self.protection = SimpleNamespace(capture_sql=mock.Mock(return_value="unchanged-ledger-sql"),
            assert_schema_pair=mock.Mock(), validate_protection=mock.Mock())

        def capture_auth(**kwargs):
            self.auth_calls += 1
            kwargs["query"](database="synthetic", sql="unchanged-auth-sql", max_result_bytes=100)
            return {"snapshot": self.auth, "server_epoch": 2000000}

        self.auth_capture = SimpleNamespace(auth_files_for_revision=lambda _: self.source_closure["old"],
            capture_auth=capture_auth, MODULE_SHA256="module")
        self.evidence = SimpleNamespace(write_private=mock.Mock(), read_private=mock.Mock(return_value=self.auth))
        self.namespace = {"time": self.clock, "need": need, "Docker": lambda _: object(),
            "private_read": lambda *args: b"s"*32, "auth_capture": self.auth_capture, "evidence": self.evidence,
            "protection": self.protection,
            "binding": SimpleNamespace(OLD_SOURCE="old"), "REQUEST": "synthetic-scope", "Path": Path,
            "sha_file": lambda _: "snapshot-hash", "digest": lambda _: "ledger-hash",
            "OLD_RECOVERY_HEALTH_CONTRACT": "old_only_known_cpu_503_v1"}
        self.driver = self.make_driver(self.modified)

    def make_driver(self, source):
        tree = ast.parse(source)
        driver_node = next(node for node in tree.body if isinstance(node, ast.ClassDef) and node.name == "Driver")
        namespace = dict(self.namespace)
        exec(compile(ast.Module(body=[driver_node], type_ignores=[]), "actual-transformed-Driver", "exec"), namespace)
        config = {"timing": {"rpc_ms": 3000, "natural_wait_ms": 120000, "hold_ms": 11000,
                             "resume_margin_ms": 750, "recovery_reserve_ms": 6500},
                  "expires_at": self.clock.time()+100, "auth_hmac_key_file": "synthetic",
                  "auth_hmac_key_sha256": "synthetic", "runtime": {"auth_files_sha256": self.source_closure},
                  "domain": "synthetic", "nonce": "synthetic", "require_uid277": True}
        driver = namespace["Driver"](config, Journal())
        driver.env = {}
        driver.task_schema = {"schema": 1}

        def protected():
            self.protected_calls += 1

        def query(**kwargs):
            index = len(self.query_times)
            self.query_times.append(driver.timeout())
            self.clock.elapsed += self.query_durations[index]
            if self.query_after:
                self.query_after(index, driver)
            if index in self.query_errors:
                raise self.query_errors[index]
            return b"synthetic-auth"

        def ledger_json(sql):
            query(database="synthetic", sql=sql, max_result_bytes=32 << 20)
            return self.envelope

        driver.protected = protected
        driver.pg = SimpleNamespace(query=query, json=ledger_json)
        return driver

    def test_absolute_budget_is_shared_by_auth_and_ledger_and_protections_survive(self):
        self.query_durations = [7.0, 4.0]
        result = self.driver.capture("prehold", "old")
        self.assertAlmostEqual(self.query_times[0], 14.9)
        self.assertAlmostEqual(self.query_times[1], 7.9)
        self.assertEqual(result, {"auth": self.auth, "ledger": self.ledger})
        self.assertEqual(self.protected_calls, 1)
        self.protection.capture_sql.assert_called_once_with(self.driver.task_schema)
        self.assertEqual(self.protection.assert_schema_pair.call_count, 2)
        self.protection.validate_protection.assert_called_once_with(self.ledger, True)
        self.assertEqual(self.evidence.write_private.call_count, 1)
        self.assertIsNone(self.driver.prehold_read_deadline)
        self.assertEqual(self.driver.timeout(), 3.0)

    def test_fifteen_seconds_cannot_reset_or_accept_a_late_complete_read(self):
        for durations in ([14.95, 0], [7, 8], [0, 15]):
            with self.subTest(durations=durations):
                self.setUp()
                self.query_durations = durations
                with self.assertRaisesRegex(GateError, "prehold_protection_read_budget_exhausted"):
                    self.driver.capture("prehold", "old")
                self.assertIsNone(self.driver.prehold_read_deadline)
                self.assertFalse(any(label.endswith("-capture-complete") for label, _ in self.driver.j.events))

    def test_expiry_and_natural_wait_bound_the_single_deadline(self):
        for expiry, natural, expected in ((2, 120000, 1.9), (100, 4000, 3.9)):
            with self.subTest(expiry=expiry, natural=natural):
                self.setUp()
                self.driver.c["expires_at"] = self.clock.time()+expiry
                self.driver.c["timing"]["natural_wait_ms"] = natural
                self.driver.capture("prehold", "old")
                self.assertAlmostEqual(self.query_times[0], expected)
        self.driver.c["expires_at"] = self.clock.time()
        with self.assertRaisesRegex(GateError, "prehold_protection_read_budget_exhausted"):
            self.driver.capture("prehold", "old")

    def test_expiry_shortening_during_capture_is_not_bypassed(self):
        self.query_after = lambda index, driver: driver.c.update(expires_at=self.clock.time()-1) if index == 0 else None
        with self.assertRaisesRegex(GateError, "prehold_protection_read_budget_exhausted"):
            self.driver.capture("prehold", "old")
        self.assertEqual(len(self.query_times), 1)
        self.assertIsNone(self.driver.prehold_read_deadline)

    def test_approval_expiry_is_also_a_deadline(self):
        self.driver.approval_expires_at = self.clock.time()+2
        self.driver.capture("prehold", "old")
        self.assertAlmostEqual(self.query_times[0], 1.9)
        self.setUp()
        self.driver.approval_expires_at = self.clock.time()+2
        self.query_durations = [1, 1]
        with self.assertRaisesRegex(GateError, "prehold_protection_read_budget_exhausted"):
            self.driver.capture("prehold", "old")
        self.assertIsNone(self.driver.prehold_read_deadline)

    def test_prehold_refuses_every_transition_or_nested_scope_before_read(self):
        cases = ({"hold_start": 100}, {"recovering": True}, {"old_signal_possible": True},
                 {"old_exited": True}, {"candidate_may_write": True}, {"resumed": True},
                 {"reconciling": True}, {"inflight": "unknown"}, {"prehold_read_deadline": 110})
        for changes in cases:
            with self.subTest(changes=changes):
                self.setUp()
                for name, value in changes.items(): setattr(self.driver, name, value)
                with self.assertRaisesRegex(GateError, "prehold_protection_read_scope_refused"):
                    self.driver.capture("prehold", "old")
                self.assertEqual(self.query_times, [])
                self.assertEqual(self.protected_calls, 0)

    def test_held_recovery_and_reconciliation_use_identical_legacy_timeout(self):
        cases = ({"hold_start": 99.5}, {"hold_start": 99.5, "candidate_may_write": True},
                 {"hold_start": 99.5, "recovering": True, "recovery_deadline": 102.0},
                 {"old_signal_possible": True}, {"candidate_may_write": True}, {"reconciling": True})
        for changes in cases:
            with self.subTest(changes=changes):
                self.setUp()
                legacy = self.make_driver(self.original)
                for driver in (self.driver, legacy):
                    driver.c["recovery_health_contract"] = self.namespace["OLD_RECOVERY_HEALTH_CONTRACT"]
                for name, value in changes.items():
                    setattr(self.driver, name, value); setattr(legacy, name, value)
                self.driver.prehold_read_deadline = 115.0
                self.assertEqual(self.driver.timeout(), legacy.timeout())
        self.driver.prehold_read_deadline = None
        for phase in ("authoritative-cold", "preopen-warm", "recovered-old-warm"):
            self.setUp()
            self.driver.capture(phase, "old")
            self.assertEqual(self.query_times, [3.0, 3.0])

    def test_expensive_snapshot_cannot_publish_capture_complete_after_budget(self):
        original_snapshot = self.driver.j.snapshot
        def late_snapshot(label, value):
            self.clock.elapsed += 15
            return original_snapshot(label, value)
        self.driver.j.snapshot = late_snapshot
        with self.assertRaisesRegex(GateError, "prehold_protection_read_budget_exhausted"):
            self.driver.capture("prehold", "old")
        self.assertFalse(any(label.endswith("-capture-complete") for label, _ in self.driver.j.events))
        self.assertIsNone(self.driver.prehold_read_deadline)

    def test_existing_envelope_and_schema_rejections_still_fail_closed(self):
        self.envelope = {"ledger": self.ledger}
        with self.assertRaisesRegex(GateError, "task_capture_envelope_shape"):
            self.driver.capture("prehold", "old")
        self.protection.validate_protection.assert_not_called()
        self.assertIsNone(self.driver.prehold_read_deadline)
        self.setUp()
        self.protection.assert_schema_pair.side_effect = GateError("synthetic-schema-change")
        with self.assertRaisesRegex(GateError, "synthetic-schema-change"):
            self.driver.capture("prehold", "old")
        self.protection.validate_protection.assert_not_called()
        self.assertIsNone(self.driver.prehold_read_deadline)

    def test_final_timing_event_cannot_extend_a_successful_capture(self):
        original_event = self.driver.j.event
        def slow_event(label, value):
            if label == "protection-capture-timing":
                self.assertIsNone(self.driver.prehold_read_deadline)
                self.clock.elapsed += 15
            original_event(label, value)
        self.driver.j.event = slow_event
        with self.assertRaisesRegex(GateError, "prehold_protection_read_budget_exhausted"):
            self.driver.capture("prehold", "old")
        self.assertIsNone(self.driver.prehold_read_deadline)

    def test_unknown_ledger_error_is_not_retried_and_restores_before_failure_telemetry(self):
        self.query_durations = [1, 2]
        original = GateError("synthetic-secret-query-error")
        self.query_errors[1] = original
        with self.assertRaises(GateError) as raised:
            self.driver.capture("prehold", "old")
        self.assertIs(raised.exception, original)
        self.assertEqual(len(self.query_times), 2)
        self.assertIsNone(self.driver.prehold_read_deadline)
        self.protection.validate_protection.assert_not_called()
        timings = [(label, row) for label, row in self.driver.j.events if label.startswith("protection-")]
        self.assertEqual(timings[-2][1], {"phase": "prehold", "outcome": "failure", "wall_ms": 2000.0})
        self.assertEqual(timings[-1][1], {"phase": "prehold", "outcome": "failure", "wall_ms": 3000.0})
        self.assertNotIn("synthetic-secret", json.dumps(timings))

    def test_auth_and_journal_exceptions_restore_scope(self):
        self.query_errors[0] = RuntimeError("synthetic-auth-failure")
        with self.assertRaisesRegex(RuntimeError, "synthetic-auth-failure"):
            self.driver.capture("prehold", "old")
        self.assertIsNone(self.driver.prehold_read_deadline)
        self.assertEqual(len(self.query_times), 1)
        self.setUp()
        original_event = self.driver.j.event
        def failing_event(label, value):
            if label == "protection-capture-timing":
                self.assertIsNone(self.driver.prehold_read_deadline)
                raise RuntimeError("synthetic-journal-failure")
            original_event(label, value)
        self.driver.j.event = failing_event
        with self.assertRaisesRegex(RuntimeError, "synthetic-journal-failure"):
            self.driver.capture("prehold", "old")
        self.assertIsNone(self.driver.prehold_read_deadline)

    def test_exact_source_only_and_original_sql_call_is_preserved(self):
        with self.assertRaisesRegex(ValueError, "unreviewed_cutover_driver_source"):
            patch.transform(self.modified)
        self.assertEqual(hashlib.sha256(self.original.encode()).hexdigest(), patch.REVIEWED_SOURCE_SHA256)
        self.assertEqual(self.original.count("envelope=self.pg.json(protection.capture_sql(self.task_schema))"), 1)
        self.assertEqual(self.modified.count("envelope=self.pg.json(protection.capture_sql(self.task_schema))"), 1)


if __name__ == "__main__":
    unittest.main()
