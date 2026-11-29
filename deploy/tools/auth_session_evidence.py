"""Offline, source-bound auth evidence; no DB, network, auth or resume actions.

Callers supply complete raw DB session rows in memory, observed server time,
verified effective settings and strict existing user/token auth projections.
Only last_active_at is excluded. Persist only the HMAC evidence, never raw rows.
"""
from __future__ import annotations

import hashlib
import hmac
import json
import os
import re
import stat
from pathlib import Path

REVIEWED_SOURCE = "4ecb46f82a74364572d7a772149113a65bad2fc5"
POLICY = "user-session-cleanup-4ec-v1"
MAX_ROWS = 10000
MAX_ROW_BYTES = 16384
MAX_INPUT_BYTES = 16 * 1024 * 1024
MAX_EVIDENCE_BYTES = 8 * 1024 * 1024
INT64_MAX = (1 << 63) - 1
REQUIRED_FIELDS = frozenset((
    "sid", "user_id", "version", "user_auth_version", "status", "refresh_hash",
    "previous_refresh_hash", "previous_valid_until", "login_method", "ip",
    "user_agent", "created_at", "last_active_at", "expires_at", "revoked_at",
    "revoked_reason",
))
GUARD_FIELDS = {
    "auth_users": frozenset(("id", "username", "email", "auth_version", "password", "role",
        "status", "group", "phone_e164", "deleted_at", "access_token", "access_token_created_at",
        "github_id", "discord_id", "oidc_id", "wechat_id", "telegram_id")),
    "auth_tokens": frozenset(("id", "user_id", "key", "status", "name", "created_time", "group",
        "expired_time", "unlimited_quota", "model_limits_enabled", "model_limits", "allow_ips",
        "cross_group_retry", "auto_groups", "allow_user_quota_query", "deleted_at")),
}
STATUSES = frozenset(("active", "revoking", "revoked"))
TIME_FIELDS = ("expires_at", "created_at", "revoked_at")
INT_FIELDS = TIME_FIELDS + ("user_id", "version", "user_auth_version",
                           "previous_valid_until", "last_active_at")
HEX = re.compile(r"[0-9a-f]{64}\Z")


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"),
                      ensure_ascii=False, allow_nan=False).encode("utf-8")


def require(condition, message):
    if not condition:
        raise ValueError(message)  # Never include input values or credentials.


def integer(value, positive=False):
    require(type(value) is int and -INT64_MAX - 1 <= value <= INT64_MAX,
            "Expected bounded int64")
    require(not positive or value > 0, "Expected positive server time or setting")
    return value


def digest(key, domain, value):
    require(type(key) is bytes and 32 <= len(key) <= 128,
            "Caller-owned HMAC key must contain 32..128 bytes")
    return hmac.new(key, domain.encode() + b"\0" + canonical(value), hashlib.sha256).hexdigest()


def effective_policy(issuance_window_seconds, revoked_retention_days):
    """Supply effective runtime values, not unvalidated env strings or guesses."""
    window = integer(issuance_window_seconds, positive=True)
    days = integer(revoked_retention_days, positive=True)
    require(days <= INT64_MAX // 86400 and window <= days * 86400,
            "Settings differ from validated effective runtime settings")
    return {"name": POLICY, "reviewed_source": REVIEWED_SOURCE,
            "issuance_window_seconds": window, "revoked_retention_days": days}


def cleanup_reasons(status, expires_at, created_at, revoked_at, server_time, policy):
    """Exact 4ec model/user_session.go predicates, including zero/negative times."""
    cutoff = server_time - policy["issuance_window_seconds"]
    revoked_before = server_time - policy["revoked_retention_days"] * 86400
    reasons = []
    if (expires_at < server_time and created_at <= cutoff
            and (status != "revoked" or revoked_at <= 0 or revoked_at < revoked_before)):
        reasons.append("expired")
    if (status == "revoked" and revoked_at > 0 and revoked_at < revoked_before
            and created_at <= cutoff):
        reasons.append("old_revoked")
    return reasons


