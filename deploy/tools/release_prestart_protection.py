"""Opt-in full-proof capture and definite-prestart restoration source policy.

Importing and rendering are pure. This does not execute a query, grant a release
approval, or qualify a timing profile. Existing frozen operators are untouched.
"""
import ast
import math


POLICY = 'full_proof_prestart_restore_v1'
EXPIRY_ALARM = 'commit_deadline_exceeded_operator_required'


def need(value, code):
    if not value:
        raise ValueError(code)


def allocation_ms(timing):
    """The same ordinary-I/O cutoff, including its existing transport guard."""
    keys = ('hold_ms', 'recovery_reserve_ms', 'resume_margin_ms')
    need(all(type(timing.get(k)) is int and timing[k] > 0 for k in keys),
         'prestart_timing_required')
    result = timing['hold_ms'] - timing['recovery_reserve_ms'] - timing['resume_margin_ms'] - 250
    need(result > 0, 'prestart_allocation_exhausted')
    return result


def validate_hold_budget(timing, recovery, selected):
    """An explicit new declaration, never a network timeout or qualification."""
    need(selected == 'bounded_hold_13000_v1', 'explicit_hold_budget_policy_required')
    keys = {'hold_ms', 'rpc_ms', 'natural_wait_ms', 'postopen_drain_ms',
            'recovery_reserve_ms', 'resume_margin_ms', 'client_budget_ms',
            'qualified_forward_remaining_ms'}
    need(type(timing) is dict and set(timing) == keys
         and all(type(value) is int and value > 0 for value in timing.values()),
         'hold_policy_timing_shape')
    need(all(timing[key] == value for key, value in {
        'hold_ms':13000, 'client_budget_ms':14000, 'recovery_reserve_ms':7500,
        'resume_margin_ms':750, 'qualified_forward_remaining_ms':6500}.items())
         and timing['rpc_ms'] < timing['hold_ms'], 'hold_policy_exact_limits_required')
    need(type(recovery) is dict and set(recovery) == {'enabled', 'maximum_ms'}
         and recovery['enabled'] is True and type(recovery['maximum_ms']) is int
         and recovery['maximum_ms'] == 7500, 'hold_policy_recovery_reserve_unchanged')


def admit_prehold(timing, capture_ms, non_capture_ms):
    need(type(capture_ms) in (int, float) and math.isfinite(capture_ms) and capture_ms > 0
         and type(non_capture_ms) is int and non_capture_ms > 0,
         'measured_prehold_and_planned_overhead_required')
    available = allocation_ms(timing)
    need(capture_ms + non_capture_ms < available,
         'complete_capture_not_affordable_before_hold')
    return dict(complete_capture_ms=capture_ms, planned_non_capture_ms=non_capture_ms,
                available_ms=available, runtime_performance_qualified=False)


def wait_prehold_quiet(timing, expires_at, quiet, record, *, clock, wall):
    """Wait naturally before any bridge, sharing one absolute drain deadline."""
    duration = timing.get('natural_wait_ms')
    start = clock()
    need(type(duration) is int and duration > 0 and type(expires_at) in (int, float)
         and math.isfinite(expires_at), 'bounded_prehold_quiet_window_required')
    deadline = min(start + duration / 1000, start + expires_at - wall())
    while True:
        before = clock()
        need(before < deadline, 'natural_wait_quiet_timeout_before_bridge')
        ready = quiet(deadline, record)
        after = clock()
        need(type(ready) is bool and before <= after <= deadline,
             'bounded_prehold_quiet_observation_required')
        if ready:
            return deadline
        need(after > before, 'physical_quiet_observation_must_progress')


