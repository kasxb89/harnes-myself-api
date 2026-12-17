"""Pure exact-source planner patch for a fresh full protection capture.

Only transaction-local planner preferences change. No SQL is executed and no
operator is imported. Predicates, fields, order, hashes and RO/RR checks stay
byte-identical. The caller still owns fresh qualification and source binding.
"""
from hashlib import sha256


REVIEWED_SOURCE_SHA256 = '958138bfa50a7511134f7547f665baa52054f33d7d3d9b02704007c518a3dd77'
CAPTURE_JOIN_PLAN_SQL_PREFIX = (
    'SET LOCAL enable_mergejoin=off;\n'
    'SET LOCAL enable_nestloop=off;\n'
    'SET LOCAL enable_hashjoin=on;\n'
)
_SOURCE_ANCHOR = '    return """LOCK TABLE public.tasks,public.wallet_funding_requests IN ACCESS SHARE MODE;\n'
_CAPTURE_ANCHOR = 'LOCK TABLE public.tasks,public.wallet_funding_requests IN ACCESS SHARE MODE;\nDO $captureca711$\n'


def pin_capture_join_plan(sql):
    """Prefix a complete reviewed capture, retaining its original DO checks.

    This does not make an arbitrary connection read-only: the original DO block
    must still reject sessions that are not RO, repeatable-read and bound to
    the exact public relations. Do not use this helper for a ledger-only SELECT.
    """
    if (type(sql) is not str or not sql.startswith(_CAPTURE_ANCHOR)
            or "current_setting('transaction_read_only') <> 'on'" not in sql
            or "current_setting('transaction_isolation') <> 'repeatable read'" not in sql
            or not sql.endswith("SELECT current_setting('harnes.task_capture_envelope')::json")):
        raise ValueError('reviewed_complete_ro_rr_capture_required')
    return CAPTURE_JOIN_PLAN_SQL_PREFIX + sql


def transform(source):
    """Return a new generator source; keep the original frozen source intact."""
    if (type(source) is not str
            or sha256(source.encode('utf-8')).hexdigest() != REVIEWED_SOURCE_SHA256):
        raise ValueError('unreviewed_protection_generator_source')
    if source.count(_SOURCE_ANCHOR) != 1:
        raise ValueError('reviewed_capture_source_fragment_changed')
    replacement = '    return """' + CAPTURE_JOIN_PLAN_SQL_PREFIX + _SOURCE_ANCHOR[len('    return """'):]
    modified = source.replace(_SOURCE_ANCHOR, replacement, 1)
    compile(modified, 'fresh_protection_join_plan.py', 'exec')
    return modified