def capture(session_rows, *, key, scope, observed_server_time, policy, protected_groups, observed_counts):
    """Build authenticated evidence only; callers attest complete consistent reads.

    protected_groups must contain the existing strict auth_users/auth_tokens
    projections. They are HMACed in full; this module adds no activity exceptions.
    """
    require(type(scope) is str and re.fullmatch(r"[A-Za-z0-9_.:-]{1,160}", scope),
            "Bounded fresh scope required")
    now = integer(observed_server_time, positive=True)
    require(type(policy) is dict and policy == effective_policy(
        policy.get("issuance_window_seconds"), policy.get("revoked_retention_days")),
        "Unknown cleanup policy or reviewed source")
    require(type(session_rows) is list and len(session_rows) <= MAX_ROWS,
            "Session row limit exceeded or incomplete input shape")
    require(type(protected_groups) is dict and 2 <= len(protected_groups) <= 16
            and {"auth_users", "auth_tokens"} <= protected_groups.keys(),
            "Complete strict user/token auth projections required")
    require(type(observed_counts) is dict and set(observed_counts) == {"auth_sessions", *protected_groups}
            and all(type(n) is int and 0 <= n <= MAX_ROWS for n in observed_counts.values())
            and observed_counts["auth_sessions"] == len(session_rows)
            and all(observed_counts[name] == len(rows) for name, rows in protected_groups.items()),
            "Independent consistent observed counts required; never truncate")
    evidence_rows = []
    identities = set()
    total = 0
    for row in session_rows:
        require(type(row) is dict and REQUIRED_FIELDS <= row.keys(),
                "Complete raw DB session row required (not public UserSession JSON)")
        raw = canonical(row)
        total += len(raw)
        require(len(raw) <= MAX_ROW_BYTES and total <= MAX_INPUT_BYTES,
                "Raw auth evidence input size limit exceeded")
        require(type(row["sid"]) is str and 1 <= len(row["sid"].encode()) <= 256
                and type(row["status"]) is str and row["status"] in STATUSES,
                "Invalid session identity/status shape")
        for name in INT_FIELDS:
            integer(row[name])
        identity = digest(key, "session-id:" + scope, row["sid"])
        require(identity not in identities, "Duplicate session identity")
        identities.add(identity)
        protected = {name: value for name, value in row.items() if name != "last_active_at"}
        item = {"identity_hmac": identity,
                "protected_hmac": digest(key, "session-protected:" + scope, protected),
                "protected_fields": sorted(protected), "status": row["status"],
                **{name: row[name] for name in TIME_FIELDS}}
        item["unauthenticatable"] = (row["status"] != "active" or row["revoked_at"] != 0
                                      or row["expires_at"] <= now)
        item["cleanup_reasons"] = cleanup_reasons(row["status"], row["expires_at"],
            row["created_at"], row["revoked_at"], now, policy)
        evidence_rows.append(item)
    guards = {}
    for name, rows in protected_groups.items():
        require(type(name) is str and re.fullmatch(r"[a-z_]{1,64}", name)
                and type(rows) is list and len(rows) <= MAX_ROWS,
                "Bounded named strict auth projection required")
        encoded = []
        for row in rows:
            require(type(row) is dict and GUARD_FIELDS.get(name, frozenset()) <= row.keys(),
                    "Complete source-bound strict auth projection required")
            value = canonical(row)
            total += len(value)
            require(len(value) <= MAX_ROW_BYTES and total <= MAX_INPUT_BYTES,
                    "Raw auth evidence input size limit exceeded")
            encoded.append(value.decode())
        guards[name] = {"rows": len(rows), "required_fields": sorted(GUARD_FIELDS.get(name, ())), "hmac": digest(key, "guard:" + scope + ":" + name, sorted(encoded))}
    result = {"schema": 1, "scope": scope, "policy": policy,
              "observed_server_time": now, "observed_counts": dict(observed_counts), "excluded_session_fields": ["last_active_at"],
              "key_id_hmac": digest(key, "key-id", scope),
              "rows": sorted(evidence_rows, key=lambda row: row["identity_hmac"]),
              "protected_groups": guards}
    result["manifest_hmac"] = digest(key, "manifest", result)
    require(len(canonical(result)) <= MAX_EVIDENCE_BYTES, "Evidence size limit exceeded")
    return result


