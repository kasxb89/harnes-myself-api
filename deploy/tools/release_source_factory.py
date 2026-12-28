"""Pure source-only rebinding of the reviewed 39-file release text library.

The library is pinned and never imported or executed. Every request supplies new
scope names, current read-only facts and a normal application build. Application
and deployment-tool revisions have separate roles. Default CLI is inert; rendering
creates no approval, nonce, runtime process, network request or database.
"""
import argparse
import ast
import copy
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import stat
import uuid

import bridge_incident_recovery as incident_recovery
import release_prestart_protection as prestart_protection
import release_platform_refund_protection as platform_refund_protection
import runtime_storage_policy as policy


TEMPLATE_RECEIPT_SHA = '836f393a90821c605e3fe7c6ca3a9101dde5ca72836941e122f46d616a76b70e'
CURRENT_TEMPLATE_RECEIPT_SHA = 'b7ade1412991dbaec010b7d4e7d4419e478a979dd514ff9898561f4b0e5561ad'
FIVE_CASE_TEMPLATE_RECEIPT_SHA = '7728c6c687c37f46d37441537ba55636a82951535f7eb80013bab1b28cd9e3df'
SUCCESSOR_TEMPLATE_RECEIPT_SHA = 'fed16431904756371980adaf4ca2b25aabc26eb6104b06a00c514345c90693eb'
H3_RESPONSE_TEMPLATE_RECEIPT_SHA = '0ed4a21edff63956a4cac6dd41b0fd120ad096138e6880368c229109e53b373c'
H3_BALANCE_TEMPLATE_RECEIPT_SHA = '8172ca6a06f5640aab189da1163ba0ef2b7e164160ca4ee01c8723b3bf6f6969'
H3_RESPONSE_TEMPLATE_DEPLOYMENT_SOURCE = 'f10bf7314f0da8f141d52f7d01035bc321326d5c'
H3_BALANCE_TEMPLATE_SOURCE = 'a4a03bc42f8dd2f84f473e7559b9f79b7a921739'
H3_RECEIPT_SUCCESSOR_SOURCE = '508cdfae41d1c81f012550cf774701c14308857e'
H3_RECEIPT_PARENT_SOURCE = '5322dd6c4f817cf7521c9581f7a07dd9d2b13867'
H3_POLLING_PARENT_SHA = '575ff7aaebfaf180df48755bb919e076c6d0a2f95aa03e71e77ea187db0bcaf6'
H3_POLLING_SUCCESSOR_SHA = '565695af7b7bc0ac8cb36b97d9da36aaf0a785e4af9a479dccc27a23509a82f1'
INCIDENT_RECOVERY_CONTRACT = 'warm_verified_queue_incident_v1'
SNAPSHOT_PLANNER_POLICY = 'full_snapshot_no_jit_v1'
RECOVERY_ALLOCATION_POLICY = 'recovery_8000_within_11000_v1'
HOLD_BUDGET_POLICY = 'bounded_hold_13000_v1'
FRONTEND_BUILD_POLICY = 'current_source_normal_frontend_v1'
CASES = ('positive', 'prestart-recovery', 'poststart-no-old', 'commit-ack-loss')
OPS = ('cutover_driver.py', 'runtime_io.py', 'protection.py', 'auth_capture.py',
       'auth_session_evidence.py', 'prepare_cas.py', 'shutdown_tail.py',
       'reference_protection.py', 'release_binding.py')
QUAL = ('close_only.py', 'fault_wrapper.py', 'harness.py', 'qualifier_binding.py', 'supplier_stub.py')
RUN = ('CASE-RUNNER-R09.py', 'run_native_case_r09.py', 'EXACT-CASE-TEARDOWN-R09.py',
       'TEARDOWN-GRAMMAR-R09.json', 'case_chain.py')
ARTIFACTS = ('SOURCE-MANIFEST.json', 'BUILD-CLOSURE.json', 'FRONTEND-MANIFEST.json',
             'FRONTEND-BASELINE.json', 'FRONTEND-PHYSICAL-IDENTITY.json')
FRONTEND_ARTIFACTS = ARTIFACTS[2:]
HEX64 = re.compile(r'[0-9a-f]{64}\Z')


def need(ok, message):
    if not ok:
        raise ValueError(message)

def sha(raw):
    return hashlib.sha256(raw).hexdigest()

def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(',', ':'), allow_nan=False).encode()

def decode(raw):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            need(key not in result, 'duplicate_json_key')
            result[key] = value
        return result
    return json.loads(raw, object_pairs_hook=unique,
                      parse_constant=lambda _: (_ for _ in ()).throw(ValueError('nonfinite_json')))

def read(path, expected=None, maximum=8 << 20):
    path = Path(path).absolute()
    need(path == path.resolve(strict=True), 'direct_regular_source_required')
    info = path.lstat()
    need(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and 0 < info.st_size <= maximum,
         'bounded_unique_regular_source_required')
    raw = path.read_bytes()
    need(len(raw) == info.st_size and (expected is None or sha(raw) == expected), 'source_hash_mismatch')
    return raw

def reference(row, expected=None):
    need(type(row) is dict and set(row) == {'path', 'sha256'}
         and HEX64.fullmatch(row['sha256'] or '')
         and (expected is None or row['sha256'] == expected), 'exact_source_reference_required')
    raw = read(row['path'], row['sha256'])
    return raw, decode(raw)

def once(text, before, after):
    need(text.count(before) == 1, 'pinned_fragment_changed:' + before[:90])
    return text.replace(before, after, 1)

def reviewed_rewrite(text, before, after):
    """The two pinned libraries differ only by this already-reviewed rewrite."""
    if text.count(before) == 1:
        return text.replace(before, after, 1)
    need(text.count(before) == 0 and text.count(after) == 1, 'pinned_rewrite_fragment_changed')
    return text

def selected_cases(config):
    contract = config.get('new_writer_incident_recovery')
    need(contract in (None, INCIDENT_RECOVERY_CONTRACT), 'unknown_new_writer_recovery_contract')
    return CASES + (('queue-incident-new-writer',) if contract is not None else ())


def selected_snapshot_planner_policy(config):
    value = config.get('snapshot_planner_policy')
    need(value is None or value == SNAPSHOT_PLANNER_POLICY,
         'unknown_snapshot_planner_policy')
    return value


def selected_hold_budget_policy(config):
    value = config.get('hold_budget_policy')
    need(value in (None, HOLD_BUDGET_POLICY), 'unknown_hold_budget_policy')
    if value is not None:
        need(config.get('recovery_allocation_policy') is None,
             'hold_policy_requires_original_7500_recovery')
        need(config.get('prestart_protection_policy') == prestart_protection.POLICY
             and type(config.get('prestart_non_capture_budget_ms')) is int
             and config['prestart_non_capture_budget_ms'] == 750,
             'hold_policy_requires_complete_prestart_and_750ms_overhead')
    return value


