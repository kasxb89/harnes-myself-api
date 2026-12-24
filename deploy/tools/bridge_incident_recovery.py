"""Pure recovery policy and source rendering after a post-start bridge incident.

This module performs no I/O and grants no execution authority. A host must hold
the deployment lock, supply fresh independently verified facts, and persist a
new once-only Root control before any resume. Unknown outcomes are reconciled,
never retried. Historical incidents and the original FAILED remain failures.
The renderer only returns new source text. Historical frozen operators remain
unchanged; only an explicitly enabled, source-bound new operator may execute the
bounded adapter after its own Root approval and actual synthetic qualification.
"""
import ast
import copy
import re


INCIDENTS = ('rejected', 'upstream_errors', 'prepare_aborts', 'commit_alarms')
EXPIRY_ALARM = 'commit_deadline_exceeded_operator_required'
WRITER_FIELDS = ('id', 'source', 'image', 'elf_sha256', 'version', 'config_sha256',
                 'host_config_sha256', 'mounts_sha256', 'pid', 'birth', 'started_at')
HEX64 = re.compile(r'[0-9a-f]{64}\Z')


class RecoveryRefused(ValueError):
    """Facts do not authorize even a recovery-only resume proposal."""


def require(condition, reason):
    if not condition:
        raise RecoveryRefused(reason)


def sha256_value(value):
    return type(value) is str and value != '0'*64 and HEX64.fullmatch(value) is not None


def counters(value):
    require(type(value) is dict and all(type(value.get(k)) is int and value[k] >= 0
                                      for k in INCIDENTS), 'incident_counters_unknown')
    return {k:value[k] for k in INCIDENTS}


def bridge_hold_state(value):
    require(type(value) is dict and value.get('mode') == 'committed_hold'
            and type(value.get('epoch')) is int and value['epoch'] > 0
            and type(value.get('deadline_unix_nano')) is int and value['deadline_unix_nano'] >= 0
            and type(value.get('alarm')) is str and value['alarm'] in ('', EXPIRY_ALARM),
            'bridge_hold_state_or_alarm_unknown')
    return dict(mode=value['mode'], epoch=value['epoch'], deadline_unix_nano=value['deadline_unix_nano'],
                alarm=value['alarm'], **counters(value))


