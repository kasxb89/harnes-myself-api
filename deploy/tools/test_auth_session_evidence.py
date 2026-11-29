"""Synthetic rows only: never reads real sessions, credentials, DB or network."""
import copy
import json
import os
import stat
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import auth_session_evidence as evidence

KEY = b"synthetic-scope-key-not-a-credential" * 2
NOW = 2000000
POLICY = evidence.effective_policy(86400, 7)


def session(sid="synthetic-valid", **changes):
    row = {"sid": sid, "user_id": 7, "version": 1, "user_auth_version": 3,
           "status": "active", "refresh_hash": "synthetic-secret-refresh-current",
           "previous_refresh_hash": "synthetic-secret-refresh-previous",
           "previous_valid_until": NOW - 2, "login_method": "password",
           "ip": "192.0.2.99", "user_agent": "synthetic-private-agent",
           "created_at": NOW - 90000, "last_active_at": NOW - 10,
           "expires_at": NOW + 1000, "revoked_at": 0, "revoked_reason": ""}
    return dict(row, **changes)


def guards():
    groups = {name: [{field: "synthetic-" + field for field in fields}]
              for name, fields in evidence.GUARD_FIELDS.items()}
    groups["auth_users"][0].update(id=7, auth_version=3, status=1, role=10)
    groups["auth_tokens"][0].update(id=8, user_id=7, key="synthetic-private-token-key", status=1)
    return groups


def snapshot(rows, now=NOW, groups=None, key=KEY, counts=None):
    groups = groups if groups is not None else guards()
    return evidence.capture(rows, key=key, scope="synthetic-future-release",
        observed_server_time=now, policy=POLICY, protected_groups=groups,
        observed_counts=counts if counts is not None else {
            "auth_sessions": len(rows), **{name: len(values) for name, values in groups.items()}})


