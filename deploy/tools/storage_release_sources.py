"""Pure, pinned source factory for the storage-policy release.

No historical generator or generated operator is imported.  The 39 frozen
files are read as text, patched exactly once, and compiled without execution.
The unchanged f56 application build and its artifacts retain their provenance;
the deployment/policy commit is a separate binding.  Default CLI is inert.
"""
import argparse
import ast
import copy
import hashlib
import inspect
import json
import os
from pathlib import Path, PurePosixPath
import re
import stat
import sys

import runtime_storage_policy as policy


REQUEST = 'eedcd4dd-1157-4627-8c11-810e3110996b'
OLD_REQUEST = '205960a9-08da-4617-8e62-258626574793'
OLD_STAGE = '/root/harnes-audio30-rollout-205960a9-b3552a9c1a6943c09adfcb5d04ab0a19'
PREFIX = 'harnes-storage-rollout-eedcd4dd-'
QUAL_PREFIX = 'harnes-storage-qual-eedcd4dd-'
APP_SOURCE = 'f56a94311e7089dcd1b5429e7762a7426ff4ab12'
APP_ELF = 'e69fb2fd06ef19a8303315a8d9b8268bbea6c0e0ba7f2cbecb65ef50c38f96fa'
APP_ELF_BYTES = 174461090
OLD_SOURCE = 'b130feb8b6de9ce976a7cd3b6bb1903c635b0492'
OLD_IMAGE = 'sha256:4af02b895f896c3e8fbb6a203322c1f04e4f150f3af3bbe53cb609d6d4c4f37b'
OLD_CANDIDATE_IMAGE = 'sha256:c6aa9dd58ecd35bac0ccd37ad5e644e9e2f35277def7bff724d19a6d2402865b'
TEMPLATE_RECEIPT_SHA = '6df3705c46c7d07bb0281741397db3bdf8fa9f0a7466e8b0ddfbafadf0fb3005'
CASES = ('positive', 'prestart-recovery', 'poststart-no-old', 'commit-ack-loss')
OPS = ('cutover_driver.py', 'runtime_io.py', 'protection.py', 'auth_capture.py',
       'auth_session_evidence.py', 'prepare_cas.py', 'shutdown_tail.py',
       'reference_protection.py', 'release_binding.py')
QUAL = ('close_only.py', 'fault_wrapper.py', 'harness.py', 'qualifier_binding.py', 'supplier_stub.py')
RUN = ('CASE-RUNNER-R09.py', 'run_native_case_r09.py', 'EXACT-CASE-TEARDOWN-R09.py',
       'TEARDOWN-GRAMMAR-R09.json', 'case_chain.py')
ARTIFACTS = ('SOURCE-MANIFEST.json', 'BUILD-CLOSURE.json', 'FRONTEND-MANIFEST.json',
             'FRONTEND-BASELINE.json', 'FRONTEND-PHYSICAL-IDENTITY.json')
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


def policy_functions():
    # Verbatim canonical function bodies; runtime_io already owns the complete
    # executed-byte source closure, so no hidden tenth operator module exists.
    return '\n\n'.join(inspect.getsource(fn).rstrip() for fn in
                       (policy.bounded_api_host_config, policy.validate_api_host_config_transition)) + '\n'