def plan_new_writer_resume(binding, observation):
    """Return advice for one new Root control; never send or mint a control.

    ``binding.candidate`` is the verified warm identity, including PID/birth,
    rather than the pre-start container intent. Protection receipts must belong
    to that same operation and writer. This pure function cannot supply a replay
    fence: the caller must journal POSSIBLE once and reconcile its original ACK.
    ``original_failed.bridge`` retains the original FAILED state; ``binding.bridge``
    binds the fresh expected current identity/state. A deadline expiry may only
    add exactly one epoch and commit alarm, setting deadline zero and EXPIRY_ALARM.
    """
    require(type(binding) is dict and type(observation) is dict, 'recovery_facts_required')
    operation = binding.get('operation_sha256')
    require(sha256_value(operation) and observation.get('operation_sha256') == operation,
            'operation_binding_unknown')
    require(type(binding.get('request_id')) is str and binding['request_id']
            and observation.get('request_id') == binding['request_id'], 'request_binding_unknown')
    require(observation.get('deployment_lock_held') is True
            and observation.get('fresh_adjacent_observation') is True, 'locked_fresh_observation_required')
    candidate = binding.get('candidate')
    actual = observation.get('new_writer')
    require(type(candidate) is dict and type(actual) is dict, 'current_new_writer_unknown')
    require(all(sha256_value(candidate.get(k)) for k in
                ('id','elf_sha256','config_sha256','host_config_sha256','mounts_sha256'))
            and type(candidate.get('source')) is str
            and re.fullmatch('[0-9a-f]{40}', candidate['source']) is not None
            and candidate['source'] != '0'*40
            and type(candidate.get('image')) is str
            and re.fullmatch('sha256:[0-9a-f]{64}', candidate['image']) is not None
            and candidate['image'] != 'sha256:'+'0'*64
            and type(candidate.get('version')) is str
            and re.fullmatch('[A-Za-z0-9._-]{1,128}', candidate['version']) is not None
            and all(type(candidate.get(k)) is int and candidate[k] > 0 for k in ('pid','birth'))
            and type(candidate.get('started_at')) is str and candidate['started_at']
            and not candidate['started_at'].startswith('0001-'), 'verified_warm_identity_required')
    require(all(type(actual.get(k)) is type(candidate[k]) and actual[k] == candidate[k] for k in WRITER_FIELDS)
            and actual.get('running') is True and type(actual.get('restart_count')) is int
            and actual['restart_count'] == 0, 'current_new_writer_changed')
    old = observation.get('old_writer')
    old_id = binding.get('old_id')
    require(sha256_value(old_id) and old_id != candidate['id'] and type(old) is dict
            and old.get('id') == old_id and old.get('running') is False
            and type(old.get('pid')) is int and old['pid'] == 0
            and type(old.get('exit_code')) is int and old['exit_code'] == 0,
            'old_writer_exit_not_proven')
    require(observation.get('same_database_writer_scan_complete') is True
            and observation.get('same_database_writer_ids') == [candidate['id']],
            'sole_authoritative_new_writer_not_proven')
    require(observation.get('mutation_status') == 'all_confirmed'
            and observation.get('inflight') is None
            and observation.get('resume_status') == 'not_attempted', 'unknown_or_attempted_mutation_no_retry')
    failure = observation.get('original_failed')
    require(type(failure) is dict and sha256_value(failure.get('sha256'))
            and failure.get('error_code') == 'bridge_incident_or_mode'
            and failure.get('operation_sha256') == operation
            and failure.get('candidate_may_write') is True and failure.get('old_exited') is True
            and failure.get('resumed') is False and failure.get('inflight') is None,
            'original_poststart_failure_not_proven')
    require(observation.get('protected_services_unchanged') is True
            and observation.get('warm_receipts_match') is True, 'protected_runtime_or_receipts_failed')
    ready = observation.get('ready')
    require(type(ready) is dict and type(ready.get('status_code')) is int
            and ready['status_code'] == 200 and ready.get('version') == candidate['version'],
            'current_new_writer_not_ready')
    protection = observation.get('protection')
    require(type(protection) is dict and protection.get('operation_sha256') == operation
            and protection.get('candidate_id') == candidate['id']
            and protection.get('candidate_source') == candidate['source']
            and protection.get('auth_status') == protection.get('task_finance_status') == 'PASS'
            and sha256_value(protection.get('auth_receipt_sha256'))
            and sha256_value(protection.get('task_finance_receipt_sha256')),
            'current_writer_auth_or_task_finance_not_proven')
    expected_bridge = binding.get('bridge')
    bridge = observation.get('bridge')
    require(type(expected_bridge) is dict and type(bridge) is dict
            and sha256_value(expected_bridge.get('identity_sha256'))
            and sha256_value(expected_bridge.get('elf_sha256')), 'current_bridge_identity_binding_required')
    require(all(bridge.get(k) == expected_bridge[k] for k in
                ('identity_sha256','elf_sha256')), 'bridge_identity_changed')
    original_bridge = bridge_hold_state(failure.get('bridge'))
    current_bridge = bridge_hold_state(bridge)
    require(current_bridge == bridge_hold_state(expected_bridge), 'fresh_current_bridge_state_changed')
    original_incidents = counters(original_bridge)
    observed_incidents = counters(current_bridge)
    require(observed_incidents['rejected'] >= original_incidents['rejected']
            and all(observed_incidents[k] == original_incidents[k] for k in ('upstream_errors','prepare_aborts')),
            'incident_counter_reset_or_unexplained_change')
    if original_bridge['alarm'] == '' and original_bridge['deadline_unix_nano'] > 0:
        if current_bridge['alarm'] == '':
            require(current_bridge['epoch'] == original_bridge['epoch']
                    and current_bridge['deadline_unix_nano'] == original_bridge['deadline_unix_nano']
                    and observed_incidents['commit_alarms'] == original_incidents['commit_alarms']
                    and original_incidents['rejected'] > 0, 'same_held_queue_incident_not_proven')
        else:
            require(current_bridge['epoch'] == original_bridge['epoch']+1
                    and current_bridge['deadline_unix_nano'] == 0
                    and observed_incidents['commit_alarms'] == original_incidents['commit_alarms']+1,
                    'exact_deadline_expiry_transition_not_proven')
    elif original_bridge['alarm'] == EXPIRY_ALARM and original_bridge['deadline_unix_nano'] == 0:
        require(original_incidents['commit_alarms'] > 0 and current_bridge['alarm'] == EXPIRY_ALARM
                and current_bridge['epoch'] == original_bridge['epoch']
                and current_bridge['deadline_unix_nano'] == 0
                and observed_incidents['commit_alarms'] == original_incidents['commit_alarms'],
                'already_expired_original_state_changed')
    else:
        raise RecoveryRefused('original_bridge_state_not_a_known_hold_or_expiry')
    return {
        'schema':1, 'plan_only':True, 'action':'resume_current_new_writer_once',
        'authority':'source_bound_Root_execution_and_durable_once_fence_required',
        'request_id':binding['request_id'], 'operation_sha256':operation,
        'original_failed_sha256':failure['sha256'],
        'writer':copy.deepcopy(candidate),
        'bridge_identity_sha256':expected_bridge['identity_sha256'],
        'resume_payload':{'expected_epoch':bridge['epoch'], 'expected_version':candidate['version']},
        'expected_forwarding_epoch':bridge['epoch']+1,
        'original_deadline_unix_nano':original_bridge['deadline_unix_nano'],
        'original_bridge_state':original_bridge, 'observed_bridge_state':current_bridge,
        'original_incidents':original_incidents, 'observed_incidents':observed_incidents,
        'observed_alarm':bridge['alarm'],
        'release_outcome':'FAILED_RECOVERY_ONLY', 'smooth_qualification_pass':False,
        'recovery_status':'PROPOSED_NOT_EXECUTED',
        'old_writer_start_allowed':False, 'database_restore_allowed':False,
        'business_request_replay_allowed':False, 'unknown_mutation_retry_allowed':False,
        'natural_drain_only':True,
    }


