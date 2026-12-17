"""Pure, exact-source patch for a fresh release operator's prehold read budget.

No operator is imported or executed. SQL, runtime adapters, held-time budgets and
protection projections are preserved. The optional CLI writes a new file only.
"""
import argparse
import hashlib
import os
from pathlib import Path


REVIEWED_SOURCE_SHA256 = "4a75ffef50b38c9bbc94ba3de46eefa5b41937e8c5b9f2ae40b0f10cc30ff4c2"


def _once(source, before, after):
    if source.count(before) != 1:
        raise ValueError("reviewed_source_fragment_mismatch")
    return source.replace(before, after, 1)


def transform(source):
    """Return new source for exactly the reviewed UTF-8 operator; never run it."""
    if not isinstance(source, str) or hashlib.sha256(source.encode("utf-8")).hexdigest() != REVIEWED_SOURCE_SHA256:
        raise ValueError("unreviewed_cutover_driver_source")
    source = _once(source, "        self.reconciling=False\n",
                   "        self.reconciling=False\n        self.prehold_read_deadline = None\n")
    timeout_header = "    def timeout(self):\n        cap = self.c['timing']['rpc_ms']/1000\n"
    source = _once(source, timeout_header, """    def timeout(self):
        prehold_deadline = self.prehold_read_deadline
        if (prehold_deadline is not None and self.hold_start is None
                and not self.recovering and not self.old_signal_possible
                and not self.old_exited and not self.candidate_may_write
                and not self.resumed and not self.reconciling and self.inflight is None):
            expiry = min(self.c['expires_at'], getattr(self, 'approval_expires_at', self.c['expires_at']))
            left = min(prehold_deadline-time.monotonic(), expiry-time.time())
            # PG.query adds 100ms to its owned-child timeout. Reserve that
            # existing grace inside this absolute prehold allocation.
            need(left > .1, 'prehold_protection_read_budget_exhausted')
            return left-.1
        cap = self.c['timing']['rpc_ms']/1000
""")
    start = source.index("    def capture(self, phase, source):\n")
    end = source.index("    def compare(self, before, after):\n", start)
    original = source[start:end]
    body = original[len("    def capture(self, phase, source):\n"):].rstrip("\n")
    ledger = "        envelope=self.pg.json(protection.capture_sql(self.task_schema))\n"
    body = _once(body, ledger, """        ledger_read_started = time.monotonic()
        ledger_read_outcome = 'failure'
        try:
            envelope=self.pg.json(protection.capture_sql(self.task_schema))
            if phase == 'prehold': self.timeout()
            ledger_read_outcome = 'success'
        finally:
            self.j.event('protection-ledger-read-timing', {
                'phase':timing_phase, 'outcome':ledger_read_outcome,
                'wall_ms':round((time.monotonic()-ledger_read_started)*1000, 3)})
""")
    body = _once(body, "        self.j.event(phase+'-capture-complete',", """        if phase == 'prehold': self.timeout()
        self.j.event(phase+'-capture-complete',""")
    body = _once(body, "        return {'auth':auth,'ledger':ledger}", """        if phase == 'prehold': self.timeout()
        capture_outcome = 'success'
        return {'auth':auth,'ledger':ledger}""")
    wrapped = """    def capture(self, phase, source):
        capture_started = time.monotonic()
        capture_outcome = 'failure'
        capture_deadline = None
        timing_phase = phase if phase in ('prehold', 'authoritative-cold', 'preopen-warm', 'recovered-old-warm') else 'other'
        previous_prehold_deadline = self.prehold_read_deadline
        if phase == 'prehold':
            need(previous_prehold_deadline is None and self.hold_start is None
                 and not self.recovering and not self.old_signal_possible
                 and not self.old_exited and not self.candidate_may_write
                 and not self.resumed and not self.reconciling and self.inflight is None,
                 'prehold_protection_read_scope_refused')
            expiry = min(self.c['expires_at'], getattr(self, 'approval_expires_at', self.c['expires_at']))
            budget = min(15.0, self.c['timing']['natural_wait_ms']/1000, expiry-time.time())
            need(budget > .1, 'prehold_protection_read_budget_exhausted')
            self.prehold_read_deadline = capture_started+budget
            capture_deadline = self.prehold_read_deadline
        try:
""" + "\n".join("    " + line if line else "" for line in body.splitlines()) + """
        finally:
            if phase == 'prehold': self.prehold_read_deadline = previous_prehold_deadline
            self.j.event('protection-capture-timing', {
                'phase':timing_phase, 'outcome':capture_outcome,
                'wall_ms':round((time.monotonic()-capture_started)*1000, 3)})
            if phase == 'prehold' and capture_outcome == 'success':
                expiry = min(self.c['expires_at'], getattr(self, 'approval_expires_at', self.c['expires_at']))
                need(min(capture_deadline-time.monotonic(), expiry-time.time()) > .1,
                     'prehold_protection_read_budget_exhausted')

"""
    source = source[:start] + wrapped + source[end:]
    compile(source, "fresh_prehold_read_driver.py", "exec")
    return source


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source")
    parser.add_argument("--output")
    parser.add_argument("--write", action="store_true")
    args = parser.parse_args()
    if not args.write:
        print("SOURCE_ONLY_NO_INPUT_READ_OR_OPERATOR_ACTION")
        return
    if not args.source or not args.output:
        parser.error("--write requires --source and --output")
    original = Path(args.source).absolute()
    output = Path(args.output).absolute()
    if original.resolve(strict=True) != original or output.parent.resolve(strict=True) != output.parent:
        raise ValueError("direct_source_and_output_parent_required")
    if original == output or os.path.lexists(output):
        raise ValueError("new_output_only_original_source_preserved")
    result = transform(original.read_bytes().decode("utf-8"))
    fd = os.open(output, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8", newline="") as stream:
        stream.write(result)
        stream.flush()
        os.fsync(stream.fileno())
    print(hashlib.sha256(result.encode("utf-8")).hexdigest())


if __name__ == "__main__":
    main()