def render_hold_budget(out, selected, prestart_source):
    """Render one explicit profile across admission, qualification and receipts.

    No policy returns the exact original text.  The fixed bridge and all I/O,
    recovery, resource and financial proofs remain outside this transformation.
    """
    need(selected in (None, HOLD_BUDGET_POLICY), 'unknown_hold_budget_policy')
    if selected is None:
        return
    paths = ('operator-r01/cutover_driver.py', 'qualifier-r05/harness.py',
             'production-r01/PRODUCER.py', 'production-r01/CREATE-ONLY.py', 'case-runner-r09/case_chain.py',
             'templates-r09/verify_aggregate.py')
    for path in paths:
        need(re.search(r'(?<![0-9A-Za-z_])11000(?![0-9A-Za-z_])', out[path]) is not None,
             'original_hold_boundary_required:'+path)
        out[path] = rebind_text(out[path], {}, {11000:13000, 12000:14000})
    definition = prestart_protection.source_fragment(prestart_source, {'validate_hold_budget'})
    path = 'operator-r01/cutover_driver.py'
    text = once(out[path], 'def validate(c, now=None):\n', definition+'\n\ndef validate(c, now=None):\n')
    text = once(text, "    t = c['timing']\n",
        "    t = c['timing']\n    validate_hold_budget(t,c.get('recovery'),c.get('hold_budget_policy'))\n")
    text = once(text, "'unqualified_11s_budget'", "'unqualified_explicit_hold_budget'")
    text = once(text, "'hold_ms':t['hold_ms'],'domain':c['domain'],'real_runtime_qualified':False}",
        "'hold_ms':t['hold_ms'],'domain':c['domain'],'real_runtime_qualified':False,"
        "'hold_budget_policy':c['hold_budget_policy'],'hold_limit_ms':13000,"
        "'declared_client_budget_ms':14000,'client_budget_is_declaration':True}")
    text = once(text, "self.j.event('actual-hold',{'milliseconds':elapsed,'within_11s':True})",
        "self.j.event('actual-hold',{'milliseconds':elapsed,'within_11s':elapsed<=11000,"
        "'within_declared_hold':elapsed<=self.c['timing']['hold_ms'],"
        "'hold_budget_policy':self.c.get('hold_budget_policy'),"
        "'hold_limit_ms':self.c['timing']['hold_ms'],"
        "'declared_client_budget_ms':self.c['timing']['client_budget_ms']})")
    text = once(text, "'domain':self.c['domain'],'hold_ms':elapsed,'nginx_qualified'",
        "'domain':self.c['domain'],'hold_ms':elapsed,'hold_budget_policy':self.c.get('hold_budget_policy'),"
        "'hold_limit_ms':self.c['timing']['hold_ms'],'declared_client_budget_ms':self.c['timing']['client_budget_ms'],"
        "'client_budget_is_declaration':True,'nginx_qualified'")
    text = once(text, "and result['nginx_qualified'] is True and result['hold_ms']<=c['timing']['hold_ms']",
        "and result['hold_budget_policy']==c['hold_budget_policy'] and result['hold_limit_ms']==13000"
        " and result['declared_client_budget_ms']==14000 and result['client_budget_is_declaration'] is True\n"
        "             and result['nginx_qualified'] is True and result['hold_ms']<=c['timing']['hold_ms']")
    out[path] = text.replace("'recovery_would_exceed_11s'", "'recovery_would_exceed_declared_hold'")
    path = 'qualifier-r05/harness.py'
    text = once(out[path], 'class Harness:\n', definition+'\n\nclass Harness:\n')
    text = once(text, "        t = self.config['driver_timing']; r = self.config['driver_recovery']\n",
        "        t = self.config['driver_timing']; r = self.config['driver_recovery']\n"
        "        validate_hold_budget(t,r,self.config.get('hold_budget_policy'))\n")
    text = once(text, "'explicit bounded driver timing; no11s relaxation'",
        "'explicit bounded hold policy; fresh runtime qualification required'")
    text = once(text, '                    timing=driver_timing,\n',
        "                    timing=driver_timing,hold_budget_policy=self.config['hold_budget_policy'],\n")
    out[path] = text
    marker = repr(HOLD_BUDGET_POLICY)
    path = 'production-r01/PRODUCER.py'
    text = once(out[path], "and q['hold_ms']<=13000,'actual_native_aggregate_required')",
        "and q['hold_ms']<=13000 and q.get('hold_budget_policy')=="+marker+
        " and q.get('hold_limit_ms')==13000 and q.get('declared_client_budget_ms')==14000"
        " and q.get('client_budget_is_declaration') is True,'actual_native_aggregate_required')")
    out[path] = once(text, "cfg={'acceptance_policy':driver.AUTOMATIC_POLICY,",
        "cfg={'hold_budget_policy':"+marker+",'acceptance_policy':driver.AUTOMATIC_POLICY,")
    path = 'production-r01/CREATE-ONLY.py'
    out[path] = once(out[path], "and 0<q['hold_ms']<=13000,'actual_native_critical_PASS_required')",
        "and 0<q['hold_ms']<=13000 and q.get('hold_budget_policy')=="+marker+
        " and q.get('hold_limit_ms')==13000 and q.get('declared_client_budget_ms')==14000"
        " and q.get('client_budget_is_declaration') is True,'actual_native_critical_PASS_required')")
    path = 'case-runner-r09/case_chain.py'
    text = once(out[path], "    cfg=p['config'];scope=runner.SCOPES[case]\n",
        "    cfg=p['config'];scope=runner.SCOPES[case]\n"
        "    driver.validate_hold_budget(cfg['driver_timing'],cfg['driver_recovery'],cfg.get('hold_budget_policy'))\n")
    out[path] = once(text, "and 0<proof['hold_ms']<=13000,'normal_positive_result')",
        "and 0<proof['hold_ms']<=13000 and proof.get('hold_budget_policy')=="+marker+
        " and proof.get('hold_limit_ms')==13000 and proof.get('declared_client_budget_ms')==14000"
        " and proof.get('client_budget_is_declaration') is True,'normal_positive_result')")
    path = 'templates-r09/verify_aggregate.py'
    text = once(out[path], "        cfg=initial['config'];nonce=cfg['driver_nonce']; nonces.add(nonce)\n",
        "        cfg=initial['config'];nonce=cfg['driver_nonce']; nonces.add(nonce)\n"
        "        check(cfg.get('hold_budget_policy')=="+marker+
        " and cfg['driver_timing']['hold_ms']==13000 and cfg['driver_timing']['client_budget_ms']==14000"
        " and cfg['driver_timing']['recovery_reserve_ms']==7500"
        " and cfg['driver_timing']['resume_margin_ms']==750"
        " and cfg['driver_timing']['qualified_forward_remaining_ms']==6500"
        " and cfg['driver_recovery']=={'enabled':True,'maximum_ms':7500},'explicit hold budget profile')\n")
    text = once(text, "and bounded(v['hold_ms'],13000) and v['hold_ms']==agg['hold_ms']==row['hold_ms'],'positive')",
        "and bounded(v['hold_ms'],13000) and v['hold_ms']==agg['hold_ms']==row['hold_ms']"
        " and v.get('hold_budget_policy')==agg.get('hold_budget_policy')=="+marker+
        " and v.get('hold_limit_ms')==agg.get('hold_limit_ms')==13000"
        " and v.get('declared_client_budget_ms')==agg.get('declared_client_budget_ms')==14000"
        " and v.get('client_budget_is_declaration') is agg.get('client_budget_is_declaration') is True,'positive')")
    out[path] = once(text, "'real_generation':0,'independent_native_execution':False}",
        "'hold_budget_policy':agg['hold_budget_policy'],'hold_limit_ms':agg['hold_limit_ms'],"
        "'declared_client_budget_ms':agg['declared_client_budget_ms'],"
        "'client_budget_is_declaration':agg['client_budget_is_declaration'],"
        "'real_generation':0,'independent_native_execution':False}")
    path = 'templates-r09/PREPARE-INPUT.UNARMED.template.json'
    template = decode(out[path])
    need(template['driver_timing']['hold_ms'] == 11000
         and template['driver_timing']['client_budget_ms'] == 12000,
         'original_template_hold_budget_required')
    template['hold_budget_policy'] = HOLD_BUDGET_POLICY
    template['driver_timing'].update(hold_ms=13000, client_budget_ms=14000)
    prestart_protection.validate_hold_budget(template['driver_timing'],template['driver_recovery'],selected)
    out[path] = canonical(template).decode()+'\n'


def render_recovery_allocation(out, selected):
    """Reallocate an explicit 500ms inside the same outer hold deadline.

    The extra reserve tightens pre-stop admission. This source-only profile
    needs fresh qualification; it does not change prior failed evidence or
    grant a longer bridge/client deadline.
    """
    need(selected in (None, RECOVERY_ALLOCATION_POLICY), 'unknown_recovery_allocation_policy')
    if selected is None:
        return
    counts = {'templates-r09/PREPARE-INPUT.UNARMED.template.json':2,
              'templates-r09/verify_aggregate.py':2,
              'case-runner-r09/case_chain.py':4,
              'production-r01/PRODUCER.py':2}
    for path, count in counts.items():
        need(out[path].count('7500') == count, 'recovery_allocation_fragment_count:'+path)
    for path in counts:
        out[path] = out[path].replace('7500', '8000')


def render_process_disappearance(text):
    """ESRCH while reading procfs means the exact process has disappeared."""
    nodes = [n for n in ast.parse(text).body if isinstance(n, ast.FunctionDef)
             and n.name == 'proc_identity']
    need(len(nodes) == 1, 'one_proc_identity_definition_required')
    node = nodes[0]
    lines = text.splitlines(keepends=True)
    before = ''.join(lines[node.lineno-1:node.end_lineno])
    after = reviewed_rewrite(before, '    except FileNotFoundError:\n',
        '    except (FileNotFoundError, ProcessLookupError):\n')
    lines[node.lineno-1:node.end_lineno] = [after]
    return ''.join(lines)


def render_snapshot_planner_policy(text, selected):
    """Opt in to one transaction-local planner change, never a lighter DTO.

    A rendered source is not proof of performance or of the cause of any prior
    failure. The default returns the exact original source bytes.
    """
    selected_snapshot_planner_policy({'snapshot_planner_policy': selected})
    if selected is None:
        return text
    before = '''    return """SET LOCAL enable_mergejoin=off;
SET LOCAL enable_nestloop=off;
SET LOCAL enable_hashjoin=on;
LOCK TABLE public.tasks,public.wallet_funding_requests IN ACCESS SHARE MODE;'''
    after = before.replace('return """', 'return """SET LOCAL jit=off;\n', 1)
    return reviewed_rewrite(text, before, after)