def patch_log_policy(out):
    name = 'operator-r01/runtime_io.py'
    out[name] = once(out[name], 'import hashlib,', 'import copy, hashlib,') + '\n' + policy_functions()
    name = 'operator-r01/cutover_driver.py'
    text = once(out[name], '                        proc_identity, same_proc, sha_file, signature)',
                '                        proc_identity, same_proc, sha_file, signature, bounded_api_host_config,\n'
                '                        validate_api_host_config_transition)')
    text = once(text, "    phase=c['runtime']['candidate'].get('startup_phase')\n    if phase is None:",
                "    phase=c['runtime']['candidate'].get('startup_phase')\n"
                "    bounded_host=bounded_api_host_config(old['HostConfig'])\n    if phase is None:")
    text = once(text, "before==after and old['HostConfig']==candidate['HostConfig']",
                "before==after and bounded_host==candidate['HostConfig']")
    text = once(text, "return {'phase_contract':False,'raw_prestart_Config_HostConfig_equal':True}",
                "return {'phase_contract':False,'raw_prestart_Config_HostConfig_equal':False,"
                "'exact_bounded_log_policy':True}")
    text = once(text, "digest(old['HostConfig'])==phase['expected_warm_host_config_sha256']",
                "digest(bounded_host)==phase['expected_warm_host_config_sha256']")
    text = once(text, "created_host=copy.deepcopy(old['HostConfig']); created_host['OomKillDisable']=False",
                "created_host=copy.deepcopy(bounded_host); created_host['OomKillDisable']=False")
    text = once(text, "'expected_warm_HostConfig_sha256':digest(old['HostConfig']),",
                "'expected_warm_HostConfig_sha256':digest(bounded_host),")
    out[name] = text
    name = 'production-r01/CREATE-ONLY.py'
    text = once(out[name], 'def clone(old,image):', 'def clone(old,image,ops):')
    text = once(text, 'payload=clone(old,image);warm=', 'payload=clone(old,image,ops);warm=')
    text = once(text, "p['HostConfig']=copy.deepcopy(h)", "p['HostConfig']=ops.bounded_api_host_config(h)")
    text = once(text, "'expected_warm_host_config_sha256':HOST,'witness':c['phase_witness']",
                "'expected_warm_host_config_sha256':digest(ops.bounded_api_host_config(old['HostConfig'])),'witness':c['phase_witness']")
    out[name] = text
    name = 'qualifier-r05/harness.py'
    text = once(out[name], "        if purpose == 'pg':\n            host.update(self.pg_resource_policy())",
                "        if purpose == 'api-old':\n"
                "            host['LogConfig'] = {'Type': 'json-file', 'Config': {}}\n"
                "        if purpose == 'pg':\n            host.update(self.pg_resource_policy())")
    text = once(text, "config['HostConfig'] = copy.deepcopy(old['HostConfig'])",
                "config['HostConfig'] = self.phase_operator().bounded_api_host_config(old['HostConfig'])")
    text = once(text, "operator.digest(old_current['HostConfig'])",
                "operator.digest(operator.bounded_api_host_config(old_current['HostConfig']))")
    text = once(text, "old['host_config_sha256'] == candidate['startup_phase']['expected_warm_host_config_sha256']",
                "self.phase_operator().digest(self.phase_operator().bounded_api_host_config(\n"
                "                 self.owned(self.cids['api-old'])['HostConfig'])) ==\n"
                "             candidate['startup_phase']['expected_warm_host_config_sha256']")
    out[name] = text


def validate_config(config):
    need(config.get('schema') == 1 and config.get('request_id') == REQUEST
         and config.get('execution') is False and config.get('phase') in ('image-seeder', 'whole'),
         'new_source_only_request_required')
    need(config.get('new_backups') == config.get('production_db_copies') == 0, 'no_database_copy_or_backup')
    need(re.fullmatch('/root/' + PREFIX + '[0-9a-f]{32}', config.get('stage', '')), 'new_stage_required')
    scopes = config.get('case_scopes')
    need(type(scopes) is dict and set(scopes) == set(CASES)
         and all(re.fullmatch(QUAL_PREFIX + '[0-9a-f]{32}', v) for v in scopes.values())
         and len({v[-32:-20] for v in scopes.values()}) == 4, 'four_new_distinct_scope_ids_required')
    port = config.get('port_base')
    need(type(port) is int and 1024 <= port <= 65520, 'bounded_port_plan_required')
    need(re.fullmatch('[0-9a-f]{40}', config.get('deployment_source', ''))
         and config['deployment_source'] != APP_SOURCE, 'separate_deployment_source_binding_required')
    need(config.get('app_source') == APP_SOURCE and config.get('elf_sha256') == APP_ELF
         and config.get('elf_bytes') == APP_ELF_BYTES, 'unchanged_actual_f56_build_required')
    need(config.get('phase') != 'whole' or (policy.IMAGE_PIN.fullmatch(config.get('candidate_image', ''))
         and config['candidate_image'] not in (OLD_IMAGE, OLD_CANDIDATE_IMAGE)), 'new_actual_candidate_image_required')


def load_templates(config):
    _, receipt = reference(config['template_receipt'], TEMPLATE_RECEIPT_SHA)
    need(receipt.get('request_id') == OLD_REQUEST and receipt.get('candidate_source') == APP_SOURCE
         and len(receipt.get('sources', {})) == 39, 'exact_frozen39_text_library_required')
    root = Path(config['template_directory']).absolute()
    need(root == root.resolve(strict=True), 'direct_template_directory_required')
    out = {}
    for name, digest in receipt['sources'].items():
        pure = PurePosixPath(name)
        need(not pure.is_absolute() and '..' not in pure.parts, 'relative_pinned_source_required')
        out[name] = read(root / name, digest).decode()
    return out, receipt