def _replace_once(source, before, after):
    if source.count(before) != 1:
        raise ValueError('reviewed_incident_integration_fragment_changed')
    return source.replace(before, after, 1)


def render_driver(source, policy_source, policy_sha256):
    """Return source only; no generated function, process or I/O is executed."""
    if not sha256_value(policy_sha256):
        raise ValueError('incident_policy_hash_required')
    selected = {'INCIDENTS', 'EXPIRY_ALARM', 'WRITER_FIELDS', 'HEX64',
                'RecoveryRefused', 'require', 'sha256_value', 'counters',
                'bridge_hold_state', 'plan_new_writer_resume'}
    nodes = []
    for node in ast.parse(policy_source).body:
        name = (node.name if isinstance(node, (ast.FunctionDef, ast.ClassDef)) else
                node.targets[0].id if isinstance(node, ast.Assign)
                and isinstance(node.targets[0], ast.Name) else None)
        if name in selected:
            nodes.append(node)
    if len(nodes) != len(selected):
        raise ValueError('complete_incident_policy_source_required')

    class Prefix(ast.NodeTransformer):
        def visit_Name(self, node):
            if node.id in selected:
                node.id = '_incident_' + node.id
            return node

        def visit_FunctionDef(self, node):
            if node.name in selected:
                node.name = '_incident_' + node.name
            return self.generic_visit(node)

        def visit_ClassDef(self, node):
            if node.name in selected:
                node.name = '_incident_' + node.name
            return self.generic_visit(node)

    policy_text = ast.unparse(Prefix().visit(ast.Module(body=nodes, type_ignores=[])))
    source = _replace_once(source, '\n\nclass Driver:\n',
        '\n\nINCIDENT_RECOVERY_POLICY_SHA256 = ' + repr(policy_sha256) + '\n' +
        policy_text + '\n' + _LOCK_HELPER + '\n\nclass Driver:\n')
    source = _replace_once(source,
        '        self.nginx_master = None; self.workers = []; self.header_cache = {}\n',
        '        self.nginx_master = None; self.workers = []; self.header_cache = {}\n'
        '        self.incident_warm_verified = None; self.incident_resume_attempted = False\n'
        '        self.incident_lock_identity = None\n')
    source = _replace_once(source,
        "        warm=self.capture('preopen-warm',r['candidate']['source']); self.compare(self.cold,warm)\n",
        "        warm=self.capture('preopen-warm',r['candidate']['source']); self.compare(self.cold,warm)\n"
        "        self.incident_warm_verified = {\n"
        "            'candidate': self.assert_bindings(self.docker.inspect(r['candidate']['id']), r['candidate'], True),\n"
        "            'auth_sha256': sha_file(self.j.path/'preopen-warm-auth.PRIVATE.json'),\n"
        "            'finance_sha256': sha_file(self.j.path/'preopen-warm-task-finance.PRIVATE.json'),\n"
        "            'at': time.monotonic()}\n")
    source = _replace_once(source, '    def recover_before_start(self):\n',
                           _RECOVERY_METHOD + '\n    def recover_before_start(self):\n')
    source = _replace_once(source,
        "                'old_restart_performed':self.recovered_old,'database_restore_performed':False})\n            raise\n",
        "                'old_restart_performed':self.recovered_old,'database_restore_performed':False})\n"
        "            if isinstance(error, GateError) and str(error) == 'bridge_incident_or_mode' and self.incident_warm_verified is not None:\n"
        "                try:\n"
        "                    self.recover_verified_new_writer_incident()\n"
        "                except BaseException as recovery_error:\n"
        "                    self.reconciling = True\n"
        "                    self.j.event('new-writer-incident-recovery-stopped-no-repeat', {\n"
        "                        'type': type(recovery_error).__name__, 'inflight': self.inflight,\n"
        "                        'code': str(recovery_error) if isinstance(recovery_error, (GateError, _incident_RecoveryRefused)) else 'details_withheld'})\n"
        "            raise\n")
    source = _replace_once(source,
        '    def close_idle_bridge(self, restored_workers):\n',
        '    def close_idle_bridge(self, restored_workers, recovery_incidents=None):\n')
    source = _replace_once(source,
        "            state=self.clean_state(self.state(),'forwarding')\n            if state.get('proxy_idle') is True",
        "            state=self.state()\n"
        "            if recovery_incidents is None:\n"
        "                self.clean_state(state,'forwarding')\n"
        "            else:\n"
        "                need(state['mode']=='forwarding' and state['alarm']=='' and state['deadline_unix_nano']==0\n"
        "                     and state['rejected']>=recovery_incidents['rejected']\n"
        "                     and all(state[k]==recovery_incidents[k] for k in ('upstream_errors','prepare_aborts','commit_alarms')),\n"
        "                     'recovered_bridge_new_unexplained_incident')\n"
        "                self.j.event('recovered-bridge-historical-incidents-retained', {k:state[k] for k in INCIDENTS})\n"
        "            if state.get('proxy_idle') is True")
    source = _replace_once(source,
        "    result=driver.execute(); print(canonical(result).decode()); return 0\n",
        "    incident_lock = None\n"
        "    try:\n"
        "        if c['domain']=='synthetic':\n"
        "            import fcntl\n"
        "            incident_lock=(parent/'NEW-WRITER-RECOVERY.lock').open('xb')\n"
        "            fcntl.flock(incident_lock,fcntl.LOCK_EX|fcntl.LOCK_NB)\n"
        "            st=os.fstat(incident_lock.fileno())\n"
        "            driver.incident_lock_identity=(str(parent/'NEW-WRITER-RECOVERY.lock'),st.st_dev,st.st_ino)\n"
        "        else:\n"
        "            driver.incident_lock_identity=('/opt/yunshu-harness-newapi-20261016/.deploy.lock',binding.LOCK_DEV,binding.LOCK_INODE)\n"
        "        need(incident_lock_held(driver.incident_lock_identity),'current_deployment_lock_not_proven')\n"
        "        result=driver.execute(); print(canonical(result).decode()); return 0\n"
        "    finally:\n"
        "        if incident_lock is not None: incident_lock.close()\n")
    source = _replace_once(source,
        "             and result.get('unknown_ACK_no_repeat_qualified') is True,'failure_paths_require_native_qualification')\n",
        "             and result.get('unknown_ACK_no_repeat_qualified') is True,'failure_paths_require_native_qualification')\n"
        "        need(result.get('postwarm_queue_incident_new_writer_qualified') is True\n"
        "             and result.get('incident_recovery_policy_sha256')==INCIDENT_RECOVERY_POLICY_SHA256,\n"
        "             'actual_queue_incident_new_writer_qualification_required')\n")
    compile(source, '<new-incident-recovery-driver>', 'exec')
    return source