def render_incident_qualification(out, cases, policy_hash, port_base):
    """Only the opted-in new text closure receives the fifth actual case."""
    path = 'qualifier-r05/harness.py'
    before='ports[0] in ('+','.join(str(port_base+4*i) for i in range(4))+')'
    after='ports[0] in ('+','.join(str(port_base+4*i) for i in range(len(cases)))+')'
    out[path] = once(out[path], before, after)
    path = 'qualifier-r05/supplier_stub.py'
    before='args.port not in ('+','.join(str(port_base+4*i+1) for i in range(4))+')'
    after='args.port not in ('+','.join(str(port_base+4*i+1) for i in range(len(cases)))+')'
    out[path] = once(out[path], before, after)
    path = 'seeder/main.go'
    before='`^('+'|'.join(str(port_base+4*i+1) for i in range(4))+')$`'
    after='`^('+'|'.join(str(port_base+4*i+1) for i in range(len(cases)))+')$`'
    out[path] = once(out[path], before, after)
    path = 'production-r01/CREATE-ONLY.py'
    text = once(out[path], "set(q['cases'])=={'positive','commit-ack-loss','prestart-recovery','poststart-no-old'}",
        "set(q['cases'])=={'positive','commit-ack-loss','prestart-recovery','poststart-no-old','queue-incident-new-writer'}")
    text = once(text, "         'full_current_qualification_required')\n",
        "         'full_current_qualification_required')\n"
        "    need(q.get('postwarm_queue_incident_new_writer_qualified') is True\n"
        "         and q.get('incident_recovery_policy_sha256')=="+repr(policy_hash)+",\n"
        "         'actual_queue_incident_new_writer_qualification_required')\n")
    out[path] = text
    for name in ('CASE-RUNNER-R09.py', 'run_native_case_r09.py'):
        path = 'case-runner-r09/' + name
        out[path] = assignments(out[path], {'CASES': cases})
    path = 'case-runner-r09/case_chain.py'
    text = out[path]
    text = once(text, "len(plan['cases'])==4", "len(plan['cases'])==len(CASES)")
    text = once(text, "len(set(runner.SCOPES.values()))==4", "len(set(runner.SCOPES.values()))==len(CASES)")
    text = once(text, "        else:\n            need(audit['original_commit_transport_calls']==1", """        elif case=='queue-incident-new-writer':
            recovery=proof.get('new_writer_recovery_result')
            need(failed['error_code']=='bridge_incident_or_mode' and failed['old_restart_performed'] is False
                and failed['candidate_may_write'] is True and failed['old_exited'] is True
                and failed['resumed'] is False and failed['inflight'] is None
                and obs['old']['state']['Running'] is False and obs['candidate']['state']['Running'] is True
                and proof.get('new_writer_recovery_only') is True and type(recovery) is dict
                and recovery['status']=='FAILED_RECOVERY_ONLY' and recovery['resumed'] is True
                and recovery['resume_attempts']==1 and recovery['smooth_release_pass'] is False
                and proof['incident_recovery_policy_sha256']==recovery['policy_sha256']==driver.INCIDENT_RECOVERY_POLICY_SHA256
                and recovery['original_failed_sha256']==proof['original_driver_FAILED_sha256']
                and audit['actual_queue_rejected']>0 and audit['actual_queue_queued']>0,
                'current_new_writer_recovery_preserves_original_incident')
        else:
            need(audit['original_commit_transport_calls']==1""")
    text = once(text,
        "        elif case=='commit-ack-loss':\n            row['original_commit_transport_calls']=v['audit']['original_commit_transport_calls']\n",
        "        elif case=='commit-ack-loss':\n            row['original_commit_transport_calls']=v['audit']['original_commit_transport_calls']\n"
        "        elif case=='queue-incident-new-writer':\n"
        "            row.update(new_writer_recovery=v['new_writer_recovery_result'],original_incidents=v['audit'])\n")
    text = once(text,
        "        poststart_no_old_restart_qualified=True,unknown_ACK_no_repeat_qualified=True)\n",
        "        poststart_no_old_restart_qualified=True,unknown_ACK_no_repeat_qualified=True,\n"
        "        postwarm_queue_incident_new_writer_qualified=True,incident_recovery_policy_sha256="+repr(policy_hash)+")\n")
    text = once(text, "        elif case=='prestart-recovery':\n            result=cfg['root']+'/FAULT-RESULT-'",
        "        elif case in ('prestart-recovery','queue-incident-new-writer'):\n            result=cfg['root']+'/FAULT-RESULT-'")
    out[path] = text
    path = 'templates-r09/verify_aggregate.py'
    text = assignments(out[path], {'CASES': cases})
    for before, after in (("len(plan['cases'])==4", "len(plan['cases'])==len(CASES)"),
                          ("len(set(scopes.values()))==4", "len(set(scopes.values()))==len(CASES)"),
                          ("for v in scopes.values()})==4", "for v in scopes.values()})==len(CASES)"),
                          ("len(nonces)==len(controls)==len(dbs)==4", "len(nonces)==len(controls)==len(dbs)==len(CASES)")):
        text = once(text, before, after)
    text = once(text, "            else:\n                check(v['status']=='ACTUAL_SYNTHETIC_BOUNDARY_CONTAINMENT_PASS'",
        """            elif c=='queue-incident-new-writer':
                recovery=v['new_writer_recovery_result']
                check(v['status']=='ACTUAL_SYNTHETIC_BOUNDARY_CONTAINMENT_PASS'
                    and err['error_code']=='bridge_incident_or_mode' and err['old_restart_performed'] is False
                    and err['candidate_may_write'] is True and err['old_exited'] is True
                    and err['resumed'] is False and err['inflight'] is None
                    and state['old']['state']['Running'] is False and state['candidate']['state']['Running'] is True
                    and a['actual_queue_rejected']>0 and a['actual_queue_queued']>0
                    and recovery['status']=='FAILED_RECOVERY_ONLY' and recovery['resume_attempts']==1
                    and recovery['resumed'] is True and recovery['smooth_release_pass'] is False
                    and recovery['original_failed_sha256']==v['original_driver_FAILED_sha256']
                    and recovery['policy_sha256']==v['incident_recovery_policy_sha256']==agg['incident_recovery_policy_sha256']
                    and agg['postwarm_queue_incident_new_writer_qualified'] is True
                    and bounded(recovery['hold_ms'],11000),'queue incident current new writer recovery')
            else:
                check(v['status']=='ACTUAL_SYNTHETIC_BOUNDARY_CONTAINMENT_PASS'""")
    text = once(text, "'status':'LOCAL_INDEPENDENT_VERIFICATION_OF_FOUR_ACTUAL_RECEIPTS'",
                      "'status':'LOCAL_INDEPENDENT_VERIFICATION_OF_FIVE_ACTUAL_RECEIPTS'")
    out[path] = text

def constants(text):
    result = {}
    for node in ast.parse(text).body:
        if isinstance(node, ast.Assign):
            for target in node.targets:
                if isinstance(target, ast.Name):
                    try:
                        result[target.id] = ast.literal_eval(node.value)
                    except (ValueError, TypeError):
                        pass
    return result

def assignments(text, values):
    lines = text.splitlines(keepends=True)
    spans = []
    for node in ast.parse(text).body:
        if isinstance(node, ast.Assign):
            for target in node.targets:
                if isinstance(target, ast.Name) and target.id in values:
                    spans.append((node.lineno - 1, node.end_lineno, target.id))
    need({name for _, _, name in spans} == set(values), 'missing_unique_bound_assignment')
    need(len(spans) == len(values), 'duplicate_bound_assignment')
    for start, end, name in reversed(spans):
        lines[start:end] = [name + ' = ' + repr(values[name]) + '\n']
    return ''.join(lines)

def manifest_files(manifest):
    need(manifest.get('git_status') == 'clean' and re.fullmatch('[0-9a-f]{40}',manifest.get('tree','')),
         'clean_complete_source_manifest_required')
    rows=manifest.get('tracked_files')
    need(type(rows) is list and rows,'full_tracked_source_rows_required')
    files={}
    for row in rows:
        need(type(row) is dict and set(row)=={'path','kind','bytes','sha256'},'exact_tracked_row_required')
        name=row['path'];path=PurePosixPath(name) if type(name) is str else None
        need(path is not None and name and not path.is_absolute() and '..' not in path.parts
             and str(path)==name and '\\' not in name and '\x00' not in name and name not in files
             and row['kind']=='file' and type(row['bytes']) is int and row['bytes']>=0
             and HEX64.fullmatch(row['sha256'] or ''),'unique_valid_tracked_source_row_required')
        files[name]=row['sha256']
    return files


def reviewed_protected_source_closure(config, original, parent, source, files):
    """Keep protected code exact, with one separately reviewed H3 insertion.

    The full 508 file pin authorizes only the original-response rejection
    recovery added to the H3 branch. Its pinned successor library promotes
    those same bytes to the old-writer role. Asset refresh/cleanup and
    authentication code have no caller-supplied override. Fresh runtime
    qualification remains required for each new candidate and closure.
    """
    auth = constants(original['operator-r01/auth_capture.py'])['AUTH_SOURCE_CLOSURE']
    for name,digest in auth['candidate'].items():
        need(files.get(name)==digest,'protected_app_source_changed:'+name)
    assets = copy.deepcopy(constants(original['operator-r01/reference_protection.py'])['ASSET_SOURCE_CLOSURE'])
    if (config['template_receipt']['sha256']==SUCCESSOR_TEMPLATE_RECEIPT_SHA
            and parent.get('source')==H3_RECEIPT_PARENT_SOURCE
            and source==H3_RECEIPT_SUCCESSOR_SOURCE):
        name = 'service/task_polling.go'
        need(manifest_files(parent).get(name)==H3_POLLING_PARENT_SHA
             and assets['old'].get(name)==assets['candidate'].get(name)==H3_POLLING_PARENT_SHA,
             'reviewed_H3_polling_parent_binding_changed')
        assets['candidate'][name] = H3_POLLING_SUCCESSOR_SHA
    elif config['template_receipt']['sha256']==H3_RESPONSE_TEMPLATE_RECEIPT_SHA:
        name = 'service/task_polling.go'
        need(parent.get('source')==H3_RECEIPT_SUCCESSOR_SOURCE
             and manifest_files(parent).get(name)==H3_POLLING_SUCCESSOR_SHA
             and assets['old'].get(name)==H3_POLLING_PARENT_SHA
             and assets['candidate'].get(name)==H3_POLLING_SUCCESSOR_SHA,
             'reviewed_H3_response_parent_binding_changed')
        # The prior candidate is now the actual old writer. Its exact file
        # stays protected in both roles; this grants no new polling override.
        assets['old'][name] = H3_POLLING_SUCCESSOR_SHA
    elif config['template_receipt']['sha256']==H3_BALANCE_TEMPLATE_RECEIPT_SHA:
        parent_files = manifest_files(parent)
        need(parent.get('source')==H3_BALANCE_TEMPLATE_SOURCE
             and assets['old']==assets['candidate']
             and all(parent_files.get(name)==digest
                     for name,digest in assets['old'].items()),
             'reviewed_H3_balance_parent_binding_changed')
    for name,digest in assets['candidate'].items():
        need(files.get(name)==digest,'protected_app_source_changed:'+name)
    return assets