def verify(evidence, key):
    """Authenticate evidence and validate predicate witnesses before comparison."""
    require(type(evidence) is dict and len(canonical(evidence)) <= MAX_EVIDENCE_BYTES,
            "Missing or oversized per-row evidence")
    unsigned = {k: v for k, v in evidence.items() if k != "manifest_hmac"}
    require(type(evidence.get("manifest_hmac")) is str and hmac.compare_digest(
        digest(key, "manifest", unsigned), evidence["manifest_hmac"]),
        "Evidence authentication failed")
    require(set(evidence) == {"schema", "scope", "policy", "observed_server_time",
        "excluded_session_fields", "observed_counts", "key_id_hmac", "rows", "protected_groups", "manifest_hmac"}
        and type(evidence["schema"]) is int and evidence["schema"] == 1,
        "Unknown evidence schema")
    scope = evidence["scope"]
    require(type(scope) is str and re.fullmatch(r"[A-Za-z0-9_.:-]{1,160}", scope), "Invalid scope")
    policy = evidence["policy"]
    require(type(policy) is dict and policy == effective_policy(
        policy.get("issuance_window_seconds"), policy.get("revoked_retention_days")), "Unknown policy")
    now = integer(evidence["observed_server_time"], positive=True)
    require(evidence["excluded_session_fields"] == ["last_active_at"] and
            evidence["key_id_hmac"] == digest(key, "key-id", scope), "Evidence lineage differs")
    rows = evidence["rows"]
    require(type(rows) is list and len(rows) <= MAX_ROWS, "Invalid per-row evidence")
    seen = set()
    for row in rows:
        require(type(row) is dict and set(row) == {"identity_hmac", "protected_hmac",
            "protected_fields", "status", "expires_at", "created_at", "revoked_at",
            "unauthenticatable", "cleanup_reasons"}, "Incomplete per-row evidence")
        require(all(type(row.get(n)) is str and HEX.fullmatch(row[n]) for n in
                    ("identity_hmac", "protected_hmac")), "Invalid protected digest")
        require(row["identity_hmac"] not in seen, "Duplicate per-row evidence")
        seen.add(row["identity_hmac"])
        fields = row["protected_fields"]
        require(type(fields) is list and all(type(n) is str for n in fields)
                and fields == sorted(set(fields)) and REQUIRED_FIELDS - {"last_active_at"} <= set(fields)
                and "last_active_at" not in fields, "Protected field coverage differs")
        require(type(row["status"]) is str and row["status"] in STATUSES, "Invalid status")
        for name in TIME_FIELDS:
            integer(row[name])
        unauth = row["status"] != "active" or row["revoked_at"] != 0 or row["expires_at"] <= now
        require(type(row["unauthenticatable"]) is bool and row["unauthenticatable"] == unauth
                and row["cleanup_reasons"] == cleanup_reasons(row["status"], row["expires_at"],
                    row["created_at"], row["revoked_at"], now, policy), "Predicate witness differs")
    groups = evidence["protected_groups"]
    require(type(groups) is dict and 2 <= len(groups) <= 16
            and {"auth_users", "auth_tokens"} <= groups.keys(), "Strict auth guards missing")
    for name, group in groups.items():
        require(type(name) is str and re.fullmatch(r"[a-z_]{1,64}", name) and type(group) is dict
                and set(group) == {"rows", "required_fields", "hmac"}
                and group["required_fields"] == sorted(GUARD_FIELDS.get(name, ()))
                and type(group["rows"]) is int
                and 0 <= group["rows"] <= MAX_ROWS and type(group["hmac"]) is str
                and HEX.fullmatch(group["hmac"]), "Invalid strict auth guard")
    counts = evidence["observed_counts"]
    require(type(counts) is dict and set(counts) == {"auth_sessions", *groups}
            and all(type(n) is int and 0 <= n <= MAX_ROWS for n in counts.values())
            and counts["auth_sessions"] == len(rows)
            and all(counts[name] == group["rows"] for name, group in groups.items()),
            "Observed count completeness differs")
    return evidence