class AuthSessionEvidenceTests(unittest.TestCase):
    def test_unchanged_valid_and_only_documented_activity_change_pass(self):
        before = snapshot([session()])
        after = snapshot([session(last_active_at=NOW + 1)], NOW + 2)
        self.assertEqual(evidence.compare(before, after, key=KEY)["status"], "PASS")
        self.assertEqual(before["rows"][0]["protected_hmac"], after["rows"][0]["protected_hmac"])

    def test_known_expired_and_old_revoked_removals_are_proven_eligible(self):
        rows = [session("expired", expires_at=NOW - 1),
                session("old-revoked", status="revoked", revoked_at=NOW - 7 * 86400 - 1),
                session()]
        result = evidence.compare(snapshot(rows), snapshot([session()], NOW + 1), key=KEY)
        self.assertEqual(result["status"], "PASS")
        self.assertEqual(len(result["proven_eligible_removals"]), 2)
        self.assertEqual({r["reasons"][0] for r in result["proven_eligible_removals"]},
                         {"expired", "old_revoked"})
        self.assertFalse(result["cleanup_execution_or_historical_incident_cause_proven"])

    def test_active_nonexpired_removal_and_new_identity_fail(self):
        for after in ([], [session("replacement")]):
            with self.subTest(after_count=len(after)):
                result = evidence.compare(snapshot([session()]), snapshot(after, NOW + 1), key=KEY)
                self.assertEqual(result["status"], "FAIL")
                self.assertTrue(result["failures"])

    def test_retained_refresh_versions_keys_and_unknown_fields_are_protected(self):
        changes = ({"refresh_hash": "different"}, {"previous_refresh_hash": "different"},
                   {"previous_valid_until": NOW + 50}, {"version": 2},
                   {"user_auth_version": 4}, {"ip": "192.0.2.100"},
                   {"revoked_reason": "changed"}, {"future_auth_field": "changed"})
        for change in changes:
            with self.subTest(fields=list(change)):
                self.assertEqual(evidence.compare(snapshot([session()]),
                    snapshot([session(**change)]), key=KEY)["status"], "FAIL")
        before = snapshot([session()])
        for group, field in (("auth_tokens", "key"), ("auth_users", "auth_version")):
            groups = guards()
            groups[group][0][field] = "changed"
            self.assertEqual(evidence.compare(before, snapshot([session()], groups=groups), key=KEY)["status"], "FAIL")

    def test_missing_old_rows_wrong_key_and_manifest_tamper_stay_unknown(self):
        after = snapshot([session()])
        for old in (None, {"rows": 301, "sha256": "0" * 64}):
            self.assertEqual(evidence.compare(old, after, key=KEY)["status"], "UNKNOWN")
        tampered = copy.deepcopy(after)
        tampered["rows"][0]["expires_at"] = 0
        self.assertEqual(evidence.compare(tampered, after, key=KEY)["status"], "UNKNOWN")
        self.assertEqual(evidence.compare(after, after, key=b"different-key" * 4)["status"], "UNKNOWN")
        self.assertEqual(evidence.compare(after, snapshot([session()], NOW - 1), key=KEY)["status"], "UNKNOWN")

    def test_exact_expiry_retention_issuance_revoking_and_nonpositive_boundaries(self):
        old = NOW - 7 * 86400
        cases = [
            ({"expires_at": NOW}, False),  # Auth expiry <=; cleanup strictly <.
            ({"expires_at": NOW - 1}, True),
            ({"expires_at": 0}, True),
            ({"expires_at": -1}, True),
            ({"expires_at": NOW - 1, "created_at": 0}, True),
            ({"expires_at": NOW - 1, "created_at": -1}, True),
            ({"revoked_at": old - 1}, False),
            ({"expires_at": NOW - 1, "created_at": NOW - 86400}, True),
            ({"expires_at": NOW - 1, "created_at": NOW - 86400 + 1}, False),
            ({"status": "revoked", "revoked_at": old}, False),
            ({"status": "revoked", "revoked_at": old - 1}, True),
            ({"status": "revoked", "revoked_at": old + 1, "expires_at": NOW - 1}, False),
            ({"status": "revoked", "revoked_at": 0, "expires_at": NOW - 1}, True),
            ({"status": "revoked", "revoked_at": -1, "expires_at": NOW - 1}, True),
            ({"status": "revoked", "revoked_at": 0}, False),
            ({"status": "revoking", "revoked_at": old - 1}, False),
            ({"status": "revoking", "expires_at": NOW - 1}, True),
            ({"status": "revoking", "expires_at": NOW}, False),
        ]
        for changes, allowed in cases:
            with self.subTest(changes=changes):
                before = snapshot([session(**changes)])
                result = evidence.compare(before, snapshot([], NOW + 1000), key=KEY)
                self.assertEqual(result["status"], "PASS" if allowed else "FAIL")
        # No warm-clock inference: valid before, expired during the window.
        before = snapshot([session(expires_at=NOW + 1)])
        self.assertEqual(evidence.compare(before, snapshot([], NOW + 2), key=KEY)["status"], "FAIL")

    def test_serialized_evidence_contains_no_credential_identity_or_ip_plaintext(self):
        row = session()
        output = json.dumps(snapshot([row]))
        for secret in (row["sid"], row["refresh_hash"], row["previous_refresh_hash"],
                       row["ip"], row["user_agent"], "synthetic-private-token-key"):
            self.assertNotIn(secret, output)
        self.assertNotIn("\"user_id\":", output)
        self.assertEqual(len(snapshot([row])["rows"][0]["identity_hmac"]), 64)

    def test_input_completeness_duplicates_policy_and_size_bounds(self):
        incomplete = session()
        del incomplete["previous_refresh_hash"]
        cases = ([incomplete], [session(), session()], [session(status=True)],
                 [session(expires_at=True)], [session(user_agent="x" * 16384)])
        for rows in cases:
            with self.subTest(count=len(rows)):
                with self.assertRaises(ValueError):
                    snapshot(rows)
        for window, days in ((0, 7), (-1, 7), (86400, 0), (86400, -1),
                             (8 * 86400, 7), (1, 1 << 63)):
            with self.subTest(settings=(window, days)):
                with self.assertRaises(ValueError):
                    evidence.effective_policy(window, days)
        with mock.patch.object(evidence, "MAX_ROWS", 1):
            with self.assertRaises(ValueError):
                snapshot([session("one"), session("two")])
        with self.assertRaises(ValueError):
            snapshot([], groups={})
        partial = guards()
        del partial["auth_users"][0]["password"]
        with self.assertRaises(ValueError):
            snapshot([], groups=partial)
        with self.assertRaises(ValueError):
            snapshot([], counts={"auth_sessions": 1, "auth_users": 1, "auth_tokens": 1})
        with self.assertRaises(ValueError):
            snapshot([session(status="unknown-secret")])
        with self.assertRaises(ValueError):
            snapshot([], now=0)
        # Authenticated internally inconsistent evidence is still rejected.
        malformed = snapshot([session()])
        malformed["rows"][0]["unauthenticatable"] = True
        unsigned = {k: v for k, v in malformed.items() if k != "manifest_hmac"}
        malformed["manifest_hmac"] = evidence.digest(KEY, "manifest", unsigned)
        self.assertEqual(evidence.compare(malformed, snapshot([]), key=KEY)["status"], "UNKNOWN")

    def test_root_private_persistence_is_exclusive_bounded_and_no_symlinks(self):
        snap = snapshot([session()])
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary).resolve()
            directory.chmod(0o700)
            path = directory / "cold.json"
            # Synthetic only: test root ownership predicates without real credentials.
            real_lstat = evidence.Path.lstat
            real_fstat = os.fstat
            def root_lstat(p):
                values = list(real_lstat(p)); values[4] = 0
                return os.stat_result(values)
            def root_fstat(fd):
                values = list(real_fstat(fd)); values[4] = 0
                return os.stat_result(values)
            with mock.patch.object(evidence.os, "geteuid", return_value=0), \
                    mock.patch.object(evidence.Path, "lstat", root_lstat), \
                    mock.patch.object(evidence.os, "fstat", root_fstat):
                evidence.write_private(path, snap, key=KEY)
                self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600)
                self.assertEqual(evidence.read_private(path, key=KEY), snap)
                with self.assertRaises(FileExistsError):
                    evidence.write_private(path, snap, key=KEY)
                link = directory / "link.json"
                link.symlink_to(path)
                with self.assertRaises(OSError):
                    evidence.read_private(link, key=KEY)
                with self.assertRaises(ValueError):
                    with mock.patch.object(evidence, "MAX_EVIDENCE_BYTES", 20):
                        evidence.read_private(path, key=KEY)
            with mock.patch.object(evidence.os, "geteuid", return_value=1):
                with self.assertRaises(ValueError):
                    evidence.write_private(directory / "denied.json", snap, key=KEY)


if __name__ == "__main__":
    unittest.main()