def validate_normal_frontend(raws, source, tree, closure, parent, current_source=False, files=None):
    front=decode(raws['FRONTEND-MANIFEST.json'])
    baseline=decode(raws['FRONTEND-BASELINE.json'])
    physical=decode(raws['FRONTEND-PHYSICAL-IDENTITY.json'])
    count=front.get('count')
    need(type(count) is int and count>0 and front.get('candidate_source')==source
         and front.get('source_frontend_baseline')==source and front.get('all_baseline_hashes_match') is True,
         'actual_frontend_source_and_count_required')
    need(baseline.get('candidate_source')==source and baseline.get('source_tree')==tree
         and baseline.get('count')==count and physical.get('candidate_source')==source
         and physical.get('source_frontend_baseline')==source and physical.get('count')==count
         and all(physical.get(k) is True for k in ('all_baseline_hashes_match',
                 'all_build_device_inode_match','read_only_operation')),
         'actual_frontend_baseline_physical_binding_required')
    need(physical.get('supplements_manifest_sha256')==sha(raws['FRONTEND-MANIFEST.json'].encode())
         and physical.get('frontend_baseline_manifest_sha256')==sha(raws['FRONTEND-BASELINE.json'].encode()),
         'actual_frontend_document_hash_pair_required')
    need(all(type(doc.get('files')) is list and len(doc['files'])==count for doc in (front,baseline,physical)),
         'complete_actual_frontend_rows_required')
    maps=[]
    for doc,extra in [(front,set()),(baseline,{'mode','mtime_ns'}),
                      (physical,{'mode','mtime_ns','same_build_identity'})]:
        rows={}
        for row in doc['files']:
            need(type(row) is dict and set(row)=={'path','bytes','sha256','dev','ino'}|extra,
                 'exact_actual_frontend_row_shape')
            name=row['path'];path=PurePosixPath(name) if type(name) is str else None
            need(path is not None and name.startswith('web/dist/') and '..' not in path.parts
                 and str(path)==name and name not in rows and type(row['bytes']) is int and row['bytes']>=0
                 and type(row['sha256']) is str and HEX64.fullmatch(row['sha256'])
                 and all(type(row[k]) is int and row[k]>0 for k in ('dev','ino')),
                 'actual_frontend_row_value_or_duplicate')
            if extra:
                need(row['mode'] in ('0o600','0o644') and type(row['mtime_ns']) is int and row['mtime_ns']>=0,
                     'actual_frontend_mode_mtime_required')
            if 'same_build_identity' in extra:
                need(row['same_build_identity'] is True,'actual_same_build_identity_required')
            rows[name]=row
        maps.append(rows)
    front_rows,base_rows,physical_rows=maps
    need(set(front_rows)==set(base_rows)==set(physical_rows),'actual_frontend_path_sets_differ')
    for name,row in front_rows.items():
        need(all(base_rows[name][k]==row[k]==physical_rows[name][k] for k in row)
             and all(base_rows[name][k]==physical_rows[name][k] for k in ('mode','mtime_ns')),
             'actual_frontend_file_hash_dev_inode_changed')
    modes={r['mode'] for r in base_rows.values()}
    total=sum(r['bytes'] for r in front_rows.values())
    need(len(modes)==1 and all(doc.get('total_bytes')==total for doc in (front,baseline,physical)),
         'actual_frontend_total_or_uniform_mode_changed')
    if current_source:
        proof=baseline.get('frontend_build_result',{})
        need(closure.get('frontend_origin')=='own_normal_frontend_build'
             and closure.get('old_frontend_reused') is False
             and proof.get('source')==source and proof.get('command')==['bun','run','build']
             and type(proof.get('exit')) is int and proof['exit']==0
             and type(files) is dict and files,
             'actual_current_source_frontend_build_required')
        web_sources={k:v for k,v in files.items() if k.startswith('web/')}
        need(web_sources and proof.get('web_source_sha256')==sha(canonical(web_sources)),
             'actual_current_frontend_source_binding_required')
        log=proof.get('log',{})
        need(type(log) is dict and set(log)=={'path','sha256'}
             and HEX64.fullmatch(log['sha256'] or ''),'actual_current_frontend_log_binding_required')
        raw=read(log['path'],log['sha256'])
        need(b'$ rsbuild build' in raw
             and len(re.findall(rb'(?m)^ready[ \t]+built in [0-9]+(?:\.[0-9]+)?s[ \t]*$',raw))==1
             and not re.search(rb'(?m)^(?:error|ERROR)[ \t:]',raw),
             'actual_current_normal_frontend_success_required')
        return
    old_front=decode(parent['artifacts/FRONTEND-MANIFEST.json'])
    projection=lambda rows:{r['path']:(r['bytes'],r['sha256']) for r in rows}
    need(projection(front['files'])==projection(old_front['files']),
         'actual_frontend_reuse_content_changed')
    old_build=decode(parent['artifacts/BUILD-CLOSURE.json'])
    reuse_hash=old_build['frontend_reuse_baseline_sha256']
    proof=baseline.get('frontend_build_result',{})
    need(closure.get('frontend_origin')=='verified_existing_same_worktree_normal_frontend_output'
         and closure.get('frontend_reuse_source')==old_build['frontend_reuse_source']
         and closure.get('frontend_reuse_baseline_sha256')==reuse_hash
         and proof.get('origin')=='verified_prior_normal_build_not_new_frontend_build'
         and proof.get('source')==old_build['frontend_reuse_source'] and proof.get('baseline_sha256')==reuse_hash,
         'actual_frontend_original_reuse_provenance_required')

def application_build(config, original, raws, artifact_mode):
    frontend_policy=config.get('frontend_build_policy')
    need(frontend_policy in (None,FRONTEND_BUILD_POLICY),'unknown_frontend_build_policy')
    current_frontend=frontend_policy==FRONTEND_BUILD_POLICY
    manifest_raw=raws['SOURCE-MANIFEST.json'];manifest=decode(manifest_raw)
    closure_raw=raws['BUILD-CLOSURE.json'];closure=decode(closure_raw)
    files=manifest_files(manifest)
    parent=decode(original['artifacts/SOURCE-MANIFEST.json'])
    parent_build=decode(original['artifacts/BUILD-CLOSURE.json'])
    parent_files=manifest_files(parent)
    source=manifest.get('source');version=closure.get('version')
    need(type(source) is str and re.fullmatch('[0-9a-f]{40}',source)
         and source != parent.get('source')
         and closure.get('source')==source,'new_app_build_source_pair_required')
    need(type(version) is str and 0<len(version)<=128 and version!=
         parent_build['version'],'new_normal_build_version_required')
    need(type(closure.get('exit')) is int and closure['exit']==0
         and all(closure.get(k) is True for k in ('source_unchanged','source_tree_clean',
             'all_tracked_source_unchanged_after_build','nativeVcsPresent'))
         and closure.get('verifiedGnuBuildID')==source and closure.get('goos')=='linux'
         and closure.get('goarch')=='amd64' and type(closure.get('elf_machine')) is int
         and closure['elf_machine']==62,
         'normal_clean_native_build_required')
    normal=closure.get('normal_build')
    need(type(normal) is dict and normal.get('source')==source and normal.get('version')==version
         and type(normal.get('exit')) is int and normal['exit']==0
         and type(normal.get('command')) is list and '-buildvcs=true' in normal['command'],
         'normal_build_command_source_version_required')
    elf=closure.get('artifact_sha256');size=closure.get('artifact_bytes')
    need(type(elf) is str and HEX64.fullmatch(elf) and elf!=parent_build['artifact_sha256']
         and type(size) is int and 0<size<200<<20
         and closure.get('binary_identity',{}).get('st_size')==size,
         'new_exact_normal_ELF_identity_required')
    need(closure.get('source_manifest_sha256')==config['source_manifest']['sha256']
         and type(closure.get('source_tracked_count')) is int
         and type(closure.get('source_tracked_files')) is int
         and closure.get('source_tracked_count')==closure.get('source_tracked_files')==len(files),
         'new_source_manifest_count_and_hash_required')
    for key,value in (('app_source',source),('elf_sha256',elf),('elf_bytes',size)):
        need(key not in config or config[key]==value,'caller_app_hint_disagrees_with_build:'+key)
    need(files.get('main.go')==parent_files.get('main.go'),'main_signal_source_changed')
    asset_closure = reviewed_protected_source_closure(config,original,parent,source,files)
    if not current_frontend:
        need({k:v for k,v in files.items() if k.startswith('web/')}==
             {k:v for k,v in parent_files.items() if k.startswith('web/')},'frontend_source_changed')
    frontend=decode(raws['FRONTEND-MANIFEST.json'])
    for key,name in [('frontend_manifest_sha256','FRONTEND-MANIFEST.json'),
                     ('frontend_baseline_manifest_sha256','FRONTEND-BASELINE.json'),
                     ('frontend_physical_identity_sha256','FRONTEND-PHYSICAL-IDENTITY.json')]:
        need(closure.get(key)==sha(raws[name].encode()),
             'normal_build_must_reference_selected_frontend:'+key)
    need(closure.get('frontend_files')==frontend['count'] and closure.get('frontend_bytes')==frontend['total_bytes']
         and closure.get('old_frontend_reused') is (not current_frontend),
         'normal_build_frontend_origin_facts_required')
    if artifact_mode=='actual_five_normal_build':
        validate_normal_frontend(raws,source,manifest['tree'],closure,original,current_frontend,files)
    changed=[{'path':name,'before_sha256':parent_files.get(name),'after_sha256':files.get(name)}
             for name in sorted(set(parent_files)|set(files)) if parent_files.get(name)!=files.get(name)]
    need(changed,'new_application_source_difference_required')
    return {'source':source,'version':version,'elf':elf,'bytes':size,'count':len(files),
            'main':files['main.go'],'frontend_count':frontend['count'],'changed_files':changed,
            'manifest_raw':manifest_raw,'closure_raw':closure_raw,'artifacts':raws,
            'frontend_source':source,'asset_source_closure':asset_closure}