def fresh_baseline(config):
    raw, baseline = reference(config['baseline'])
    _, caps = reference(config['service_caps'])
    live = baseline['live']
    need(baseline.get('request_id') == REQUEST and baseline.get('read_only') is True
         and live.get('source') == OLD_SOURCE and live.get('cid') ==
         'd7c05a92261a7932b56af4345d4fb0a7231abff0821c2f61443e984022a684ab'
         and live.get('pid') == 2091358 and live.get('birth') == 480776897,
         'fresh_current_b130_baseline_required')
    need(live.get('port3011open') is False and live.get('stop') == 'SIGINT'
         and live.get('strictSpacePass') is True, 'fresh_no_bridge_and_resource_fact_required')
    used, free = live.get('used'), live.get('available')
    need(type(used) is int and type(free) is int and used >= 0 and free >= 0
         and 100 * (used + (1 << 30)) < 93 * (used + free) and free - (1 << 30) >= 3 << 30,
         'strict93_positive1GiB_growth_floor3GiB_required')
    for role, service in baseline['services'].items():
        mounts = service['mounts_full_entries']
        need(type(mounts) is list and sha(canonical(sorted(canonical(x).decode() for x in mounts))) ==
             service['mounts_full_entry_signature_sha256'], 'complete_mount_multiset_signature_required')
        name = service['name'].lstrip('/')
        need(caps[name]['id'] == service['id'] and caps[name]['image'] == service['image'],
             'current_service_caps_mismatch')
    need(set(baseline['services']) == {'api', 'pg', 'redis'}, 'exact_three_services_required')
    return raw.decode(), baseline, caps


def rebind_text(text, config, old_plan):
    text = text.replace(OLD_STAGE, config['stage'])
    text = text.replace('/dev/shm/' + Path(OLD_STAGE).name,
                        '/dev/shm/' + Path(config['stage']).name)
    for row in old_plan['cases']:
        text = text.replace(row['scope_name'], config['case_scopes'][row['case']])
    text = text.replace(OLD_REQUEST, REQUEST)
    text = text.replace('harnes-audio30-rollout-205960a9-', PREFIX)
    text = text.replace('harnes-audio30-qual-205960a9-', QUAL_PREFIX)
    text = text.replace('yunshu-audio30-205960a9:', 'yunshu-storage-eedcd4dd:')
    text = text.replace('205960a9', 'eedcd4dd')
    text = text.replace('current 19d0815e', 'current b130feb8')
    mapping = {str(55680 + i): str(config['port_base'] + i) for i in range(16)}
    text = re.sub(r'(?<![0-9])(' + '|'.join(mapping) + r')(?![0-9])',
                  lambda match: mapping[match[0]], text)
    if config['phase'] == 'whole':
        text = text.replace(OLD_CANDIDATE_IMAGE, config['candidate_image'])
    return text