def render_fault_wrapper(source):
    """Add one fresh, real-queue synthetic case without executing its source."""
    source = _replace_once(source,
        "CASES = ('prestart-recovery', 'poststart-no-old', 'commit-ack-loss')",
        "CASES = ('prestart-recovery', 'poststart-no-old', 'commit-ack-loss', 'queue-incident-new-writer')")
    source = _replace_once(source,
        "    else:\n        raise ValueError('unknown synthetic case')\n    return audit\n",
        _QUEUE_FAULT + "\n    else:\n        raise ValueError('unknown synthetic case')\n    return audit\n")
    source = _replace_once(source,
        "    bridge = observed.get('bridge', {})\n    return (failed.get('error_type')",
        "    if case == 'queue-incident-new-writer':\n"
        "        recovered=[e['detail'] for e in events if e['event']=='CURRENT-NEW-WRITER-RECOVERED']\n"
        "        return (failed.get('error_code')=='bridge_incident_or_mode'\n"
        "            and failed.get('candidate_may_write') is True and failed.get('old_exited') is True\n"
        "            and failed.get('resumed') is False and failed.get('inflight') is None\n"
        "            and failed.get('old_restart_performed') is False\n"
        "            and old.get('Running') is False and candidate.get('Running') is True\n"
        "            and audit.get('actual_queue_rejected',0)>0 and audit.get('actual_queue_queued',0)>0\n"
        "            and audit.get('probe_requests',0)<=256 and audit.get('probe_method')=='GET'\n"
        "            and audit.get('probe_path')=='/api/status'\n"
        "            and labels.count('recover-resume-current-new-POSSIBLE')==1\n"
        "            and labels.count('recover-resume-current-new-CONFIRMED')==1\n"
        "            and len(recovered)==1 and 0<recovered[0]['hold_ms']<=hold_ms\n"
        "            and recovered[0]['smooth_release_pass'] is False\n"
        "            and not any(x.startswith('recover-old-') or x=='bridge-resume-POSSIBLE' for x in labels)\n"
        "            and 'bridge-owned-idle-SIGTERM-CONFIRMED' in labels)\n"
        "    bridge = observed.get('bridge', {})\n    return (failed.get('error_type')")
    source = _replace_once(source,
        "    output = Path(a.output)\n    failed = ",
        "    if a.case=='queue-incident-new-writer':\n"
        "        for probe in getattr(operator,'_incident_queue_probes',[]):\n"
        "            try:\n"
        "                probe.settimeout(.2)\n"
        "                while probe.recv(8192):pass\n"
        "            except (OSError,TimeoutError):pass\n"
        "            finally:probe.close()\n"
        "    output = Path(a.output)\n    failed = ")
    source = _replace_once(source,
        "    cpu_path=output/'OLD-RECOVERY-ACTUAL-CPU503.PRIVATE.json'\n",
        "    if a.case=='queue-incident-new-writer':\n"
        "        recovery_path=output/'NEW-WRITER-RECOVERY-RESULT.json'\n"
        "        recovery=operator.decode(operator.private_read(recovery_path)) if recovery_path.is_file() else {}\n"
        "        passed=passed and recovery.get('status')=='FAILED_RECOVERY_ONLY'\n"
        "        passed=passed and recovery.get('resumed') is True and recovery.get('resume_attempts')==1\n"
        "        passed=passed and recovery.get('smooth_release_pass') is False\n"
        "        passed=passed and recovery.get('old_restart_performed') is False and recovery.get('database_restore_performed') is False\n"
        "        passed=passed and recovery.get('original_failed_sha256')==operator.sha_file(output/'FAILED.json')\n"
        "        passed=passed and recovery.get('policy_sha256')==operator.INCIDENT_RECOVERY_POLICY_SHA256\n"
        "    cpu_path=output/'OLD-RECOVERY-ACTUAL-CPU503.PRIVATE.json'\n")
    source = _replace_once(source,
        "              'no_followup_OPEN_recovery_cleanup_or_old_control': True}",
        "              'no_followup_OPEN_recovery_cleanup_or_old_control': True,\n"
        "              'new_writer_recovery_only': a.case=='queue-incident-new-writer',\n"
        "              'incident_recovery_policy_sha256':getattr(operator,'INCIDENT_RECOVERY_POLICY_SHA256',None),\n"
        "              'new_writer_recovery_result':operator.decode(operator.private_read(output/'NEW-WRITER-RECOVERY-RESULT.json'))\n"
        "                  if a.case=='queue-incident-new-writer' and (output/'NEW-WRITER-RECOVERY-RESULT.json').is_file() else None}")
    compile(source, '<new-queue-incident-fault-wrapper>', 'exec')
    return source