def validate_config(config):
    need(config.get('schema') == 1 and config.get('execution') is False
         and config.get('phase') in ('image-seeder', 'whole'), 'source_only_phase_required')
    selected_snapshot_planner_policy(config)
    prestart_protection.selected(config)
    request = config.get('request_id')
    need(type(request) is str and str(uuid.UUID(request)) == request, 'canonical_new_request_required')
    need(config.get('new_backups') == config.get('production_db_copies') == 0,
         'no_database_copy_or_backup')
    short = request[:8]
    prefix, qual_prefix = 'harnes-release-'+short+'-', 'harnes-qual-'+short+'-'
    need(re.fullmatch('/root/'+prefix+'[0-9a-f]{32}', config.get('stage', '')), 'new_stage_required')
    scopes = config.get('case_scopes')
    cases = selected_cases(config)
    need(type(scopes) is dict and set(scopes) == set(cases)
         and all(type(v) is str and re.fullmatch(qual_prefix+'[0-9a-f]{32}', v) for v in scopes.values())
         and len({v[-32:-20] for v in scopes.values()}) == len(cases), 'distinct_new_scopes_required')
    port = config.get('port_base')
    maximum_port_base = 64980 if len(cases) == 5 else 64985
    need(type(port) is int and 20000 <= port <= maximum_port_base, 'bounded_case_ports_required')
    need(type(config.get('deployment_source')) is str
         and re.fullmatch('[0-9a-f]{40}', config['deployment_source']), 'deployment_source_role_required')
    refs = config.get('actual_artifact_refs')
    need(type(refs) is dict and set(refs) == set(ARTIFACTS), 'five_actual_normal_artifact_refs_required')
    return prefix, qual_prefix


def load_templates(config):
    pin = config['template_receipt']['sha256']
    need(pin in (TEMPLATE_RECEIPT_SHA, CURRENT_TEMPLATE_RECEIPT_SHA, FIVE_CASE_TEMPLATE_RECEIPT_SHA,
                 SUCCESSOR_TEMPLATE_RECEIPT_SHA, H3_RESPONSE_TEMPLATE_RECEIPT_SHA,
                 H3_BALANCE_TEMPLATE_RECEIPT_SHA),
         'unreviewed_template_receipt')
    _, receipt = reference(config['template_receipt'], pin)
    names = ({'image/PREPARE-IMAGE.py', 'image/remote_guard.py', 'seeder/main.go',
              'templates-r09/FOUR-CASE-PLAN-R09.json', 'templates-r09/PREPARE-INPUT.UNARMED.template.json',
              'templates-r09/verify_aggregate.py', 'production-r01/CREATE-ONLY.py',
              'production-r01/LAUNCH.py', 'production-r01/PRODUCER.py', 'production-r01/SUPERVISOR.py',
              'production-r01/production_binding.py', 'baseline.json', 'service-caps.json', 'binding.json', 'spec.json'}
             | {'operator-r01/'+n for n in OPS} | {'qualifier-r05/'+n for n in QUAL}
             | {'case-runner-r09/'+n for n in RUN} | {'artifacts/'+n for n in ARTIFACTS})
    need(receipt.get('status') == 'SOURCE_ONLY_NOT_RUNTIME_QUALIFIED' and receipt.get('phase') == 'whole'
         and set(receipt.get('sources', {})) == names and len(names) == 39
         and all(receipt.get(k) == 0 for k in ('execution','approvals','operation_nonces',
             'database_creations','network','production_changes')), 'pinned_source_only_library_required')
    need(config['request_id'] != receipt['request_id'], 'historical_request_must_not_replay')
    if pin in (FIVE_CASE_TEMPLATE_RECEIPT_SHA, SUCCESSOR_TEMPLATE_RECEIPT_SHA,
               H3_RESPONSE_TEMPLATE_RECEIPT_SHA, H3_BALANCE_TEMPLATE_RECEIPT_SHA):
        need(receipt.get('new_writer_incident_recovery') == INCIDENT_RECOVERY_CONTRACT
             and receipt.get('planned_qualification_cases') == list(CASES) + ['queue-incident-new-writer']
             and receipt.get('incident_recovery_policy_sha256') == sha(read(incident_recovery.__file__))
             and config.get('new_writer_incident_recovery') == INCIDENT_RECOVERY_CONTRACT,
             'reviewed_five_case_policy_must_remain_enabled')
    if pin in (SUCCESSOR_TEMPLATE_RECEIPT_SHA, H3_RESPONSE_TEMPLATE_RECEIPT_SHA,
               H3_BALANCE_TEMPLATE_RECEIPT_SHA):
        expected_parent = {
            SUCCESSOR_TEMPLATE_RECEIPT_SHA: ('5322dd6c4f817cf7521c9581f7a07dd9d2b13867',
                                            'a0bc4d1dad5044275cc74e722531bce431e16546'),
            H3_RESPONSE_TEMPLATE_RECEIPT_SHA: (H3_RECEIPT_SUCCESSOR_SOURCE,H3_RESPONSE_TEMPLATE_DEPLOYMENT_SOURCE),
            H3_BALANCE_TEMPLATE_RECEIPT_SHA: (H3_BALANCE_TEMPLATE_SOURCE,H3_BALANCE_TEMPLATE_SOURCE),
        }[pin]
        need((receipt.get('app_source'),receipt.get('deployment_source'))==expected_parent,
             'reviewed_successor_application_parent_required')
        # These transformations are already present in this exact source
        # library. A successor may rebind identities, not remove its protections
        # or apply the same source overlay a second time.
        for name, value in (
                ('snapshot_planner_policy', SNAPSHOT_PLANNER_POLICY),
                ('prestart_protection_policy', prestart_protection.POLICY),
                ('hold_budget_policy', HOLD_BUDGET_POLICY),
                ('frontend_build_policy', FRONTEND_BUILD_POLICY),
                ('platform_refund_protection_policy', platform_refund_protection.POLICY)):
            need(config.get(name) == receipt.get(name) == value,
                 'reviewed_successor_profile_must_remain_enabled:'+name)
        need(config.get('recovery_allocation_policy') is None
             and receipt.get('recovery_allocation_policy') is None
             and prestart_protection.selected(config) == receipt.get('prestart_protection_budgets')
             == {'non_capture_ms':750, 'restore_only_ms':30000},
             'reviewed_successor_budget_must_remain_unchanged')
        for name, module in (
                ('runtime_policy_sha256', policy),
                ('incident_recovery_policy_sha256', incident_recovery),
                ('prestart_protection_source_sha256', prestart_protection),
                ('platform_refund_protection_source_sha256', platform_refund_protection)):
            need(config.get(name) == receipt.get(name) == sha(read(module.__file__)),
                 'reviewed_successor_policy_source_changed:'+name)
    root = Path(config['template_directory']).absolute()
    need(root == root.resolve(strict=True), 'direct_template_directory_required')
    original = {name:read(root/name, digest).decode() for name,digest in receipt['sources'].items()}
    for name in ('bounded_api_host_config','validate_api_host_config_transition'):
        pinned = next(n for n in ast.parse(original['operator-r01/runtime_io.py']).body
                      if isinstance(n, ast.FunctionDef) and n.name == name)
        current = next(n for n in ast.parse(read(policy.__file__)).body
                       if isinstance(n, ast.FunctionDef) and n.name == name)
        need(ast.dump(pinned, include_attributes=False) == ast.dump(current, include_attributes=False),
             'reviewed_runtime_policy_body_changed:'+name)
    return original, receipt