def capture_pair(pg, auth_sql, ledger_sql, auth_maximum, ledger_maximum):
    """One RO/RR query, two exact raw NUL records; no JSON re-encoding."""
    prefix = 'BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\n'
    suffix = 'COMMIT;\n'
    need(type(auth_sql) is str and auth_sql.startswith(prefix) and auth_sql.endswith(suffix)
         and type(ledger_sql) is str and ledger_sql,
         'original_complete_capture_SQL_required')
    need(type(auth_maximum) is int and type(ledger_maximum) is int
         and 0 < auth_maximum <= (33 << 20) and 0 < ledger_maximum <= (32 << 20),
         'independent_capture_frame_bounds_required')
    sql = auth_sql[len(prefix):-len(suffix)] + '\n;\n' + ledger_sql
    raw = pg.query(database=pg.database, sql=sql,
                   max_result_bytes=auth_maximum + ledger_maximum + 2,
                   record_separator_zero=True)
    need(type(raw) is bytes and len(raw) <= auth_maximum + ledger_maximum + 2,
         'bounded_complete_capture_pair_required')
    frames = raw.split(b'\0')
    need(len(frames) == 3 and frames[-1] == b''
         and 0 < len(frames[0]) <= auth_maximum and 0 < len(frames[1]) <= ledger_maximum,
         'exact_two_terminated_capture_frames_required')
    # Fail on invalid UTF-8 before passing unchanged bytes to the original
    # duplicate-key/nonfinite/shape validators. Do not normalize whitespace.
    for frame in frames[:2]:
        frame.decode('utf-8', errors='strict')
    return frames[0], frames[1]


class CapturedAuthQuery:
    """The original auth validator must consume precisely its one raw record."""
    def __init__(self, database, sql, maximum, raw):
        self.database, self.sql, self.maximum, self.raw = database, sql, maximum, raw
        self.consumed = False

    def __call__(self, *, database, sql, max_result_bytes):
        need(not self.consumed and database == self.database and sql == self.sql
             and type(max_result_bytes) is int and max_result_bytes == self.maximum,
             'captured_auth_query_binding_or_reuse')
        self.consumed = True
        return self.raw


def restore_bridge_state(state, commit_epoch, deadline, reference=None):
    """Only the exact original hold or its one known deadline-expiry transition."""
    counters = ('rejected', 'upstream_errors', 'prepare_aborts', 'commit_alarms')
    need(type(state) is dict and state.get('mode') == 'committed_hold'
         and all(type(state.get(k)) is int and state[k] >= 0 for k in counters)
         and type(state.get('epoch')) is int and type(state.get('deadline_unix_nano')) is int,
         'restore_original_bridge_unknown')
    normal = (state['epoch'] == commit_epoch and state['deadline_unix_nano'] == deadline
              and deadline > 0 and state.get('alarm') == '')
    expired = (state['epoch'] == commit_epoch + 1 and state['deadline_unix_nano'] == 0
               and state.get('alarm') == EXPIRY_ALARM and state['commit_alarms'] == 1)
    need(normal or expired, 'restore_original_epoch_or_expiry_changed')
    need(state['upstream_errors'] == state['prepare_aborts'] == 0
         and state['commit_alarms'] == int(expired), 'restore_unexplained_original_incident')
    if reference is not None:
        restore_bridge_state(reference, commit_epoch, deadline)
        need(state['upstream_errors'] == reference['upstream_errors']
             and state['prepare_aborts'] == reference['prepare_aborts']
             and state['rejected'] >= reference['rejected'], 'restore_new_unexplained_incident')
        if reference['alarm'] == '':
            need(state['commit_alarms'] == reference['commit_alarms'] + int(expired),
                 'restore_expiry_counter_changed')
        else:
            need(expired and state['commit_alarms'] == reference['commit_alarms'],
                 'restore_expired_state_changed')
    return state


def selected(config):
    value = config.get('prestart_protection_policy')
    need(value in (None, POLICY), 'unknown_prestart_protection_policy')
    if value is None:
        need(not any(k in config for k in ('prestart_protection_source_sha256',
                 'prestart_non_capture_budget_ms', 'prestart_restore_only_budget_ms')),
             'prestart_options_require_explicit_policy')
        return None
    overhead, restore = (config.get('prestart_non_capture_budget_ms'),
                         config.get('prestart_restore_only_budget_ms'))
    need(type(overhead) is int and 0 < overhead <= 2000
         and type(restore) is int and 0 < restore <= 60000,
         'bounded_explicit_prestart_budgets_required')
    return dict(non_capture_ms=overhead, restore_only_ms=restore)


def replace_once(text, before, after):
    need(text.count(before) == 1, 'prestart_source_fragment_changed:' + before[:70])
    return text.replace(before, after, 1)


