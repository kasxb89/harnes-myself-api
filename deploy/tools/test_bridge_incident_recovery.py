"""Synthetic decisions only: no operator, network, process or database access."""
import copy
import ast
import hashlib
import json
from pathlib import PurePosixPath
import textwrap
import types
import unittest

import bridge_incident_recovery as recovery


class GeneratedAdapterPureTests(unittest.TestCase):
    """Execute only the extracted adapter with fake functions; no OS or I/O."""
    def setUp(self):
        self.state=dict(mode='committed_hold',epoch=3,deadline_unix_nano=20000,
            alarm='',rejected=3,upstream_errors=0,prepare_aborts=0,commit_alarms=0)
        self.old=dict(Id='8'*64,State=dict(Running=False,Pid=0,ExitCode=0))
        self.actual=dict(Id='1'*64,Image='sha256:'+'2'*64,Config={'Labels':{'source':'a'*40}},
            HostConfig={'LogConfig':{}},Mounts=[],RestartCount=0,
            State=dict(Running=True,Pid=4242,StartedAt='2026-12-24T10:00:00Z'))
        self.failed=dict(error_code='bridge_incident_or_mode',inflight=None,candidate_may_write=True,
            old_exited=True,resumed=False,observations={'bridge':copy.deepcopy(self.state)})
        self.writes={};self.events=[];self.mutations=[];self.calls=[]
        self.hashes={'FAILED.json':'c'*64,'preopen-warm-auth.PRIVATE.json':'d'*64,
                     'preopen-warm-task-finance.PRIVATE.json':'e'*64}
        def need(ok,label):
            if not ok:raise ValueError(label)
        def digest(value):
            return hashlib.sha256(json.dumps(value,sort_keys=True,separators=(',',':')).encode()).hexdigest()
        self.globals=dict(need=need,time=types.SimpleNamespace(monotonic=lambda:100,time_ns=lambda:10000),
            incident_lock_held=lambda identity:True,decode=json.loads,
            private_read=lambda path:json.dumps(self.failed).encode(),
            sha_file=lambda path:self.hashes[PurePosixPath(path).name],signature=copy.deepcopy,
            digest=digest,mounts_signature=lambda value:[],proc_identity=lambda pid:dict(pid=pid,birth=123456789),
            get_url=lambda *a:(200,json.dumps({'data':{'version':'1224.1-local'}}).encode()),
            FIXED_BRIDGE='b'*64,REQUEST='synthetic-request',
            INCIDENT_RECOVERY_POLICY_SHA256='f'*64,
            _incident_plan_new_writer_resume=recovery.plan_new_writer_resume,
            durable=lambda path,value:self.writes.setdefault(str(path),copy.deepcopy(value)))
        tree=ast.parse(textwrap.dedent(recovery._RECOVERY_METHOD))
        exec(compile(tree,'<pure-adapter-only>','exec'),self.globals)
        self.method=self.globals['recover_verified_new_writer_incident']
        journal=types.SimpleNamespace(path=PurePosixPath('/pure/journal'),
            snapshot=lambda label,value:self.writes.setdefault(label,copy.deepcopy(value)),
            event=lambda label,value:self.events.append((label,copy.deepcopy(value))))
        self.driver=types.SimpleNamespace(old_exited=True,candidate_may_write=True,resumed=False,inflight=None,
            incident_resume_attempted=False,incident_lock_identity=('fake',1,2),
            incident_warm_verified=dict(candidate=copy.deepcopy(self.actual),auth_sha256='d'*64,
                finance_sha256='e'*64,at=99.9),j=journal,remaining=lambda:self.calls.append('remaining'),
            state=lambda:copy.deepcopy(self.state),commit_epoch=3,deadline=20000,
            c=dict(runtime=dict(old={'id':'8'*64},candidate=dict(id='1'*64,source='a'*40,
                elf_sha256='3'*64,version='1224.1-local')),bridge={'backend':'127.0.0.1:1'},public_base='http://localhost'),
            docker=types.SimpleNamespace(inspect=lambda key:copy.deepcopy(self.old if key=='8'*64 else self.actual)),
            assert_bindings=lambda actual,*_:actual,one_writer=lambda _:self.calls.append('sole-writer'),
            protected=lambda:self.calls.append('protected'),timeout=lambda:.5,bridge_identity={'pid':999,'birth':123},
            reconciling=True,hold_start=99,nginx_master=None,nginx_switch=lambda _:self.calls.append('nginx-restore'),
            receipts=lambda *a:{'original':'receipt'},before_receipts={'original':'receipt'},
            close_idle_bridge=lambda workers,recovery_incidents:self.calls.append(('drain',recovery_incidents)))
        def mutate(label,method,path,payload,call,accepted):
            self.mutations.append((label,method,path,copy.deepcopy(payload)))
            self.driver.inflight=label
            if getattr(self,'unknown',False):raise TimeoutError('original ACK unknown')
            self.driver.inflight=None
            return dict(mode='forwarding',epoch=4,deadline_unix_nano=0,alarm='')
        self.driver.mutate=mutate
        self.driver.bridge_raw=lambda *a:None

    def test_real_adapter_proposes_once_and_keeps_failed_and_incidents_immutable(self):
        before=copy.deepcopy(self.failed)
        self.method(self.driver)
        self.assertEqual(self.failed,before)
        self.assertEqual(self.mutations,[('recover-resume-current-new','POST','/resume',
            {'expected_epoch':3,'expected_version':'1224.1-local'})])
        final=self.writes['/pure/journal/NEW-WRITER-RECOVERY-RESULT.json']
        self.assertEqual(final['status'],'FAILED_RECOVERY_ONLY')
        self.assertFalse(final['smooth_release_pass'])
        self.assertFalse(final['old_restart_performed'])
        self.assertFalse(final['database_restore_performed'])
        self.assertTrue(self.driver.resumed)
        self.assertIn(('drain',dict(rejected=3,upstream_errors=0,prepare_aborts=0,commit_alarms=0)),self.calls)
        with self.assertRaisesRegex(ValueError,'new_writer_recovery_mutation_state_refused'):
            self.method(self.driver)
        self.assertEqual(len(self.mutations),1)

    def test_unknown_original_resume_is_never_sent_twice(self):
        self.unknown=True
        with self.assertRaises(TimeoutError):self.method(self.driver)
        self.assertTrue(self.driver.incident_resume_attempted)
        self.assertEqual(self.driver.inflight,'recover-resume-current-new')
        with self.assertRaisesRegex(ValueError,'new_writer_recovery_mutation_state_refused'):
            self.method(self.driver)
        self.assertEqual(len(self.mutations),1)
        self.assertNotIn('/pure/journal/NEW-WRITER-RECOVERY-RESULT.json',self.writes)

    def test_missing_lock_expired_deadline_changed_writer_or_evidence_never_mutates(self):
        cases=('lock','expired','writer','evidence','stale','inflight')
        for case in cases:
            with self.subTest(case=case):
                self.setUp()
                if case=='lock':self.globals['incident_lock_held']=lambda _:False
                if case=='expired':self.state['deadline_unix_nano']=9999
                if case=='writer':self.actual['State']['Pid']=5555
                if case=='evidence':self.hashes['preopen-warm-auth.PRIVATE.json']='0'*64
                if case=='stale':self.driver.incident_warm_verified['at']=97
                if case=='inflight':self.driver.inflight='unconfirmed-old-mutation'
                with self.assertRaises(ValueError):self.method(self.driver)
                self.assertEqual(self.mutations,[])

    def test_renderer_rejects_missing_pin_unknown_or_already_injected_source(self):
        with self.assertRaises(ValueError):recovery.render_driver('class Driver:pass','', 'd'*64)
        with self.assertRaises(ValueError):recovery.render_driver('class Driver:pass','', '0'*64)