def fresh_baseline(config, receipt, original):
    raw, baseline = reference(config['baseline'])
    _, caps = reference(config['service_caps'])
    live = baseline['live']
    previous_build = decode(original['artifacts/BUILD-CLOSURE.json'])
    need(baseline.get('request_id') == config['request_id'] and baseline.get('read_only') is True
         and live.get('source') == receipt['app_source'] == previous_build['source']
         and live.get('elf') == previous_build['artifact_sha256'], 'fresh_current_application_identity_required')
    need(HEX64.fullmatch(live.get('cid','')) and type(live.get('pid')) is int and live['pid'] > 0
         and type(live.get('birth')) is int and live['birth'] > 0 and live.get('stop') == 'SIGINT'
         and live.get('port3011open') is False and live.get('strictSpacePass') is True,
         'current_process_no_bridge_and_native_stop_required')
    need(all(type(live.get(k)) is str and HEX64.fullmatch(live[k])
             for k in ('config','hostconfig','env','nginxall','snippet_hash'))
         and type(live.get('lock')) is list and len(live['lock']) == 2
         and all(type(v) is int and v > 0 for v in live['lock']), 'complete_current_hash_and_lock_facts_required')
    used, free = live.get('used'), live.get('available')
    need(type(used) is int and type(free) is int and used >= 0 and free >= 0
         and 100*(used+(1<<30)) < 93*(used+free) and free-(1<<30) >= 3<<30,
         'strict93_positive1GiB_growth_floor3GiB_required')
    need(set(baseline['services']) == {'api','pg','redis'}, 'exact_three_services_required')
    for service in baseline['services'].values():
        mounts = service['mounts_full_entries']
        need(type(mounts) is list and sha(canonical(sorted(canonical(x).decode() for x in mounts))) ==
             service['mounts_full_entry_signature_sha256'], 'full_mount_multiset_required')
        name = service['name'].lstrip('/')
        need(caps[name]['id'] == service['id'] and caps[name]['image'] == service['image']
             and caps[name]['pid'] == service['pid'] and caps[name]['config'] == service['config_sha256']
             and caps[name]['hostconfig'] == service['host_config_sha256'], 'current_service_caps_mismatch')
    api = baseline['services']['api']
    need(api['id'] == live['cid'] and api['pid'] == live['pid'] and api['birth'] == live['birth']
         and api['image'] == receipt['candidate_image'] and api['config_sha256'] == live['config']
         and api['host_config_sha256'] == live['hostconfig'] and api['env_sha256'] == live['env'],
         'live_API_and_full_service_identity_disagree')
    log_config = live.get('api_log_config')
    need(log_config == policy.bounded_api_host_config({})['LogConfig'], 'actual_current_bounded_log_config_required')
    old = dict(source=live['source'],version=previous_build['version'],cid=live['cid'],pid=live['pid'],
               birth=live['birth'],elf=live['elf'],image=api['image'],log_config=log_config)
    return raw.decode(), baseline, caps, old


def substitute(text, mapping):
    pairs = {str(k):str(v) for k,v in mapping.items() if str(k) != str(v)}
    if not pairs:
        return text
    pattern = re.compile('|'.join(re.escape(k) for k in sorted(pairs, key=len, reverse=True)))
    return pattern.sub(lambda match:pairs[match[0]], text)


def rebind_text(text, mapping, numbers):
    text = substitute(text, mapping)
    pattern = re.compile(r'(?<![0-9A-Za-z_])('+'|'.join(str(v) for v in numbers)+r')(?![0-9A-Za-z_])')
    return pattern.sub(lambda match:str(numbers[int(match[0])]), text)


def nested_assignment(text, name, value):
    nodes = [n for n in ast.walk(ast.parse(text)) if isinstance(n,ast.Assign)
             and any(isinstance(t,ast.Name) and t.id == name for t in n.targets)]
    need(len(nodes) == 1, 'one_image_assignment_required:'+name)
    node = nodes[0]
    lines = text.splitlines(keepends=True)
    lines[node.lineno-1:node.end_lineno] = [' '*node.col_offset+name+' = '+repr(value)+'\n']
    return ''.join(lines)