def source_fragment(text, names):
    """Extract just the pure runtime definitions, not this renderer or imports."""
    tree = ast.parse(text)
    result = []
    for node in tree.body:
        if isinstance(node, (ast.FunctionDef, ast.ClassDef)) and node.name in names:
            result.append(ast.get_source_segment(text, node))
    need(len(result) == len(names), 'complete_prestart_runtime_definitions_required')
    return '\n\n'.join(result) + '\n'


def replace_method(text, name, before, after):
    tree = ast.parse(text)
    classes = [n for n in tree.body if isinstance(n, ast.ClassDef) and n.name == 'Driver']
    need(len(classes) == 1, 'one_source_bound_driver_required')
    methods = [n for n in classes[0].body if isinstance(n, ast.FunctionDef) and n.name == name]
    need(len(methods) == 1, 'one_source_bound_driver_method_required')
    method = methods[0]
    lines = text.splitlines(keepends=True)
    raw = ''.join(lines[method.lineno-1:method.end_lineno])
    lines[method.lineno-1:method.end_lineno] = [replace_once(raw, before, after)]
    return ''.join(lines)


RESTORE_METHOD = '''    def restore_prestart_only(self):
        """After the original FAILED only; never retry any unknown mutation."""
        need(self.old_exited and not self.candidate_may_write and self.inflight is None
             and not self.resumed and not getattr(self,'restore_only_attempted',False),
             'restore_only_definite_prestart_required')
        need(self.c['recovery']['enabled'] and incident_lock_held(self.incident_lock_identity),
             'restore_only_locked_recovery_authority_required')
        failed_path=self.j.path/'FAILED.json'; original_failed=decode(private_read(failed_path))
        need(original_failed['old_exited'] is True and original_failed['candidate_may_write'] is False
             and original_failed['inflight'] is None and original_failed['resumed'] is False,
             'restore_only_original_failed_boundary')
        self.restore_only_attempted=True
        self.restore_only_deadline=time.monotonic()+PRESTART_RESTORE_ONLY_BUDGET_MS/1000
        self.reconciling=False; self.recovering=True
        self.recovery_deadline=self.restore_only_deadline
        durable(self.j.path/'PRESTART-RESTORE-ONLY-ENTRY.json',{
            'status':'FAILED_RECOVERY_ONLY_NOT_QUALIFIED','original_failed_sha256':sha_file(failed_path),
            'budget_ms':PRESTART_RESTORE_ONLY_BUDGET_MS,'original_hold_ms':self.c['timing']['hold_ms'],
            'original_failure_unchanged':True,'smooth_release_pass':False})
        started=time.monotonic(); r=self.c['runtime']
        failed_bridge=original_failed.get('observations',{}).get('bridge')
        need(type(failed_bridge) is dict,'restore_only_original_bridge_observation_unknown')
        self.restore_only_bridge=restore_bridge_state(self.state(),self.commit_epoch,self.deadline,failed_bridge)
        candidate=self.assert_bindings(self.docker.inspect(r['candidate']['id']),r['candidate'],False)
        need(candidate['State']['Status']=='created' and candidate['State']['Pid']==0
             and candidate['State']['StartedAt'].startswith('0001-01-01') and candidate['RestartCount']==0,
             'restore_only_candidate_ever_started_or_unknown')
        old=self.docker.inspect(r['old']['id']); running=old['State']['Running']
        expected={k:v for k,v in r['old'].items() if k not in ('pid','birth','started_at')}
        self.assert_bindings(old,expected,running)
        need(environment(old)==self.env,'restore_only_old_environment_changed')
        self.protected(); self.one_writer(old['Id'] if running else None)
        if running:
            need(self.old_recovery_start_confirmed is True,
                 'restore_only_running_old_without_original_confirmed_start')
            # Continue only the already-confirmed original writer. Never start twice.
            need(self.cold is not None,'restore_only_running_writer_without_complete_cold')
        else:
            need(not self.old_recovery_start_confirmed and old['State']['Pid']==0
                 and old['State']['ExitCode']==0 and not old['State'].get('OOMKilled'),
                 'restore_only_old_start_or_exit_unknown')
            self.no_pg_activity()
            if self.cold is None:
                self.cold=self.capture('restore-only-authoritative-cold',r['old']['source'])
                self.j.event('restore-only-authoritative-cold-DURABLE',{'candidateStart_POSSIBLE':False})
            self.one_writer(); self.no_pg_activity(); self.protected()
            final_name=self.old['Name'].lstrip('/')
            if candidate['Name']==self.old['Name']:
                self.docker_mutate('restore-only-rename-unstarted-candidate',
                    '/containers/'+candidate['Id']+'/rename?name='+quote(r['candidate']['name'],safe=''))
            if old['Name']!=self.old['Name']:
                self.docker_mutate('restore-only-original-name',
                    '/containers/'+old['Id']+'/rename?name='+quote(final_name,safe=''))
            self.docker_mutate('restore-only-old-current-DB-once','/containers/'+old['Id']+'/start')
            self.old_recovery_start_confirmed=True
        self.ready(r['old']['version']); self.one_writer(old['Id']); self.protected()
        self.assert_bindings(self.docker.inspect(old['Id']),expected,True)
        self.restore_only_prior_degraded_old_health=self.degraded_old_health
        self.degraded_old_health=None
        receipts=self.receipts('restore-only-recovered','http://'+self.c['bridge']['backend'])
        compare_recovered_receipts(receipts,self.before_receipts,self.degraded_old_health)
        warm=self.capture('restore-only-old-warm',r['old']['source']); self.compare(self.cold,warm)
        need(incident_lock_held(self.incident_lock_identity),'restore_only_lock_lost')
        self.one_writer(old['Id']); self.protected()
        state=restore_bridge_state(self.state(),self.commit_epoch,self.deadline,self.restore_only_bridge)
        need(self.inflight is None,'restore_only_unknown_mutation_no_resume')
        payload={'expected_epoch':state['epoch'],'expected_version':r['old']['version']}
        resumed=self.mutate('restore-only-resume-old','POST','/resume',payload,
            lambda:self.bridge_raw('/resume',payload),{200})
        need(resumed['mode']=='forwarding' and resumed['epoch']==state['epoch']+1
             and resumed['deadline_unix_nano']==0 and resumed['alarm']=='','restore_only_OPEN_unknown')
        actual_hold_ms=(time.monotonic()-self.hold_start)*1000
        self.recovered_old=True; self.resumed=True; self.postopen_health_deadline=self.restore_only_deadline
        workers=self.nginx_workers() if self.nginx_master else []
        self.nginx_switch(False)
        result={'status':'FAILED_RECOVERY_ONLY','original_failed_sha256':sha_file(failed_path),
            'resumed':True,'resume_attempts':1,'old_start_previously_confirmed':running,
            'old_start_attempts_in_restore_only':int(not running),'original_hold_ms':actual_hold_ms,
            'restore_only_ms':(time.monotonic()-started)*1000,'smooth_release_pass':False,
            'database_restore_performed':False,'business_request_replay':False}
        self.j.event('DEFINITE-PRESTART-RESTORE-ONLY-OPEN',result)
        durable(self.j.path/'PRESTART-RESTORE-ONLY-RESULT.json',result)
        self.restore_only_deadline=None; self.hold_start=None; self.deadline=None
        need(self.receipts('restore-only-recovered-public',self.c['public_base'])==self.before_receipts,
             'restore_only_public_original_receipt_changed')
        self.close_idle_bridge(workers,recovery_incidents={k:state[k] for k in INCIDENTS})

'''