def prepare(config):
    validate_config(config)
    original, receipt = load_templates(config)
    baseline_raw, baseline, caps = fresh_baseline(config)
    policy_raw = read(policy.__file__, config['runtime_policy_sha256'])
    _, old_image_config = reference(config['image_config'])
    need(old_image_config.get('Labels', {}).get('org.opencontainers.image.revision') == OLD_SOURCE,
         'old_image_metadata_must_bind_current_b130_source')
    need(config.get('approved_image_config_sha256') == policy.image_config_sha256(old_image_config),
         'explicit_approved_full_image_config_hash_required')
    image_config=copy.deepcopy(old_image_config)
    image_config['Labels']['org.opencontainers.image.revision']=APP_SOURCE
    dockerfile = policy.render_candidate_dockerfile(runtime_base=config['runtime_base'],
        approved_runtime_base=config['approved_runtime_base'], previous_api_image=OLD_IMAGE,
        image_config=image_config, approved_config_sha256=policy.image_config_sha256(image_config))
    # Exact reference hash and canonical whole Config hash are different facts.
    old_plan = decode(original['templates-r09/FOUR-CASE-PLAN-R09.json'])
    out = {name: text if name.startswith('artifacts/') else rebind_text(text, config, old_plan)
           for name, text in original.items()}
    patch_log_policy(out)
    name = 'image/PREPARE-IMAGE.py'
    out[name] = once(out[name], 'BASE=prod.OLD_IMAGE',
        'BASE=' + repr(config['runtime_base']) + '\nTARGET_IMAGE_CONFIG=' + repr(image_config))
    out[name] = once(out[name], "old['Image']==BASE", "old['Image']==prod.OLD_IMAGE")
    out[name] = once(out[name],
        "dockerfile=('FROM '+BASE+'\\nCOPY new-api /usr/local/bin/new-api\\nLABEL org.opencontainers.image.revision=\"'+c['candidate_source']+'\"\\n').encode()",
        'dockerfile=' + repr(dockerfile.encode()))
    start = "        base_image=json.loads(command(['docker','image','inspect',BASE]))[0]\n"
    check = "        need(all(image['Config'].get(k)==base_image['Config'].get(k) for k in ('Cmd','Entrypoint','Env','WorkingDir','User','StopSignal','Healthcheck','Volumes','ExposedPorts','OnBuild')),'inherited_image_CMD_Entrypoint_env_metadata_changed')"
    out[name] = once(out[name], start + check,
        "        need(canonical(image['Config'])==canonical(TARGET_IMAGE_CONFIG),'actual_full_target_image_Config_changed')")
    live = baseline['live']
    binding_name = 'operator-r01/release_binding.py'
    out[binding_name] = assignments(out[binding_name], {
        'OLD_CONFIG_SHA256':live['config'], 'OLD_HOST_CONFIG_SHA256':live['hostconfig'],
        'LOCK_DEV':live['lock'][0], 'LOCK_INODE':live['lock'][1],
        'OLD_NGINX_FULL_SHA256':live['nginxall'], 'OLD_NGINX_SNIPPET_SHA256':live['snippet_hash'],
        'CANDIDATE_IMAGE':config.get('candidate_image') if config['phase']=='whole' else None})
    out[binding_name] += '\nDEPLOYMENT_SOURCE = ' + repr(config['deployment_source']) + '\nRUNTIME_POLICY_SHA256 = ' + repr(sha(policy_raw)) + '\nRUNTIME_BASE_IMAGE = ' + repr(config['runtime_base']) + '\n'
    op_hashes = {name:sha(out['operator-r01/'+name].encode()) for name in OPS}
    bundle = sha(canonical(op_hashes))
    qb = {'OPERATOR_BUNDLE':bundle, 'OPERATOR_RUNTIME_IO_SHA256':op_hashes['runtime_io.py'],
          'STUB_SHA256':sha(out['qualifier-r05/supplier_stub.py'].encode()),
          'PRODUCTION_RESOURCE_EVIDENCE_SHA256':sha(canonical(caps)+b'\n'),
          'CANDIDATE_IMAGE':config.get('candidate_image') if config['phase']=='whole' else None,
          'TEMPLATE_UNARMED':config['phase']!='whole'}
    if config['phase']=='whole':
        seeder = config.get('seeder', {})
        need(HEX64.fullmatch(seeder.get('sha256','')) and type(seeder.get('bytes')) is int
             and 0 < seeder['bytes'] <= 256 << 20
             and seeder.get('source_sha256') == sha(out['seeder/main.go'].encode()),
             'new_namespace_seeder_must_bind_rendered_source')
        qb.update(SEEDER_SHA256=seeder['sha256'], SEEDER_BYTES=seeder['bytes'])
    else:
        qb.update(SEEDER_SHA256=None, SEEDER_BYTES=None)
    old_seeder_bytes=constants(original['qualifier-r05/qualifier_binding.py'])['SEEDER_BYTES']
    out['qualifier-r05/qualifier_binding.py'] = once(
        assignments(out['qualifier-r05/qualifier_binding.py'], qb),
        'or SEEDER_BYTES != '+str(old_seeder_bytes), 'or SEEDER_BYTES != '+repr(qb['SEEDER_BYTES']))
    pb = {'TEMPLATE_UNARMED':False, 'OPERATOR_BUNDLE_SHA256':bundle,
          'IMAGE_PREPARE_SHA256':sha(out['image/PREPARE-IMAGE.py'].encode())}
    for constant, file in [('CREATEONLY_SHA256','CREATE-ONLY.py'),('PRODUCER_SHA256','PRODUCER.py'),
                           ('SUPERVISOR_SHA256','SUPERVISOR.py'),('LAUNCHER_SHA256','LAUNCH.py')]:
        pb[constant] = sha(out['production-r01/'+file].encode())
    out['production-r01/production_binding.py'] = assignments(out['production-r01/production_binding.py'],pb)
    out['baseline.json'] = baseline_raw
    out['service-caps.json'] = canonical(caps).decode() + '\n'
    out['binding.json'] = canonical({'files':op_hashes,'bundle':bundle,'stage':config['stage'],
                                     'paid':0,'scope':'storage_policy_source_only'}).decode() + '\n'
    spec=decode(out['spec.json'])
    spec['candidate_image']=config.get('candidate_image') if config['phase']=='whole' else None
    out['spec.json']=canonical(spec).decode()+'\n'
    plan = decode(out['templates-r09/FOUR-CASE-PLAN-R09.json'])
    for i, row in enumerate(plan['cases']):
        row.update(scope_name=config['case_scopes'][row['case']],root='/root/'+config['case_scopes'][row['case']],
                   new_database_name='test_h3_q_'+config['case_scopes'][row['case']][-32:-20])
        for offset, key in enumerate(('api_port','supplier_port','front_port','bridge_port')):
            row[key]=config['port_base']+4*i+offset
    plan['port_base']=config['port_base']
    out['templates-r09/FOUR-CASE-PLAN-R09.json']=canonical(plan).decode()+'\n'
    for name, text in out.items():
        if name.startswith('artifacts/'):
            need(text == original[name], 'original_app_artifact_changed')
        else:
            need(OLD_REQUEST not in text and OLD_STAGE not in text and '205960a9' not in text,
                 'old_executable_identity_retained:'+name)
            need(OLD_CANDIDATE_IMAGE not in text,'old_candidate_image_retained:'+name)
        if name.endswith('.py'):
            compile(text,name,'exec')  # Compile only: never import a generated operator.
        elif name.endswith('.json'):
            decode(text)
    closure_names=(['operator-r01/'+n for n in OPS]+['qualifier-r05/'+n for n in QUAL]
                   +['case-runner-r09/'+n for n in RUN if n!='case_chain.py']
                   +['templates-r09/FOUR-CASE-PLAN-R09.json'])
    report={'schema':1,'request_id':REQUEST,'status':'SOURCE_ONLY_NOT_RUNTIME_QUALIFIED',
            'phase':config['phase'],'stage':config['stage'],'app_source':APP_SOURCE,
            'deployment_source':config['deployment_source'],'runtime_policy_sha256':sha(policy_raw),
            'source_factory_sha256':sha(read(__file__)),
            'runtime_base':config['runtime_base'],
            'approved_old_image_config_sha256':policy.image_config_sha256(old_image_config),
            'target_image_config_sha256':policy.image_config_sha256(image_config),
            'rendered_candidate_dockerfile_sha256':sha(dockerfile.encode()),
            'candidate_image':config.get('candidate_image'),'template_receipt':config['template_receipt'],
            'original_app_artifacts_preserved':{n:sha(out['artifacts/'+n].encode()) for n in ARTIFACTS},
            'operator_bundle_sha256':bundle,'qualification_source_closure':{n:sha(out[n].encode()) for n in closure_names},
            'sources':{n:sha(v.encode()) for n,v in out.items()},'execution':0,'approvals':0,
            'operation_nonces':0,'database_creations':0,'network':0,'production_changes':0}
    return out, report