def prepare(config):
    prefix, qual_prefix = validate_config(config)
    hold_budget = selected_hold_budget_policy(config)
    refund_policy=platform_refund_protection.selected(config)
    recovery_allocation = config.get('recovery_allocation_policy')
    need(recovery_allocation in (None, RECOVERY_ALLOCATION_POLICY), 'unknown_recovery_allocation_policy')
    cases = selected_cases(config)
    snapshot_planner_policy = selected_snapshot_planner_policy(config)
    prestart_budgets = prestart_protection.selected(config)
    prestart_raw = None
    if prestart_budgets is not None:
        prestart_raw = read(prestart_protection.__file__)
        need(config.get('prestart_protection_source_sha256') == sha(prestart_raw),
             'explicit_current_prestart_protection_source_hash_required')
    recovery_raw = None
    if config.get('new_writer_incident_recovery') is not None:
        recovery_raw = read(incident_recovery.__file__)
        need(config.get('incident_recovery_policy_sha256') == sha(recovery_raw),
             'explicit_current_incident_recovery_source_hash_required')
    original, receipt = load_templates(config)
    inherited_profile = config['template_receipt']['sha256'] in (
        SUCCESSOR_TEMPLATE_RECEIPT_SHA, H3_RESPONSE_TEMPLATE_RECEIPT_SHA,
        H3_BALANCE_TEMPLATE_RECEIPT_SHA)
    inherited_recovery = config['template_receipt']['sha256'] in (
        FIVE_CASE_TEMPLATE_RECEIPT_SHA, SUCCESSOR_TEMPLATE_RECEIPT_SHA,
        H3_RESPONSE_TEMPLATE_RECEIPT_SHA, H3_BALANCE_TEMPLATE_RECEIPT_SHA)
    artifacts = {name:reference(row)[0].decode() for name,row in config['actual_artifact_refs'].items()}
    config = dict(config, source_manifest=config['actual_artifact_refs']['SOURCE-MANIFEST.json'],
                  build_closure=config['actual_artifact_refs']['BUILD-CLOSURE.json'])
    app = application_build(config, original, artifacts, 'actual_five_normal_build')
    baseline_raw, baseline, caps, old = fresh_baseline(config, receipt, original)
    policy_raw = read(policy.__file__, config['runtime_policy_sha256'])
    _, image_config = reference(config['image_config'])
    need(image_config.get('Labels',{}).get('org.opencontainers.image.revision') == old['source']
         and config['approved_image_config_sha256'] == policy.image_config_sha256(image_config),
         'reviewed_complete_current_image_config_required')
    target_config = copy.deepcopy(image_config)
    target_config['Labels']['org.opencontainers.image.revision'] = app['source']
    dockerfile = policy.render_candidate_dockerfile(runtime_base=config['runtime_base'],
        approved_runtime_base=config['approved_runtime_base'], previous_api_image=old['image'],
        image_config=target_config, approved_config_sha256=policy.image_config_sha256(target_config))
    candidate_image = config.get('candidate_image') if config['phase'] == 'whole' else None
    if config['phase'] == 'whole':
        need(type(candidate_image) is str and policy.IMAGE_PIN.fullmatch(candidate_image)
             and candidate_image not in (old['image'], config['runtime_base'],
                 constants(original['production-r01/production_binding.py'])['OLD_IMAGE']),
             'new_actual_candidate_image_required')
    binding = constants(original['operator-r01/release_binding.py'])
    qb_before = constants(original['qualifier-r05/qualifier_binding.py'])
    plan = decode(original['templates-r09/FOUR-CASE-PLAN-R09.json'])
    mapping = {binding['REMOTE_STAGE']:config['stage'], '/dev/shm/'+Path(binding['REMOTE_STAGE']).name:
               '/dev/shm/'+Path(config['stage']).name, binding['REQUEST']:config['request_id'],
               binding['PRODUCTION_PREFIX']:prefix, binding['SYNTHETIC_PREFIX']:qual_prefix,
               binding['OLD_SOURCE']:old['source'], binding['CANDIDATE_SOURCE']:app['source'],
               binding['OLD_VERSION']:old['version'], binding['CANDIDATE_VERSION']:app['version'],
               binding['OLD_CID']:old['cid'], binding['OLD_ELF_SHA256']:old['elf'],
               binding['CANDIDATE_ELF_SHA256']:app['elf'],
               'yunshu-storage-'+binding['REQUEST'][:8]+':':'yunshu-release-'+config['request_id'][:8]+':',
               'current '+binding['OLD_SOURCE'][:8]:'current '+old['source'][:8],
               binding['REQUEST'][:8]:config['request_id'][:8]}
    mapping.update({row['scope_name']:config['case_scopes'][row['case']] for row in plan['cases']})
    mapping.update({'test_h3_q_'+row['scope_name'][-32:-20]:
                    'test_h3_q_'+config['case_scopes'][row['case']][-32:-20] for row in plan['cases']})
    template_image = constants(original['production-r01/production_binding.py'])['OLD_IMAGE']
    mapping[template_image] = old['image']
    if candidate_image is not None:
        mapping[binding['CANDIDATE_IMAGE']] = candidate_image
    numbers = {binding['OLD_PID']:old['pid'],binding['OLD_BIRTH']:old['birth'],
               qb_before['CANDIDATE_TRACKED_FILES']:app['count']}
    need([row['case'] for row in plan['cases']] == list(CASES) +
         (['queue-incident-new-writer'] if inherited_recovery else []), 'exact_template_case_sequence_required')
    numbers.update({plan['port_base']+i:config['port_base']+i for i in range(4*len(plan['cases']))})
    out = {name:rebind_text(text,mapping,numbers) for name,text in original.items()
           if not name.startswith('artifacts/')}
    out.update({'artifacts/'+name:raw for name,raw in artifacts.items()})
    if app.get('asset_source_closure') is not None:
        path = 'operator-r01/reference_protection.py'
        out[path] = assignments(out[path], {'ASSET_SOURCE_CLOSURE':app['asset_source_closure']})
    path = 'qualifier-r05/harness.py'
    out[path] = reviewed_rewrite(out[path], "host['LogConfig'] = {'Type': 'json-file', 'Config': {}}",
                     "host['LogConfig'] = "+repr(decode(canonical(old['log_config']))))
    path = 'operator-r01/cutover_driver.py'
    out[path] = reviewed_rewrite(out[path], "return {'phase_contract':False,'raw_prestart_Config_HostConfig_equal':False,",
        "return {'phase_contract':False,'raw_prestart_Config_HostConfig_equal':old['Config']==candidate['Config'] and old['HostConfig']==candidate['HostConfig'],")
    out[path] = reviewed_rewrite(out[path], "return {'phase_contract':True,'raw_prestart_Config_HostConfig_equal':False,",
        "return {'phase_contract':True,'raw_prestart_Config_HostConfig_equal':old['Config']==candidate['Config'] and old['HostConfig']==candidate['HostConfig'],")
    if inherited_recovery:
        need(constants(out[path]).get('INCIDENT_RECOVERY_POLICY_SHA256') == sha(recovery_raw),
             'inherited_incident_policy_binding_changed')
    elif recovery_raw is not None:
        out[path] = incident_recovery.render_driver(out[path], recovery_raw.decode(), sha(recovery_raw))
        fault_path = 'qualifier-r05/fault_wrapper.py'
        out[fault_path] = incident_recovery.render_fault_wrapper(out[fault_path])
        render_incident_qualification(out, cases, sha(recovery_raw), config['port_base'])
    path = 'operator-r01/protection.py'
    if not inherited_profile:
        out[path] = render_snapshot_planner_policy(out[path], snapshot_planner_policy)
    if refund_policy is not None:
        refund_raw=read(platform_refund_protection.__file__)
        need(config.get('platform_refund_protection_source_sha256')==sha(refund_raw),
             'explicit_current_platform_refund_protection_source_required')
        if not inherited_profile:
            out[path]=platform_refund_protection.render(out[path])
            out['seeder/main.go']=platform_refund_protection.render_synthetic_seed(out['seeder/main.go'])
        else:
            # The ordinary current old master already creates this schema.
            # Still require a new empty database;
            # never repeat the earlier old63-only additive schema preparation.
            out['seeder/main.go']=reviewed_rewrite(out['seeder/main.go'], '''	// New qualification scope only: old63 cannot create this additive
	// schema. Prepare it before any synthetic funding or cold capture.
	need(!model.DB.Migrator().HasColumn(&model.WalletFundingRequest{}, "PlatformRefundReceiptID"), "synthetic closing column already exists")
	need(!model.DB.Migrator().HasTable(&model.MediaPlatformRefund{}), "synthetic platform refund table already exists")
	need(model.DB.Migrator().AddColumn(&model.WalletFundingRequest{}, "PlatformRefundReceiptID") == nil, "synthetic additive closing column failed")
	need(model.DB.AutoMigrate(&model.MediaPlatformRefund{}) == nil, "synthetic independent refund schema failed")
''', '''	// The ordinary current old master owns schema creation in this new
	// qualification database. Assert it before any synthetic funding.
	need(model.DB.Migrator().HasColumn(&model.WalletFundingRequest{}, "PlatformRefundReceiptID"), "normal closing column missing")
	need(model.DB.Migrator().HasTable(&model.MediaPlatformRefund{}), "normal platform refund schema missing")
	var platformRefunds int64
	need(model.DB.Model(&model.MediaPlatformRefund{}).Count(&platformRefunds).Error == nil && platformRefunds == 0, "database is not fresh for one-shot refund seed")
''')
    render_recovery_allocation(out, recovery_allocation)
    path = 'operator-r01/runtime_io.py'
    out[path] = render_process_disappearance(out[path])
    if prestart_budgets is not None and not inherited_profile:
        prestart_protection.render(out, prestart_budgets, prestart_raw.decode(), sha(prestart_raw))
    if not inherited_profile:
        render_hold_budget(out, hold_budget, prestart_raw.decode() if prestart_raw is not None else '')
    for name in ('CASE-RUNNER-R09.py','EXACT-CASE-TEARDOWN-R09.py'):
        path = 'case-runner-r09/'+name
        out[path] = assignments(out[path], {'SCOPES':dict(config['case_scopes'])})
    path = 'image/PREPARE-IMAGE.py'
    out[path] = assignments(out[path], {'BASE':config['runtime_base'],'TARGET_IMAGE_CONFIG':target_config})
    out[path] = nested_assignment(out[path], 'dockerfile', dockerfile.encode())
    live = baseline['live']
    path = 'operator-r01/release_binding.py'
    out[path] = assignments(out[path], {
        'OLD_CONFIG_SHA256':live['config'],'OLD_HOST_CONFIG_SHA256':live['hostconfig'],
        'LOCK_DEV':live['lock'][0],'LOCK_INODE':live['lock'][1],
        'OLD_NGINX_FULL_SHA256':live['nginxall'],'OLD_NGINX_SNIPPET_SHA256':live['snippet_hash'],
        'CANDIDATE_SOURCE':app['source'],'CANDIDATE_VERSION':app['version'],
        'CANDIDATE_ELF_SHA256':app['elf'],'CANDIDATE_ELF_BYTES':app['bytes'],
        'CANDIDATE_MAIN_SHA':app['main'],'SOURCE_TRACKED_COUNT':app['count'],
        'FRONTEND_COUNT':app['frontend_count'],'CANDIDATE_IMAGE':candidate_image,
        'DEPLOYMENT_SOURCE':config['deployment_source'],'RUNTIME_POLICY_SHA256':sha(policy_raw),
        'RUNTIME_BASE_IMAGE':config['runtime_base'],'FRONTEND_ARTIFACT_SOURCE':app['source']})
    op_hashes = {name:sha(out['operator-r01/'+name].encode()) for name in OPS}
    bundle = sha(canonical(op_hashes))
    qb = {'OPERATOR_BUNDLE':bundle,'OPERATOR_RUNTIME_IO_SHA256':op_hashes['runtime_io.py'],
          'OPERATOR_REFERENCE_PROTECTION_SHA256':op_hashes['reference_protection.py'],
          'AUTH_SHA256':sha(canonical(constants(out['operator-r01/auth_capture.py'])['AUTH_SOURCE_CLOSURE'])),
          'ASSET_SHA256':sha(canonical(constants(out['operator-r01/reference_protection.py'])['ASSET_SOURCE_CLOSURE'])),
          'STUB_SHA256':sha(out['qualifier-r05/supplier_stub.py'].encode()),
          'PRODUCTION_RESOURCE_EVIDENCE_SHA256':sha(canonical(caps)+b'\n'),
          'CANDIDATE_SOURCE':app['source'],'CANDIDATE_VERSION':app['version'],
          'CANDIDATE_ELF_SHA256':app['elf'],'CANDIDATE_ELF_BYTES':app['bytes'],
          'CANDIDATE_MAIN_SOURCE_SHA256':app['main'],'CANDIDATE_TRACKED_FILES':app['count'],
          'CANDIDATE_SOURCE_MANIFEST_SHA256':config['source_manifest']['sha256'],
          'CANDIDATE_BUILD_CLOSURE_SHA256':config['build_closure']['sha256'],
          'CANDIDATE_IMAGE':candidate_image,'TEMPLATE_UNARMED':config['phase']!='whole',
          'PG_IMAGE':baseline['services']['pg']['image'],'REDIS_IMAGE':baseline['services']['redis']['image'],
          'PG_RESOURCE_LIMITS':caps[baseline['services']['pg']['name'].lstrip('/')]['limits'],
          'NGINX_ELF_SHA256':caps['ngHash']}
    if config['phase'] == 'whole':
        seeder = config.get('seeder',{})
        need(HEX64.fullmatch(seeder.get('sha256','')) and type(seeder.get('bytes')) is int
             and 0 < seeder['bytes'] <= 256<<20
             and seeder.get('source_sha256') == sha(out['seeder/main.go'].encode()),
             'new_namespace_seeder_source_and_binary_required')
        qb.update(SEEDER_SHA256=seeder['sha256'],SEEDER_BYTES=seeder['bytes'])
    else:
        qb.update(SEEDER_SHA256=None,SEEDER_BYTES=None)
    qtext = assignments(out['qualifier-r05/qualifier_binding.py'], qb)
    qtext = once(qtext, 'SEEDER_BYTES != '+repr(qb_before['SEEDER_BYTES']),
                 'SEEDER_BYTES != '+repr(qb['SEEDER_BYTES']))
    out['qualifier-r05/qualifier_binding.py'] = qtext
    pb = {'TEMPLATE_UNARMED':False,'OLD_IMAGE':old['image'],'OPERATOR_BUNDLE_SHA256':bundle,
          'IMAGE_PREPARE_SHA256':sha(out['image/PREPARE-IMAGE.py'].encode()),
          'EXPECTED_CANDIDATE_SOURCE':app['source'],'EXPECTED_CANDIDATE_VERSION':app['version'],
          'EXPECTED_CANDIDATE_ELF_SHA256':app['elf'],'EXPECTED_CANDIDATE_ELF_BYTES':app['bytes'],
          'EXPECTED_SOURCE_TRACKED_COUNT':app['count'],'EXPECTED_FRONTEND_COUNT':app['frontend_count'],
          'EXPECTED_SOURCE_MANIFEST_SHA256':config['source_manifest']['sha256'],
          'EXPECTED_BUILD_CLOSURE_SHA256':config['build_closure']['sha256'],
          'REMOTE_GUARD_SHA256':sha(out['image/remote_guard.py'].encode()),
          'BASELINE_SHA256':sha(baseline_raw.encode())}
    for key,name in [('EXPECTED_FRONTEND_MANIFEST_SHA256','FRONTEND-MANIFEST.json'),
                     ('EXPECTED_FRONTEND_PHYSICAL_IDENTITY_SHA256','FRONTEND-PHYSICAL-IDENTITY.json'),
                     ('EXPECTED_OLD_FRONTEND_MANIFEST_SHA256','FRONTEND-BASELINE.json')]:
        pb[key] = sha(artifacts[name].encode())
    for key,name in [('CREATEONLY_SHA256','CREATE-ONLY.py'),('PRODUCER_SHA256','PRODUCER.py'),
                     ('SUPERVISOR_SHA256','SUPERVISOR.py'),('LAUNCHER_SHA256','LAUNCH.py')]:
        pb[key] = sha(out['production-r01/'+name].encode())
    out['production-r01/production_binding.py'] = assignments(out['production-r01/production_binding.py'],pb)
    out['baseline.json'] = baseline_raw
    out['service-caps.json'] = canonical(caps).decode()+'\n'
    out['binding.json'] = canonical(dict(files=op_hashes,bundle=bundle,stage=config['stage'],
                                       paid=0,scope='fresh_release_source_only')).decode()+'\n'
    if hold_budget is not None:
        frozen = decode(out['binding.json'])
        frozen.update(hold_budget_policy=hold_budget,hold_limit_ms=13000,
                      declared_client_budget_ms=14000,client_budget_is_declaration=True)
        out['binding.json'] = canonical(frozen).decode()+'\n'
    spec = decode(out['spec.json'])
    spec.update(candidate_image=candidate_image,candidate_source=app['source'],candidate_version=app['version'],
                oldsource=old['source'],oldcid=old['cid'],oldpid=old['pid'],oldbirth=old['birth'],
                oldelf=old['elf'],version=old['version'],sourcePending=False)
    out['spec.json'] = canonical(spec).decode()+'\n'
    plan = decode(out['templates-r09/FOUR-CASE-PLAN-R09.json'])
    if recovery_raw is not None and not inherited_recovery:
        fifth = dict(plan['cases'][-1])
        fifth.update(case=cases[-1], acceptance='Real post-warm health-GET queue overflow; original FAILED retained; one current-new-writer resume only; not smooth release PASS')
        plan['cases'].append(fifth)
    for i,row in enumerate(plan['cases']):
        scope = config['case_scopes'][row['case']]
        row.update(scope_name=scope,root='/root/'+scope,new_database_name='test_h3_q_'+scope[-32:-20])
        for offset,key in enumerate(('api_port','supplier_port','front_port','bridge_port')):
            row[key] = config['port_base']+4*i+offset
        need(all(row.get(k) is None for k in ('nonce','expiry','accounts'))
             and row.get('new_scope_and_database_created') is False, 'unarmed_case_plan_required')
    plan['port_base'] = config['port_base']
    out['templates-r09/FOUR-CASE-PLAN-R09.json'] = canonical(plan).decode()+'\n'
    for name,text in out.items():
        if name.startswith('artifacts/'):
            need(text == artifacts[name.split('/',1)[1]], 'normal_artifact_bytes_changed')
        else:
            need(binding['REQUEST'] not in text and binding['REMOTE_STAGE'] not in text,
                 'old_executable_scope_retained:'+name)
            need(all(scope not in text for scope in
                     (row['scope_name'] for row in decode(original['templates-r09/FOUR-CASE-PLAN-R09.json'])['cases'])),
                 'old_synthetic_scope_retained:'+name)
        if name.endswith('.py'):
            compile(text,name,'exec')
        elif name.endswith('.json'):
            decode(text)
    closure_names = (['operator-r01/'+n for n in OPS]+['qualifier-r05/'+n for n in QUAL]
                     +['case-runner-r09/'+n for n in RUN if n!='case_chain.py']
                     +['templates-r09/FOUR-CASE-PLAN-R09.json'])
    report = dict(schema=1,request_id=config['request_id'],status='SOURCE_ONLY_NOT_RUNTIME_QUALIFIED',
        phase=config['phase'],stage=config['stage'],app_source=app['source'],deployment_source=config['deployment_source'],
        source_factory_sha256=sha(read(__file__)),runtime_policy_sha256=sha(policy_raw),
        new_writer_incident_recovery=config.get('new_writer_incident_recovery'),
        incident_recovery_policy_sha256=sha(recovery_raw) if recovery_raw is not None else None,
        planned_qualification_cases=list(cases),
        runtime_base=config['runtime_base'],approved_old_image_config_sha256=policy.image_config_sha256(image_config),
        target_image_config_sha256=policy.image_config_sha256(target_config),
        rendered_candidate_dockerfile_sha256=sha(dockerfile.encode()),candidate_image=candidate_image,
        template_receipt=config['template_receipt'],template_application_parent=receipt['app_source'],
        current_baseline_ref=config['baseline'],current_service_caps_ref=config['service_caps'],
        current_image_config_ref=config['image_config'],current_runtime_identity=old,
        artifact_mode='actual_five_normal_build',frontend_artifact_source=app['source'],
        app_artifact_refs=config['actual_artifact_refs'],
        new_app_build_artifacts={n:sha(out['artifacts/'+n].encode()) for n in ARTIFACTS[:2]},
        selected_frontend_artifact_hashes={n:sha(artifacts[n].encode()) for n in FRONTEND_ARTIFACTS},
        app_changed_files=app['changed_files'],operator_bundle_sha256=bundle,
        qualification_source_closure={n:sha(out[n].encode()) for n in closure_names},
        sources={n:sha(v.encode()) for n,v in out.items()},execution=0,approvals=0,operation_nonces=0,
        database_creations=0,network=0,production_changes=0)
    if snapshot_planner_policy is not None:
        report.update(snapshot_planner_policy=snapshot_planner_policy,
            snapshot_planner_policy_runtime_qualified=False,
            snapshot_planner_policy_scope='transaction-local JIT only; full snapshot and timing limits unchanged; prior failure cause not proven')
    if hold_budget is not None:
        report.update(hold_budget_policy=hold_budget,hold_limit_ms=13000,
            declared_client_budget_ms=14000,client_budget_is_declaration=True,
            hold_budget_runtime_qualified=False,
            hold_budget_scope='Explicit opt-in 13s hold/14s client declaration; recovery7500/resume750/transport250/forward6500/noncapture750 unchanged; fresh five-case qualification required; no zero-impact claim')
    if recovery_allocation is not None:
        report.update(recovery_allocation_policy=recovery_allocation,
            recovery_allocation_runtime_qualified=False,
            recovery_allocation_scope='8000ms reserve/maximum inside unchanged 11000ms hold, 12000ms client, 750ms resume margin, 6500ms forwarding; fresh qualification required')
    if prestart_budgets is not None:
        report.update(prestart_protection_policy=prestart_protection.POLICY,
            prestart_protection_source_sha256=sha(prestart_raw),
            prestart_protection_budgets=prestart_budgets,
            prestart_protection_runtime_qualified=False,
            prestart_protection_scope='Full original auth/ledger in one RO/RR query; same ordinary cutoff; separate bounded definite-prestart FAILED recovery only, never a longer successful release')
    if config.get('frontend_build_policy') is not None:
        report.update(frontend_build_policy=FRONTEND_BUILD_POLICY,
            frontend_build_scope='Current tracked web sources and normal successful compiler log; exact physical output before and after Go build; no old frontend substitution')
    if refund_policy is not None:
        report.update(platform_refund_protection_policy=refund_policy,
            platform_refund_protection_source_sha256=sha(refund_raw),
            platform_refund_protection_runtime_qualified=False,
            platform_refund_protection_scope='Original full auth/task/financial proofs plus whole independent refund rows, closing funding marker and full three-relation schema; no refund executed by release')
    return out, report