def render(out, budgets, policy_source, source_sha256):
    """Return a new source closure only after all exact fragments matched."""
    runtime = out['operator-r01/runtime_io.py']
    runtime = replace_once(runtime,
        '    def query(self, *, database, sql, max_result_bytes):\n',
        '    def query(self, *, database, sql, max_result_bytes, record_separator_zero=False):\n')
    runtime = replace_once(runtime,
        "        return command(argv, timeout=timeout + .1, stdin=(self.password+'\\n'+statement).encode(), maximum=max_result_bytes)\n",
        "        need(type(record_separator_zero) is bool, 'explicit_record_separator_mode_required')\n"
        "        if record_separator_zero: argv.append('--record-separator-zero')\n"
        "        return command(argv, timeout=timeout + .1, stdin=(self.password+'\\n'+statement).encode(), maximum=max_result_bytes)\n")
    runtime = replace_once(runtime, 'def durable(path, value):\n',
                           'def durable(path, value, *, return_digest=False):\n')
    runtime = replace_once(runtime, '    return decode(Path(path).read_bytes())\n',
        "    readback_raw = Path(path).read_bytes()\n"
        "    readback = decode(readback_raw)\n"
        "    if return_digest:\n"
        "        need(readback_raw == raw, 'durable_canonical_bytes_readback_differs')\n"
        "        return readback, hashlib.sha256(memoryview(raw)[:-1]).hexdigest()\n"
        "    return readback\n")
    runtime += '\n\n' + source_fragment(policy_source, {'capture_pair', 'CapturedAuthQuery'})
    driver = out['operator-r01/cutover_driver.py']
    driver = replace_once(driver, '                        validate_api_host_config_transition)\n',
        '                        validate_api_host_config_transition, capture_pair, CapturedAuthQuery)\n')
    driver = replace_once(driver,
        '        self.path = Path(directory); self.path.mkdir(mode=0o700, exist_ok=False); self.sequence = 0\n',
        '        self.path = Path(directory); self.path.mkdir(mode=0o700, exist_ok=False); self.sequence = 0\n'
        '        self.snapshot_digests = {}\n')
    driver = replace_once(driver,
        "        readback = durable(self.path/(label+'.PRIVATE.json'), value)\n"
        "        need(readback == value, 'durable_readback_differs'); return readback\n",
        "        readback, value_digest = durable(self.path/(label+'.PRIVATE.json'), value, return_digest=True)\n"
        "        need(readback == value, 'durable_readback_differs')\n"
        "        self.snapshot_digests[label] = value_digest\n"
        "        return readback\n")
    driver = replace_method(driver, 'receipts', '        rows = {}\n',
        "        semantic_phase={'restore-only-recovered':'recovered',\n"
        "            'restore-only-recovered-public':'recovered-public'}.get(phase,phase)\n"
        "        if semantic_phase!=phase:\n"
        "            need(getattr(self,'restore_only_attempted',False) and self.old_exited\n"
        "                 and self.old_recovery_start_confirmed and not self.candidate_may_write\n"
        "                 and self.inflight is None and self.c['runtime']['old']['source']==binding.OLD_SOURCE,\n"
        "                 'restore_only_receipt_requires_original_old_writer')\n"
        "            need((semantic_phase=='recovered' and self.recovering and not self.resumed)\n"
        "                 or (semantic_phase=='recovered-public' and self.recovered_old and self.resumed),\n"
        "                 'restore_only_receipt_stage_changed')\n"
        "        rows = {}\n")
    for before,after in (
        ("anonymous and not prod and phase=='recovered'", "anonymous and not prod and semantic_phase=='recovered'"),
        ("elif (phase=='recovered-public'", "elif (semantic_phase=='recovered-public'"),
        ("if (phase=='recovered' and (prod or not anonymous)", "if (semantic_phase=='recovered' and (prod or not anonymous)"),
        ("if (phase=='recovered-public'", "if (semantic_phase=='recovered-public'"),
        ("self.j.snapshot('OLD-RECOVERY-ACTUAL-CPU503',record)",
         "self.j.snapshot('RESTORE-ONLY-OLD-RECOVERY-ACTUAL-CPU503' if phase=='restore-only-recovered' else 'OLD-RECOVERY-ACTUAL-CPU503',record)"),
        ("self.j.snapshot(('POSTOPEN-ANONYMOUS-OLD-HEALTH-ATTEMPT-' if anonymous else 'POSTOPEN-OLD-HEALTH-ATTEMPT-')+str(attempt),{",
         "self.j.snapshot(('RESTORE-ONLY-' if phase=='restore-only-recovered-public' else '')+('POSTOPEN-ANONYMOUS-OLD-HEALTH-ATTEMPT-' if anonymous else 'POSTOPEN-OLD-HEALTH-ATTEMPT-')+str(attempt),{")):
        driver = replace_method(driver, 'receipts', before, after)
    definitions = source_fragment(policy_source, {'allocation_ms', 'admit_prehold', 'wait_prehold_quiet', 'restore_bridge_state'})
    driver = replace_once(driver, '\n\nclass Driver:\n',
        '\n\nPRESTART_PROTECTION_POLICY_SHA256 = '+repr(source_sha256)+'\n'
        'PRESTART_NON_CAPTURE_BUDGET_MS = '+str(budgets['non_capture_ms'])+'\n'
        'PRESTART_RESTORE_ONLY_BUDGET_MS = '+str(budgets['restore_only_ms'])+'\n'
        'EXPIRY_ALARM = '+repr(EXPIRY_ALARM)+'\n\n'+definitions+'\nclass Driver:\n')
    driver = replace_once(driver, '    def remaining(self):\n',
        "    def remaining(self):\n"
        "        if getattr(self,'restore_only_deadline',None) is not None:\n"
        "            left=self.restore_only_deadline-time.monotonic()\n"
        "            need(left>self.c['timing']['resume_margin_ms']/1000,'restore_only_deadline_exhausted')\n"
        "            return left\n")
    driver = replace_once(driver, '    def timeout(self):\n',
        "    def timeout(self):\n"
        "        if getattr(self,'restore_only_deadline',None) is not None:\n"
        "            return min(self.c['timing']['rpc_ms']/1000,\n"
        "                       self.remaining()-self.c['timing']['resume_margin_ms']/1000)\n")
    # One allocation function feeds prehold, ordinary I/O and post-cold
    # admission. Keep the existing extra 250ms, rather than relying on two
    # almost-equal reserve expressions that disagree after old has stopped.
    driver = replace_once(driver,
        "            left-=self.c['timing']['resume_margin_ms']/1000\n"
        "            if not self.candidate_may_write and not self.recovering:\n"
        "                left-=self.c['timing']['recovery_reserve_ms']/1000+.25\n",
        "            if not self.candidate_may_write and not self.recovering:\n"
        "                left-=(self.c['timing']['hold_ms']-allocation_ms(self.c['timing']))/1000\n"
        "            else:\n"
        "                left-=self.c['timing']['resume_margin_ms']/1000\n")
    driver = replace_once(driver,
        "need(self.remaining()*1000>self.c['timing']['recovery_reserve_ms']+self.c['timing']['resume_margin_ms'],\n",
        "need(self.remaining()*1000>self.c['timing']['hold_ms']-allocation_ms(self.c['timing']),\n")
    driver = replace_method(driver, 'switch',
        "        self.j.event('authoritative-cold-DURABLE',{'candidateStart_POSSIBLE':False})\n",
        "        self.authoritative_capture_ms=self.last_complete_capture_ms\n"
        "        self.j.event('authoritative-cold-DURABLE',{'candidateStart_POSSIBLE':False})\n")
    driver = replace_method(driver, 'switch',
        "        self.candidate_may_write=True\n",
        "        non_capture_ms=(time.monotonic()-self.hold_start)*1000-self.authoritative_capture_ms\n"
        "        self.j.event('actual-prestart-noncapture-budget',{'wall_ms':non_capture_ms,\n"
        "            'planned_maximum_ms':PRESTART_NON_CAPTURE_BUDGET_MS})\n"
        "        need(0<=non_capture_ms<=PRESTART_NON_CAPTURE_BUDGET_MS,\n"
        "             'actual_prestart_noncapture_exceeded_planned_bound')\n"
        "        self.candidate_may_write=True\n")
    driver = replace_method(driver, 'recover_before_start',
        "        final_name=self.old['Name'].lstrip('/')\n",
        "        if self.cold is None:\n"
        "            self.cold=self.capture('recovery-authoritative-cold',r['old']['source'])\n"
        "            self.j.event('recovery-authoritative-cold-DURABLE',{'candidateStart_POSSIBLE':False})\n"
        "        final_name=self.old['Name'].lstrip('/')\n")
    driver = replace_once(driver,
        "        self.prehold=self.capture('prehold',r['old']['source'])\n",
        "        need(self.bridge_identity is None and self.hold_start is None\n"
        "             and not self.old_signal_possible and not self.old_exited\n"
        "             and not self.candidate_may_write and getattr(self,'natural_wait_deadline',None) is None,\n"
        "             'prehold_quiet_requires_original_prebridge_state')\n"
        "        self.natural_wait_deadline=wait_prehold_quiet(self.c['timing'],\n"
        "            min(self.c['expires_at'],getattr(self,'approval_expires_at',self.c['expires_at'])),\n"
        "            forwarding_physical_quiet,lambda detail:self.j.event('prehold-physical-quiet-sample',detail),\n"
        "            clock=time.monotonic,wall=time.time)\n"
        "        self.prehold=self.capture('prehold',r['old']['source'])\n"
        "        self.j.event('complete-prehold-budget-admission',admit_prehold(self.c['timing'],\n"
        "            self.last_complete_capture_ms,PRESTART_NON_CAPTURE_BUDGET_MS))\n")
    driver = replace_method(driver, 'capture',
        "            budget = min(15.0, self.c['timing']['natural_wait_ms']/1000, expiry-time.time())\n",
        "            budget = min(15.0, self.c['timing']['natural_wait_ms']/1000, expiry-time.time())\n"
        "            budget = min(budget,getattr(self,'natural_wait_deadline',capture_started+budget)-capture_started)\n")
    driver = replace_method(driver, 'drain_prepare',
        "self.nginx_switch(True); until=time.monotonic()+self.c['timing']['natural_wait_ms']/1000; attempts=0\n",
        "need(time.monotonic()<self.natural_wait_deadline,'natural_wait_expired_before_nginx_forwarding')\n"
        "        self.nginx_switch(True); until=min(self.natural_wait_deadline,\n"
        "            time.monotonic()+self.c['timing']['natural_wait_ms']/1000); attempts=0\n")
    driver = replace_method(driver, 'launch_bridge',
        "        b=self.c['bridge']; directory=Path(b['control_directory']); directory.mkdir(mode=0o700,exist_ok=False)\n",
        "        need(time.monotonic()<self.natural_wait_deadline,'natural_wait_expired_before_bridge_launch')\n"
        "        b=self.c['bridge']; directory=Path(b['control_directory']); directory.mkdir(mode=0o700,exist_ok=False)\n")
    driver = replace_once(driver,
        "            self.cleanup_boundary_guard()\n",
        "            self.j.event('adjacent-prehold-budget-admission',admit_prehold(self.c['timing'],\n"
        "                self.prehold_complete_capture_ms,PRESTART_NON_CAPTURE_BUDGET_MS))\n"
        "            self.cleanup_boundary_guard()\n")
    driver = replace_once(driver,
        "            if phase == 'prehold': self.prehold_read_deadline = previous_prehold_deadline\n",
        "            self.last_complete_capture_ms=(time.monotonic()-capture_started)*1000\n"
        "            if phase == 'prehold' and capture_outcome == 'success':\n"
        "                self.prehold_complete_capture_ms=self.last_complete_capture_ms\n"
        "            if phase == 'prehold': self.prehold_read_deadline = previous_prehold_deadline\n")
    begin = driver.index('            a=auth_capture.capture_auth(')
    end = driver.index("            need(type(envelope) is dict and set(envelope)=={'schema_before','ledger','schema_after'},", begin)
    old = driver[begin:end]
    need(old.count('self.pg.query') == old.count('self.pg.json') == 1,
         'original_complete_auth_and_ledger_reads_required')
    replacement = '''            combined_started=time.monotonic(); combined_outcome='failure'
            auth_sql=auth_capture.capture_sql(); auth_maximum=2*evidence.MAX_INPUT_BYTES+65536
            try:
                auth_raw,ledger_raw=capture_pair(self.pg,auth_sql,protection.capture_sql(self.task_schema),
                    auth_maximum,32<<20)
                combined_outcome='success'
            finally:
                self.j.event('protection-combined-query-timing',{
                    'phase':timing_phase,'outcome':combined_outcome,
                    'wall_ms':round((time.monotonic()-combined_started)*1000,3),
                    'transactions':1,'complete_raw_records':2,'auth_callback_is_not_PG_timing':True})
            captured_query=CapturedAuthQuery(self.pg.database,auth_sql,auth_maximum,auth_raw)
            a=auth_capture.capture_auth(runtime_env=self.env,verified_complete=True,source_binding=source_evidence,
                evidence_module=evidence,evidence_module_sha256=auth_capture.MODULE_SHA256,key=self.key,
                scope=REQUEST+':'+self.c['nonce'],query=captured_query)
            need(captured_query.consumed,'original_auth_validator_must_consume_record')
            self.j.event('protection-auth-validation-timing',{
                'phase':timing_phase,'callback_query_not_database_seconds':a['timing_seconds']['query'],
                'validation_seconds':a['timing_seconds']['validation'],
                'server_epoch':a['server_epoch'],'combined_query_timing_is_authoritative':True})
            auth_path=self.j.path/(phase+'-auth.PRIVATE.json')
            evidence.write_private(auth_path,a['snapshot'],key=self.key)
            auth=evidence.read_private(auth_path,key=self.key)
            envelope=decode(ledger_raw)
            if phase == 'prehold': self.timeout()
'''
    driver = driver[:begin] + replacement + driver[end:]
    driver = replace_method(driver, 'capture',
        "'ledger_sha256':digest(ledger)",
        "'ledger_sha256':self.j.snapshot_digests[phase+'-task-finance']")
    driver = replace_once(driver, '    def execute(self):\n', RESTORE_METHOD + '    def execute(self):\n')
    # Keep ordinary 11s recovery exactly as the first path, including its
    # existing start fence. Only after its actual failure and durable FAILED
    # can the separate bounded continuation run.
    driver = replace_once(driver, '        except BaseException as error:\n            if isinstance(error,(GateError,ValueError,OSError))',
        '        except BaseException as error:\n            ordinary_recovery_failed=False\n            if isinstance(error,(GateError,ValueError,OSError))')
    driver = replace_once(driver,
        "                    self.j.event('recovery-stopped-no-repeat',{'type':type(recovery_error).__name__,'inflight':self.inflight})\n",
        "                    ordinary_recovery_failed=True\n"
        "                    self.j.event('recovery-stopped-no-repeat',{'type':type(recovery_error).__name__,\n"
        "                        'code':str(recovery_error) if isinstance(recovery_error,GateError) else 'details_withheld',\n"
        "                        'inflight':self.inflight})\n")
    driver = replace_once(driver,
        "            if isinstance(error, GateError) and str(error) == 'bridge_incident_or_mode' and self.incident_warm_verified is not None:\n",
        "            if (ordinary_recovery_failed and self.old_exited and not self.candidate_may_write\n"
        "                    and self.inflight is None and not self.resumed):\n"
        "                try: self.restore_prestart_only()\n"
        "                except BaseException as recovery_error:\n"
        "                    self.reconciling=True\n"
        "                    self.j.event('restore-only-stopped-original-state-only',{\n"
        "                        'type':type(recovery_error).__name__,\n"
        "                        'code':str(recovery_error) if isinstance(recovery_error,GateError) else 'details_withheld',\n"
        "                        'inflight':self.inflight,'resumed':self.resumed,'smooth_release_pass':False})\n"
        "            if isinstance(error, GateError) and str(error) == 'bridge_incident_or_mode' and self.incident_warm_verified is not None:\n")
    driver = replace_once(driver,
        "        need(self.bridge_child.wait(timeout=6)==0,'bridge_natural_exit_unknown')\n",
        "        if self.bridge_child is not None:\n"
        "            need(self.bridge_child.wait(timeout=6)==0,'bridge_natural_exit_unknown')\n"
        "        else:\n"
        "            until=time.monotonic()+6\n"
        "            while same_proc(self.bridge_identity):\n"
        "                need(time.monotonic()<until,'nonparent_bridge_still_present_no_resignal')\n"
        "                time.sleep(.02)\n"
        "            self.j.event('nonparent-bridge-absence-observed',{'exit_code':None,\n"
        "                'identity':self.bridge_identity,'exit_status_not_observed':True})\n")
    # Validate all generated methods now, but never import/run any operator.
    compile(runtime, 'runtime_io.py', 'exec')
    compile(driver, 'cutover_driver.py', 'exec')
    out['operator-r01/runtime_io.py'] = runtime
    out['operator-r01/cutover_driver.py'] = driver