def compare(before, after, *, key):
    """Return PASS/FAIL/UNKNOWN; never authorizes OPEN or modifies any state."""
    try:
        verify(before, key)
        verify(after, key)
        require(before["scope"] == after["scope"] and before["policy"] == after["policy"]
                and before["key_id_hmac"] == after["key_id_hmac"]
                and before["observed_server_time"] <= after["observed_server_time"],
                "Evidence source/time/key lineage differs")
    except (ValueError, TypeError, KeyError, OverflowError, RecursionError):
        return {"status": "UNKNOWN", "reason": "missing_invalid_or_unbound_per_row_evidence"}
    failures = []
    if before["protected_groups"] != after["protected_groups"]:
        failures.append("strict_user_or_token_auth_projection_changed")
    old = {r["identity_hmac"]: r for r in before["rows"]}
    new = {r["identity_hmac"]: r for r in after["rows"]}
    removed = []
    for identity, row in old.items():
        if identity in new:
            if (row["protected_hmac"] != new[identity]["protected_hmac"]
                    or row["protected_fields"] != new[identity]["protected_fields"]):
                failures.append("retained_session_protected_fields_changed:" + identity)
        elif row["unauthenticatable"] and row["cleanup_reasons"]:
            removed.append({"identity_hmac": identity, "reasons": row["cleanup_reasons"],
                            "eligible_at_observed_server_time": before["observed_server_time"]})
        else:
            failures.append("removed_session_not_proven_cleanup_eligible_at_baseline:" + identity)
    if new.keys() - old.keys():
        failures.append("unexpected_session_identity_added")
    return {"status": "FAIL" if failures else "PASS", "failures": failures,
            "proven_eligible_removals": removed,
            "retained_rows": len(old.keys() & new.keys()),
            "cleanup_execution_or_historical_incident_cause_proven": False}


def write_private(path, evidence, *, key):
    """Root-only, O_EXCL/fsync persistence of authenticated sanitized evidence."""
    verify(evidence, key)
    path = Path(path)
    parent = path.parent.lstat()
    require(os.geteuid() == 0 and path.is_absolute() and stat.S_ISDIR(parent.st_mode)
            and parent.st_uid == 0 and stat.S_IMODE(parent.st_mode) == 0o700,
            "Root-owned0700 evidence directory required")
    raw = canonical(evidence) + b"\n"
    require(len(raw) <= MAX_EVIDENCE_BYTES, "Persisted evidence size limit exceeded")
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "wb") as stream:
        os.fchmod(stream.fileno(), 0o600)
        stream.write(raw)
        stream.flush()
        os.fsync(stream.fileno())
    fd = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def read_private(path, *, key):
    """Read bounded Root-private evidence; never reads raw rows or a key file."""
    path = Path(path)
    require(os.geteuid() == 0 and path.is_absolute(), "Root-only absolute evidence path required")
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    with os.fdopen(fd, "rb") as stream:
        info = os.fstat(stream.fileno())
        require(stat.S_ISREG(info.st_mode) and info.st_uid == 0 and info.st_nlink == 1
                and stat.S_IMODE(info.st_mode) == 0o600 and info.st_size <= MAX_EVIDENCE_BYTES,
                "Bounded Root-owned0600 regular evidence file required")
        raw = stream.read(MAX_EVIDENCE_BYTES + 1)
    require(len(raw) <= MAX_EVIDENCE_BYTES, "Evidence size limit exceeded")
    return verify(json.loads(raw), key)