class BridgeIncidentRecoveryTests(unittest.TestCase):
    def setUp(self):
        candidate = dict(id='1'*64, source='a'*40, image='sha256:'+'2'*64,
            elf_sha256='3'*64, version='1223.1-test-new', config_sha256='4'*64,
            host_config_sha256='5'*64, mounts_sha256='6'*64,
            pid=4242, birth=123456789, started_at='2026-12-23T10:00:00Z')
        self.binding = dict(request_id='synthetic-request', operation_sha256='7'*64,
            old_id='8'*64, candidate=candidate,
            bridge=dict(identity_sha256='9'*64, elf_sha256='b'*64, mode='committed_hold', epoch=3,
                        deadline_unix_nano=1234567890000000000, alarm='', rejected=3,
                        upstream_errors=0, prepare_aborts=0, commit_alarms=0))
        self.observation = dict(request_id='synthetic-request', operation_sha256='7'*64,
            deployment_lock_held=True, fresh_adjacent_observation=True,
            new_writer=dict(candidate, running=True, restart_count=0),
            old_writer=dict(id='8'*64, running=False, pid=0, exit_code=0),
            same_database_writer_scan_complete=True, same_database_writer_ids=['1'*64],
            mutation_status='all_confirmed', inflight=None, resume_status='not_attempted',
            original_failed=dict(sha256='c'*64, error_code='bridge_incident_or_mode',
                operation_sha256='7'*64, candidate_may_write=True, old_exited=True,
                resumed=False, inflight=None,
                bridge={k:v for k,v in self.binding['bridge'].items()
                        if k not in ('identity_sha256','elf_sha256')}),
            protected_services_unchanged=True, warm_receipts_match=True,
            ready=dict(status_code=200, version='1223.1-test-new'),
            protection=dict(operation_sha256='7'*64, candidate_id='1'*64, candidate_source='a'*40,
                auth_status='PASS', task_finance_status='PASS', auth_receipt_sha256='d'*64,
                task_finance_receipt_sha256='e'*64),
            bridge=copy.deepcopy(self.binding['bridge']))

    def set_current_bridge(self, **changes):
        self.binding['bridge'].update(changes)
        self.observation['bridge'] = copy.deepcopy(self.binding['bridge'])

    def test_queue_incident_after_ready_new_writer_can_only_propose_recovery_resume(self):
        before = copy.deepcopy((self.binding, self.observation))
        plan = recovery.plan_new_writer_resume(self.binding, self.observation)
        self.assertEqual(plan['action'], 'resume_current_new_writer_once')
        self.assertEqual(plan['resume_payload'], dict(expected_epoch=3, expected_version='1223.1-test-new'))
        self.assertEqual(plan['expected_forwarding_epoch'], 4)
        self.assertEqual(plan['original_incidents']['rejected'], 3)
        self.assertEqual(plan['observed_incidents'], dict(rejected=3, upstream_errors=0, prepare_aborts=0, commit_alarms=0))
        self.assertEqual(plan['observed_alarm'], self.observation['bridge']['alarm'])
        self.assertEqual(plan['original_failed_sha256'], 'c'*64)
        self.assertEqual(plan['release_outcome'], 'FAILED_RECOVERY_ONLY')
        self.assertEqual(plan['recovery_status'], 'PROPOSED_NOT_EXECUTED')
        for key in ('smooth_qualification_pass','old_writer_start_allowed','database_restore_allowed',
                    'business_request_replay_allowed','unknown_mutation_retry_allowed'):
            self.assertIs(plan[key], False)
        self.assertIs(plan['plan_only'], True)
        self.assertIs(plan['natural_drain_only'], True)
        self.assertEqual((self.binding, self.observation), before)
        plan['writer']['source'] = 'f'*40
        self.assertEqual(self.binding['candidate']['source'], 'a'*40)

    def test_recovery_does_not_need_incident_counters_to_be_zero(self):
        self.observation['bridge']['alarm'] = ''
        plan = recovery.plan_new_writer_resume(self.binding, self.observation)
        self.assertEqual(plan['observed_incidents']['rejected'], 3)
        self.assertFalse(plan['smooth_qualification_pass'])

    def test_exact_deadline_expiry_uses_current_epoch_and_retains_original_failed_state(self):
        self.set_current_bridge(epoch=4, deadline_unix_nano=0,
            alarm='commit_deadline_exceeded_operator_required', commit_alarms=1)
        plan = recovery.plan_new_writer_resume(self.binding, self.observation)
        self.assertEqual(plan['resume_payload'], dict(expected_epoch=4, expected_version='1223.1-test-new'))
        self.assertEqual(plan['expected_forwarding_epoch'], 5)
        self.assertEqual(plan['original_bridge_state']['epoch'], 3)
        self.assertEqual(plan['original_deadline_unix_nano'], 1234567890000000000)
        self.assertEqual(plan['observed_bridge_state']['deadline_unix_nano'], 0)
        self.assertEqual(plan['observed_alarm'], 'commit_deadline_exceeded_operator_required')
        self.assertEqual(plan['original_incidents']['commit_alarms'], 0)
        self.assertEqual(plan['observed_incidents']['commit_alarms'], 1)
        self.assertFalse(plan['smooth_qualification_pass'])

    def test_already_expired_failed_state_only_accepts_the_unchanged_current_epoch(self):
        self.set_current_bridge(epoch=4, deadline_unix_nano=0,
            alarm='commit_deadline_exceeded_operator_required', commit_alarms=1)
        self.observation['original_failed']['bridge'] = {
            k:v for k,v in self.binding['bridge'].items() if k not in ('identity_sha256','elf_sha256')}
        plan = recovery.plan_new_writer_resume(self.binding, self.observation)
        self.assertEqual(plan['resume_payload']['expected_epoch'], 4)
        self.assertEqual(plan['original_bridge_state']['epoch'], 4)
        self.assertEqual(plan['original_deadline_unix_nano'], 0)
        self.assertEqual(plan['original_incidents'], plan['observed_incidents'])
        self.assertFalse(plan['smooth_qualification_pass'])

    def test_unknown_alarm_or_unproved_expiry_transition_is_refused(self):
        expiry = dict(epoch=4, deadline_unix_nano=0,
                      alarm='commit_deadline_exceeded_operator_required', commit_alarms=1)
        transitions = [
            ({}, {'alarm':'unclassified_alarm'}),
            ({}, {'alarm':'commit_deadline_exceeded_operator_required'}),
            ({}, dict(expiry, epoch=3)),
            ({}, dict(expiry, epoch=5)),
            ({}, dict(expiry, deadline_unix_nano=1234567890000000000)),
            ({}, dict(expiry, commit_alarms=0)),
            ({}, dict(expiry, commit_alarms=2)),
            ({}, {'epoch':4}),
            ({}, {'deadline_unix_nano':0}),
            ({}, {'upstream_errors':1}),
            ({}, {'prepare_aborts':1}),
            ({'alarm':'unclassified_original_alarm'}, {}),
            ({'deadline_unix_nano':0}, {}),
            (expiry, dict(expiry, epoch=5, commit_alarms=2)),
        ]
        for original_changes,current_changes in transitions:
            with self.subTest(original=original_changes, current=current_changes):
                binding = copy.deepcopy(self.binding)
                observation = copy.deepcopy(self.observation)
                observation['original_failed']['bridge'].update(original_changes)
                binding['bridge'].update(current_changes)
                observation['bridge'] = copy.deepcopy(binding['bridge'])
                with self.assertRaises(recovery.RecoveryRefused):
                    recovery.plan_new_writer_resume(binding, observation)

    def test_unknown_writer_data_mutation_epoch_or_repeated_resume_is_refused(self):
        changes = [
            ('operation_sha256', '0'*64),
            ('deployment_lock_held', False),
            ('fresh_adjacent_observation', False),
            ('new_writer.source', 'f'*40),
            ('new_writer.elf_sha256', 'f'*64),
            ('new_writer.config_sha256', 'f'*64),
            ('new_writer.host_config_sha256', 'f'*64),
            ('new_writer.mounts_sha256', 'f'*64),
            ('new_writer.pid', 999),
            ('new_writer.pid', 4242.0),
            ('new_writer.birth', 999),
            ('new_writer.running', False),
            ('new_writer.restart_count', 1),
            ('old_writer.running', True),
            ('old_writer.exit_code', 137),
            ('same_database_writer_scan_complete', False),
            ('same_database_writer_ids', ['1'*64, 'f'*64]),
            ('mutation_status', 'unknown'),
            ('inflight', 'candidate-start'),
            ('resume_status', 'unknown'),
            ('resume_status', 'confirmed'),
            ('original_failed.inflight', 'bridge-resume'),
            ('original_failed.candidate_may_write', False),
            ('original_failed.sha256', None),
            ('protected_services_unchanged', False),
            ('warm_receipts_match', False),
            ('ready.status_code', 503),
            ('ready.version', 'old-version'),
            ('protection.auth_status', 'FAIL'),
            ('protection.task_finance_status', 'UNKNOWN'),
            ('protection.candidate_source', 'f'*40),
            ('protection.operation_sha256', 'f'*64),
            ('bridge.identity_sha256', 'f'*64),
            ('bridge.epoch', 5),
            ('bridge.deadline_unix_nano', 999),
            ('bridge.mode', 'forwarding'),
            ('bridge.rejected', 2),
            ('bridge.rejected', True),
        ]
        for name,value in changes:
            with self.subTest(name=name, value=value):
                observation = copy.deepcopy(self.observation)
                path = name.split('.')
                target = observation
                for part in path[:-1]:
                    target = target[part]
                target[path[-1]] = value
                with self.assertRaises(recovery.RecoveryRefused):
                    recovery.plan_new_writer_resume(self.binding, observation)

    def test_unknown_placeholder_binding_cannot_authorize_a_recovery_plan(self):
        for key,value in [('source','0'*40), ('elf_sha256','0'*64), ('image','sha256:'+'0'*64)]:
            with self.subTest(key=key):
                binding = copy.deepcopy(self.binding)
                binding['candidate'][key] = value
                with self.assertRaises(recovery.RecoveryRefused):
                    recovery.plan_new_writer_resume(binding, self.observation)

    def test_prestart_or_no_recorded_incident_cannot_use_poststart_recovery(self):
        self.observation['original_failed']['old_exited'] = False
        with self.assertRaises(recovery.RecoveryRefused):
            recovery.plan_new_writer_resume(self.binding, self.observation)
        self.observation['original_failed']['old_exited'] = True
        self.observation['original_failed']['bridge']['rejected'] = 0
        self.set_current_bridge(alarm='', rejected=0, commit_alarms=0)
        with self.assertRaises(recovery.RecoveryRefused):
            recovery.plan_new_writer_resume(self.binding, self.observation)


if __name__ == '__main__':
    unittest.main()
