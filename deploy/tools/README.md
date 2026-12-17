# Future release authentication evidence

`auth_session_evidence.py` is an optional offline Python 3.10+ library for a
**fresh** release operator. It performs no DB, network, login, refresh, cleanup,
bridge, deployment or resume action. No historical operator or consumed control
is changed. This cannot repair the Nov29 missing baseline rows or turn that
historical auth-preservation gap into PASS.

The reviewed predicates are source `4ecb46f82a74364572d7a772149113a65bad2fc5`:
`model/user_session.go:859–946`, `service/auth_cleanup.go:12–53`,
`common/init.go:147–179`, `common/constants.go:45–58`, and the session rejection
checks in `service/auth_session.go:164–175`. A future operator must independently
bind its actual source/runtime and confirm these exact predicates remain valid;
a declaration in an evidence file is not proof of the running source.

## Optional future-operator integration

1. In a new Root-owned `0700` scope, create a fresh random HMAC key of at least 32
   bytes, retain it separately in Root-only storage, and use the **same** key and
   scope for both observations. Never log/export the key. Do not reuse a key from
   a consumed release. This library does not create or read keys.
2. Before the critical hold, read **complete** `to_jsonb(user_sessions)` rows in
   memory, ordered by SID, plus the existing strict auth-user and token/key
   projections. Public `UserSession` JSON omits refresh lineage and is rejected.
   Use a consistent readonly DB observation and its actual server epoch seconds;
   do not use workstation time, a guessed cleanup time, count-only data or a
   truncated/page-limited result. All identifiers, refresh hashes, IP and user
   agents enter HMACs only. Supply independent total counts from that same
   consistent read; omitted/mismatching counts reject truncated or unknown input.
   The user/token projections must include every field in `GUARD_FIELDS` (the
   existing 4ec operator's strict auth projection); extra fields are also HMACed.
   Empty groups are accepted only with explicitly observed zero counts. Never
   persist the raw input or include it in errors.
3. Read actual effective `USER_SESSION_ISSUANCE_WINDOW_SECONDS` and
   `USER_SESSION_REVOKED_RETENTION_DAYS` settings. `effective_policy(window,days)`
   accepts only positive validated effective values: startup defaults are 86400
   seconds / 7 days; invalid/nonpositive env settings default and a larger issuance
   window is clamped by source initialization. Never silently substitute those
   defaults when the actual runtime settings are unknown. No library fallback to
   local current time is provided, although source cleanup uses its own clock
   when its `now` argument is nonpositive.
4. Call `capture(rows,key=...,scope=...,observed_server_time=...,
   policy=effective_policy(...),protected_groups={"auth_users": [...],
   "auth_tokens": [...]},observed_counts={"auth_sessions": N,"auth_users": U,
   "auth_tokens": T})`; persist with `write_private(path,snapshot,key=...)`
   before the hold. The Root-only writer uses `O_EXCL`, `0600`, fsync and a
   `0700` parent. Fail closed on any bounds or incomplete read. Capture warm
   evidence similarly; `read_private` authenticates bounded stored evidence.
5. Call `compare(cold,warm,key=...)`. The caller must explicitly handle
   `PASS`/`FAIL`/`UNKNOWN`; the library never resumes business. All retained
   session fields, including unknown future columns, are HMACed exactly except
   the already documented `last_active_at` activity field. User/token auth
   projections have **no** extra exclusions and must remain exact. New session
   identities fail rather than silently rewriting the baseline. Do not pass
   mutable balance/use counters as a substitute for the reviewed auth projection.

## Exact removal classification

An absent original identity is allowed only when its authenticated **cold** row
was already unauthenticatable (`status != active`, `revoked_at !=0`, or
`expires_at <= cold_server_time`) **and** matched at least one exact cleanup
predicate at that same observed lower-bound time:

- Expired: `expires_at < now AND created_at <= now-window AND
  (status != revoked OR revoked_at <=0 OR revoked_at < now-retention_seconds)`.
- Old revoked: `status = revoked AND revoked_at >0 AND
  revoked_at < now-retention_seconds AND created_at <= now-window`.

The inequalities intentionally differ: expiry authentication rejects `<=now`,
but cleanup selects `<now`; revoked retention is strict `<`; issuance includes
`<=`. Expiry0/negative values can match the expired SQL. `revoking` is not an
old-revoked match, but can match expired cleanup. Recent positive revoked times
block the expired branch for `revoked` rows. Nonpositive revoked times can match
expired cleanup but never the old-revoked branch. A session that becomes expired
only during the observation window is conservatively FAIL: its deletion time
was not observed. Classification proves an eligible unauthenticatable removal,
not that cleanup actually executed or caused a historical loss.

Missing old per-row evidence, wrong scope/key/source policy, unknown session status, reverse server time,
tampering or unknown structure is UNKNOWN. There is no count tolerance.
Snapshot and raw-input bounds are explicit; no truncation or partial PASS.

Run only synthetic focused tests:
`python3 -m unittest discover -s deploy/tools -p test_auth_session_evidence.py -v`.
These tests do not establish live session preservation or mutate API source.
Security basis: keep usable tokens/credentials and session identifiers out of
logs, retain only scope-keyed identity digests, and fail closed on unverified
changes (OWASP Authentication and Session Management Cheat Sheets). This offline
change does not alter authentication flows or claim a new ASVS certification.

## Fresh operator prehold protection-read budget

`prehold_read_budget.py` transforms only the reviewed cutover-driver SHA256
`4a75ffef50b38c9bbc94ba3de46eefa5b41937e8c5b9f2ae40b0f10cc30ff4c2`
into new source. It never imports or runs the operator, changes SQL or protection
projections, or overwrites an existing source/output. The default CLI is inert;
`--write --source <reviewed-source> --output <new-file>` writes source only.

The single prehold capture receives an absolute 15-second budget, capped by the
original input/approval expiry and natural-wait limit. Its auth and full-ledger reads share
that deadline. The existing PG owned-child 100ms grace is reserved inside it;
late results fail closed. A hold, recovery, old signal/exit, possible candidate
write, reconciliation, resumed state, outstanding mutation or nested scope denies
the extended scope. Cold/warm/recovery RPC and hold/recovery/resume budgets remain
unchanged. `finally` restores the prior deadline before fixed-label timing events;
those events contain only phase, outcome and elapsed milliseconds, never SQL,
commands, rows, errors or credentials. This is not actual cutover qualification.

Run the real transformed methods against fake clocks and PG adapters (no runtime
or DB is created):

```sh
python3 -B -m unittest discover -s deploy/tools -p test_prehold_read_budget.py -v
```

The bounded, immutable test source `fixtures/prehold_driver_reference.py.txt`
comes from the 2026-12-17 CodeBloom `generated-r05/operator-r01/cutover_driver.py`
operator (SHA256 `4a75ffef50b38c9bbc94ba3de46eefa5b41937e8c5b9f2ae40b0f10cc30ff4c2`).
Only its real `Driver` class methods execute in synthetic globals; it is never
imported as an operator or used as a control. An optional
`HARNES_PREHOLD_DRIVER_SOURCE` overrides its path while retaining the exact SHA
gate. The original diagnostic source and controls remain untouched.

`protection_join_plan.transform` accepts only the frozen R07 protection source
and adds transaction-local merge/nested-loop avoidance plus hash joins to its
complete read-only repeatable-read capture. It changes no predicate, protected
field, schema check or held/recovery deadline. This prevents a skewed user-ID
join from repeatedly filtering thousands of request IDs after statistics change.
Each fresh release still requires actual qualification. Pure source/SQL equality
checks run with `python3 -B -m unittest discover -s deploy/tools -p test_protection_join_plan.py -v`.
