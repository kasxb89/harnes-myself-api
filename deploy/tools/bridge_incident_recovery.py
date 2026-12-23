"""Pure recovery advice after a proved post-start bridge incident.

This module performs no I/O and grants no execution authority. A host must hold
the deployment lock, supply fresh independently verified facts, and persist a
new once-only Root control before any resume. Unknown outcomes are reconciled,
never retried. Historical incidents and the original FAILED remain failures.
It is not integrated with the current frozen operator, cannot automatically
execute a resume, and cannot qualify the current incident as a smooth release.
"""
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
        'authority':'new_Root_control_and_durable_once_fence_required',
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
