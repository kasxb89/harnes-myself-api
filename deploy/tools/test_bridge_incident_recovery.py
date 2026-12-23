"""Synthetic decisions only: no operator, network, process or database access."""
import copy
import unittest

import bridge_incident_recovery as recovery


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