_QUEUE_FAULT = '''
    elif case == 'queue-incident-new-writer':
        import socket
        original=operator.Driver.held
        operator._incident_queue_probes=[]
        def overflow_after_verified_warm(driver):
            if driver.incident_warm_verified is not None and audit['injections']==0:
                before=driver.state()
                operator.need(before['mode']=='committed_hold' and before['alarm']==''
                    and all(before[k]==0 for k in operator.INCIDENTS),'queue_case_clean_actual_hold_required')
                host,port=driver.c['bridge']['listen'].rsplit(':',1)
                operator.need(host=='127.0.0.1' and port.isdigit(),'synthetic_loopback_probe_only')
                audit.update(probe_method='GET',probe_path='/api/status',probe_requests=0)
                until=time.monotonic()+1
                state=before
                while audit['probe_requests']<256 and time.monotonic()<until and state['rejected']==0:
                    for _ in range(16):
                        probe=socket.create_connection((host,int(port)),timeout=.1)
                        operator._incident_queue_probes.append(probe)
                        probe.sendall(b'GET /api/status HTTP/1.1\\r\\nHost: localhost\\r\\nConnection: close\\r\\n\\r\\n')
                        audit['probe_requests']+=1
                    time.sleep(.005)
                    state=driver.state()
                operator.need(state['mode']=='committed_hold' and state['alarm']==''
                    and state['rejected']>0 and state['queued']>0,'real_queue_overflow_not_exercised')
                audit.update(injections=1,real_boundary_calls=1,
                    actual_queue_rejected=state['rejected'],actual_queue_queued=state['queued'],
                    actual_queue_epoch=state['epoch'],actual_queue_deadline=state['deadline_unix_nano'])
            return original(driver)
        operator.Driver.held=overflow_after_verified_warm
'''