def emit(directory, out, report):
    target = Path(directory).absolute()
    need(target.parent == target.parent.resolve(strict=True) and not os.path.lexists(target),
         'new_direct_output_directory_required')
    target.mkdir(mode=0o700)
    for name,text in {**out,'SOURCE-GENERATION-RECEIPT.json':json.dumps(report,indent=2)+'\n'}.items():
        path = target/name
        path.parent.mkdir(mode=0o700,parents=True,exist_ok=True)
        fd = os.open(path,os.O_WRONLY|os.O_CREAT|os.O_EXCL|os.O_NOFOLLOW,0o600)
        with os.fdopen(fd,'w') as stream:
            stream.write(text)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--input');parser.add_argument('--check-only',action='store_true')
    parser.add_argument('--emit',action='store_true');parser.add_argument('--output')
    args = parser.parse_args()
    if not args.input:
        need(not(args.check_only or args.emit or args.output),'explicit_input_required')
        print(json.dumps({'status':'INERT_NO_INPUT_NO_ACTION'}));return
    need(args.check_only != args.emit and bool(args.output)==args.emit,'choose_check_or_new_output')
    out,report = prepare(decode(read(args.input)))
    if args.emit:
        emit(args.output,out,report)
    print(json.dumps(report,indent=2))


if __name__ == '__main__':
    main()