def emit(directory, out, report):
    target=Path(directory).absolute()
    need(target.parent==target.parent.resolve(strict=True) and not target.exists(), 'new_direct_output_directory_required')
    target.mkdir(mode=0o700)
    for name, text in {**out,'SOURCE-GENERATION-RECEIPT.json':json.dumps(report,indent=2)+'\n'}.items():
        path=target/name
        path.parent.mkdir(mode=0o700,parents=True,exist_ok=True)
        fd=os.open(path,os.O_WRONLY|os.O_CREAT|os.O_EXCL|os.O_NOFOLLOW,0o600)
        with os.fdopen(fd,'w') as stream:
            stream.write(text)


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--input');parser.add_argument('--check-only',action='store_true')
    parser.add_argument('--emit',action='store_true');parser.add_argument('--output')
    args=parser.parse_args()
    if not args.input:
        need(not(args.check_only or args.emit or args.output),'explicit_input_required')
        print(json.dumps({'request_id':REQUEST,'status':'INERT_NO_INPUT_NO_ACTION'}));return
    need(args.check_only != args.emit and bool(args.output)==args.emit,'choose_check_or_new_output')
    out,report=prepare(decode(read(args.input)))
    if args.emit:
        emit(args.output,out,report)
    print(json.dumps(report,indent=2))


if __name__=='__main__':
    main()