_LOCK_HELPER = '''
def incident_lock_held(identity):
    if type(identity) is not tuple or len(identity)!=3:return False
    path,dev,ino=identity
    info=os.stat(path,follow_symlinks=False)
    if not stat.S_ISREG(info.st_mode) or info.st_uid!=os.geteuid() or (info.st_dev,info.st_ino)!=(dev,ino):return False
    owners=set();pid=os.getpid()
    for _ in range(12):
        if pid<=1 or pid in owners:break
        owners.add(pid);current=proc_identity(pid)
        if current is None:break
        pid=current['parent']
    for line in Path('/proc/locks').read_text().splitlines():
        fields=line.split()
        if len(fields)<6 or fields[1:4]!=['FLOCK','ADVISORY','WRITE']:continue
        device=fields[5].split(':')
        if len(device)==3 and int(fields[4]) in owners and (int(device[0],16),int(device[1],16),int(device[2]))==(os.major(dev),os.minor(dev),ino):return True
    return False
'''


_RECOVERY_METHOD = '''
    def recover_verified_new_writer_incident(self):
        """Only the current proved warm writer; never retry an uncertain resume."""
        need(self.old_exited and self.candidate_may_write and not self.resumed
             and self.inflight is None and not self.incident_resume_attempted,
             'new_writer_recovery_mutation_state_refused')
        warm=self.incident_warm_verified
        need(type(warm) is dict and 0<=time.monotonic()-warm['at']<=2,
             'adjacent_verified_warm_evidence_required')
        need(incident_lock_held(self.incident_lock_identity),'current_deployment_lock_not_proven')
        failed_path=self.j.path/'FAILED.json';failed=decode(private_read(failed_path))
        need(failed['error_code']=='bridge_incident_or_mode' and failed['inflight'] is None
             and failed['candidate_may_write'] is True and failed['old_exited'] is True
             and failed['resumed'] is False,'original_failed_boundary_required')
        self.remaining()
        state=self.state()
        need(state['mode']=='committed_hold' and state['alarm']=='' and state['rejected']>0
             and state['epoch']==self.commit_epoch and state['deadline_unix_nano']==self.deadline
             and state['deadline_unix_nano']>time.time_ns(),
             'only_unexpired_current_queue_incident_is_qualified')
        r=self.c['runtime'];old=self.docker.inspect(r['old']['id'])
        actual=self.assert_bindings(self.docker.inspect(r['candidate']['id']),r['candidate'],True)
        need(signature(actual)==signature(warm['candidate']),'verified_warm_writer_changed')
        self.one_writer(actual['Id']);self.protected()
        status,raw=get_url('http://'+self.c['bridge']['backend'],'/api/status',{},min(.5,self.timeout()))
        need(status==200 and decode(raw).get('data',{}).get('version')==r['candidate']['version'],
             'current_new_writer_not_ready')
        auth_sha=sha_file(self.j.path/'preopen-warm-auth.PRIVATE.json')
        finance_sha=sha_file(self.j.path/'preopen-warm-task-finance.PRIVATE.json')
        need(auth_sha==warm['auth_sha256'] and finance_sha==warm['finance_sha256'],
             'verified_warm_receipts_changed')
        proc=proc_identity(actual['State']['Pid'])
        candidate=dict(id=actual['Id'],source=r['candidate']['source'],image=actual['Image'],
            elf_sha256=r['candidate']['elf_sha256'],version=r['candidate']['version'],
            config_sha256=digest(actual['Config']),host_config_sha256=digest(actual['HostConfig']),
            mounts_sha256=digest(mounts_signature(actual)),pid=proc['pid'],birth=proc['birth'],
            started_at=actual['State']['StartedAt'])
        bridge=dict(state,identity_sha256=digest(self.bridge_identity),elf_sha256=FIXED_BRIDGE)
        operation=digest(self.c)
        binding_facts=dict(request_id=REQUEST,operation_sha256=operation,old_id=old['Id'],candidate=candidate,bridge=bridge)
        failure_facts=dict(sha256=sha_file(failed_path),operation_sha256=operation,
            error_code=failed['error_code'],candidate_may_write=failed['candidate_may_write'],
            old_exited=failed['old_exited'],resumed=failed['resumed'],inflight=failed['inflight'],
            bridge=failed['observations']['bridge'])
        facts=dict(request_id=REQUEST,operation_sha256=operation,deployment_lock_held=True,
            fresh_adjacent_observation=True,new_writer=dict(candidate,running=actual['State']['Running'],restart_count=actual['RestartCount']),
            old_writer=dict(id=old['Id'],running=old['State']['Running'],pid=old['State']['Pid'],exit_code=old['State']['ExitCode']),
            same_database_writer_scan_complete=True,same_database_writer_ids=[actual['Id']],
            mutation_status='all_confirmed',inflight=self.inflight,resume_status='not_attempted',
            original_failed=failure_facts,protected_services_unchanged=True,warm_receipts_match=True,
            ready=dict(status_code=status,version=decode(raw)['data']['version']),
            protection=dict(operation_sha256=operation,candidate_id=actual['Id'],candidate_source=candidate['source'],
                auth_status='PASS',task_finance_status='PASS',auth_receipt_sha256=auth_sha,task_finance_receipt_sha256=finance_sha),
            bridge=bridge)
        plan=_incident_plan_new_writer_resume(binding_facts,facts)
        self.j.snapshot('NEW-WRITER-RECOVERY-PLAN',dict(plan=plan,policy_sha256=INCIDENT_RECOVERY_POLICY_SHA256))
        self.remaining()
        need(incident_lock_held(self.incident_lock_identity),'current_deployment_lock_not_proven')
        need(0<=time.monotonic()-warm['at']<=2,'adjacent_verified_warm_evidence_required')
        adjacent=self.state()
        need(adjacent['mode']=='committed_hold' and adjacent['alarm']==''
             and adjacent['epoch']==state['epoch'] and adjacent['deadline_unix_nano']==state['deadline_unix_nano']
             and adjacent['deadline_unix_nano']>time.time_ns() and adjacent['rejected']>=state['rejected']
             and all(adjacent[k]==state[k] for k in ('upstream_errors','prepare_aborts','commit_alarms')),
             'adjacent_current_bridge_hold_changed')
        self.incident_resume_attempted=True;self.reconciling=False
        opened=self.mutate('recover-resume-current-new','POST','/resume',plan['resume_payload'],
            lambda:self.bridge_raw('/resume',plan['resume_payload']),{200})
        need(opened['mode']=='forwarding' and opened['epoch']==plan['expected_forwarding_epoch']
             and opened['deadline_unix_nano']==0 and opened['alarm']=='','recovery_OPEN_unconfirmed_original_only')
        elapsed=(time.monotonic()-self.hold_start)*1000
        self.resumed=True;self.hold_start=None;self.deadline=None
        self.j.event('CURRENT-NEW-WRITER-RECOVERED',dict(hold_ms=elapsed,original_failed_sha256=plan['original_failed_sha256'],
            original_incidents=plan['original_incidents'],observed_incidents=plan['observed_incidents'],smooth_release_pass=False,
            old_restart_performed=False,database_restore_performed=False))
        workers=self.nginx_workers() if self.nginx_master else []
        self.nginx_switch(False)
        need(self.receipts('recovered-new-public',self.c['public_base'])==self.before_receipts,'recovered_new_public_receipt_changed')
        self.close_idle_bridge(workers,recovery_incidents=plan['observed_incidents'])
        durable(self.j.path/'NEW-WRITER-RECOVERY-RESULT.json',dict(status='FAILED_RECOVERY_ONLY',
            original_failed_sha256=sha_file(failed_path),candidate_id=actual['Id'],candidate_source=candidate['source'],
            hold_ms=elapsed,policy_sha256=INCIDENT_RECOVERY_POLICY_SHA256,resume_attempts=1,resumed=True,
            auth_receipt_sha256=auth_sha,task_finance_receipt_sha256=finance_sha,old_restart_performed=False,
            database_restore_performed=False,business_request_replay=False,smooth_release_pass=False))
'''
