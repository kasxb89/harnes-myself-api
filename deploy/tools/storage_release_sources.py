"""Pure, pinned source factory for the storage-policy release.

No historical generator or generated operator is imported.  The 39 frozen
files are read as text, patched exactly once, and compiled without execution.
The f56 parent/front-end artifacts retain their provenance. Application facts
come from a new normal build; the deployment commit is a separately named role
and may legitimately equal that application's commit. Default CLI is inert.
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
TEMPLATE_APP_SOURCE = 'f56a94311e7089dcd1b5429e7762a7426ff4ab12'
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


def patch_old_recovery_receipts(out):
    name='operator-r01/cutover_driver.py';text=out[name]
    before='and self.degraded_old_health is not None and self.resumed)'
    need(text.count(before)==2,'exact_two_postOPEN_receipt_branches_required')
    text=text.replace(before,'and self.recovered_old and self.resumed)')
    text=once(text,
        '        if self.degraded_old_health is not None:\n            self.postopen_health_deadline=time.monotonic()+30',
        '        self.postopen_health_deadline=time.monotonic()+30')
    text=once(text,"self.j.event('DEGRADED_OLD_HEALTH_LATER_200',{" ,
        "self.j.event('DEGRADED_OLD_HEALTH_LATER_200' if self.degraded_old_health is not None "
        "else 'RECOVERED_OLD_HEALTH_ACTUAL_200', {")
    out[name]=text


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
    need(re.fullmatch('[0-9a-f]{40}', config.get('deployment_source', '')),
         'explicit_deployment_source_binding_required')
    need(config.get('phase') != 'whole' or (policy.IMAGE_PIN.fullmatch(config.get('candidate_image', ''))
         and config['candidate_image'] not in (OLD_IMAGE, OLD_CANDIDATE_IMAGE)), 'new_actual_candidate_image_required')


def load_templates(config):
    _, receipt = reference(config['template_receipt'], TEMPLATE_RECEIPT_SHA)
    need(receipt.get('request_id') == OLD_REQUEST and receipt.get('candidate_source') == TEMPLATE_APP_SOURCE
         and len(receipt.get('sources', {})) == 39, 'exact_frozen39_text_library_required')
    root = Path(config['template_directory']).absolute()
    need(root == root.resolve(strict=True), 'direct_template_directory_required')
    out = {}
    for name, digest in receipt['sources'].items():
        pure = PurePosixPath(name)
        need(not pure.is_absolute() and '..' not in pure.parts, 'relative_pinned_source_required')
        out[name] = read(root / name, digest).decode()
    return out, receipt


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


def resolve_artifacts(config, original):
    """Keep each selected build document's bytes; never rewrite its source."""
    config=dict(config)
    selected=config.get('actual_artifact_refs')
    if selected is None:
        raws={name:original['artifacts/'+name] for name in FRONTEND_ARTIFACTS}
        for name,key in [('SOURCE-MANIFEST.json','source_manifest'),('BUILD-CLOSURE.json','build_closure')]:
            raw,_=reference(config[key]);raws[name]=raw.decode()
        return config,raws,'retained_f56_frontend'
    need(type(selected) is dict and set(selected)==set(ARTIFACTS),'complete_five_actual_artifact_refs_required')
    raws={}
    for name,row in selected.items():
        raw,_=reference(row);raws[name]=raw.decode()
    for name,key in [('SOURCE-MANIFEST.json','source_manifest'),('BUILD-CLOSURE.json','build_closure')]:
        need(key not in config or config[key]==selected[name],'conflicting_actual_artifact_alias:'+key)
        config[key]=selected[name]
    return config,raws,'actual_five_normal_build'


def validate_normal_frontend(raws, source, tree, closure, parent):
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
    old_front=decode(parent['artifacts/FRONTEND-MANIFEST.json'])
    projection=lambda rows:{r['path']:(r['bytes'],r['sha256']) for r in rows}
    need(projection(front['files'])==projection(old_front['files']),
         'actual_frontend_reuse_content_changed')
    old_build=decode(parent['artifacts/BUILD-CLOSURE.json'])
    reuse_hash=old_build['frontend_reuse_baseline_sha256']
    proof=baseline.get('frontend_build_result',{})
    need(closure.get('frontend_origin')=='verified_existing_same_worktree_normal_frontend_output'
         and closure.get('frontend_reuse_source')==OLD_SOURCE
         and closure.get('frontend_reuse_baseline_sha256')==reuse_hash
         and proof.get('origin')=='verified_prior_normal_build_not_new_frontend_build'
         and proof.get('source')==OLD_SOURCE and proof.get('baseline_sha256')==reuse_hash,
         'actual_frontend_original_reuse_provenance_required')


def application_build(config, original, raws, artifact_mode):
    manifest_raw=raws['SOURCE-MANIFEST.json'];manifest=decode(manifest_raw)
    closure_raw=raws['BUILD-CLOSURE.json'];closure=decode(closure_raw)
    files=manifest_files(manifest)
    parent=decode(original['artifacts/SOURCE-MANIFEST.json'])
    parent_build=decode(original['artifacts/BUILD-CLOSURE.json'])
    parent_files=manifest_files(parent)
    source=manifest.get('source');version=closure.get('version')
    need(type(source) is str and re.fullmatch('[0-9a-f]{40}',source)
         and source not in (OLD_SOURCE,TEMPLATE_APP_SOURCE)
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
    for file,key in [('operator-r01/auth_capture.py','AUTH_SOURCE_CLOSURE'),
                     ('operator-r01/reference_protection.py','ASSET_SOURCE_CLOSURE')]:
        for name,digest in constants(original[file])[key]['candidate'].items():
            need(files.get(name)==digest,'protected_app_source_changed:'+name)
    need({k:v for k,v in files.items() if k.startswith('web/')}==
         {k:v for k,v in parent_files.items() if k.startswith('web/')},'frontend_source_changed')
    frontend=decode(raws['FRONTEND-MANIFEST.json'])
    for key,name in [('frontend_manifest_sha256','FRONTEND-MANIFEST.json'),
                     ('frontend_baseline_manifest_sha256','FRONTEND-BASELINE.json'),
                     ('frontend_physical_identity_sha256','FRONTEND-PHYSICAL-IDENTITY.json')]:
        need(closure.get(key)==sha(raws[name].encode()),
             'normal_build_must_reference_selected_frontend:'+key)
    need(closure.get('frontend_files')==frontend['count'] and closure.get('frontend_bytes')==frontend['total_bytes']
         and closure.get('old_frontend_reused') is True,'normal_build_reused_frontend_facts_required')
    if artifact_mode=='actual_five_normal_build':
        validate_normal_frontend(raws,source,manifest['tree'],closure,original)
    changed=[{'path':name,'before_sha256':parent_files.get(name),'after_sha256':files.get(name)}
             for name in sorted(set(parent_files)|set(files)) if parent_files.get(name)!=files.get(name)]
    need(changed,'new_application_source_difference_required')
    return {'source':source,'version':version,'elf':elf,'bytes':size,'count':len(files),
            'main':files['main.go'],'frontend_count':frontend['count'],'changed_files':changed,
            'manifest_raw':manifest_raw,'closure_raw':closure_raw,'artifacts':raws,
            'frontend_source':source if artifact_mode=='actual_five_normal_build' else TEMPLATE_APP_SOURCE}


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
    config,artifact_raws,artifact_mode=resolve_artifacts(config,original)
    app=application_build(config,original,artifact_raws,artifact_mode)
    baseline_raw, baseline, caps = fresh_baseline(config)
    policy_raw = read(policy.__file__, config['runtime_policy_sha256'])
    _, old_image_config = reference(config['image_config'])
    need(old_image_config.get('Labels', {}).get('org.opencontainers.image.revision') == OLD_SOURCE,
         'old_image_metadata_must_bind_current_b130_source')
    need(config.get('approved_image_config_sha256') == policy.image_config_sha256(old_image_config),
         'explicit_approved_full_image_config_hash_required')
    image_config=copy.deepcopy(old_image_config)
    image_config['Labels']['org.opencontainers.image.revision']=app['source']
    dockerfile = policy.render_candidate_dockerfile(runtime_base=config['runtime_base'],
        approved_runtime_base=config['approved_runtime_base'], previous_api_image=OLD_IMAGE,
        image_config=image_config, approved_config_sha256=policy.image_config_sha256(image_config))
    # Exact reference hash and canonical whole Config hash are different facts.
    old_plan = decode(original['templates-r09/FOUR-CASE-PLAN-R09.json'])
    out = {name: text if name.startswith('artifacts/') else rebind_text(text, config, old_plan)
           for name, text in original.items()}
    out['seeder/main.go']=once(out['seeder/main.go'],
        '\tproductSource       = "'+TEMPLATE_APP_SOURCE+'"',
        '\tproductSource       = "'+app['source']+'"')
    for name in ('CASE-RUNNER-R09.py','EXACT-CASE-TEARDOWN-R09.py'):
        path='case-runner-r09/'+name
        out[path]=assignments(out[path],{'SCOPES':dict(config['case_scopes'])})
    out.update({'artifacts/'+name:raw for name,raw in artifact_raws.items()})
    patch_log_policy(out)
    patch_old_recovery_receipts(out)
    name='production-r01/PRODUCER.py'
    if artifact_mode=='retained_f56_frontend':
        out[name]=once(out[name],
            "frontend.get('candidate_source')==SOURCE and frontend.get('source_frontend_baseline')==SOURCE",
            "frontend.get('candidate_source')==binding.FRONTEND_ARTIFACT_SOURCE and "
            "frontend.get('source_frontend_baseline')==binding.FRONTEND_ARTIFACT_SOURCE")
        out[name]=once(out[name],
            "physical.get('candidate_source')==SOURCE\n      and physical.get('source_frontend_baseline')==SOURCE",
            "physical.get('candidate_source')==binding.FRONTEND_ARTIFACT_SOURCE\n      and "
            "physical.get('source_frontend_baseline')==binding.FRONTEND_ARTIFACT_SOURCE")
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
        'CANDIDATE_SOURCE':app['source'],'CANDIDATE_VERSION':app['version'],
        'CANDIDATE_ELF_SHA256':app['elf'],'CANDIDATE_ELF_BYTES':app['bytes'],
        'CANDIDATE_MAIN_SHA':app['main'],'SOURCE_TRACKED_COUNT':app['count'],
        'FRONTEND_COUNT':app['frontend_count'],
        'CANDIDATE_IMAGE':config.get('candidate_image') if config['phase']=='whole' else None})
    out[binding_name] += '\nDEPLOYMENT_SOURCE = ' + repr(config['deployment_source']) + '\nRUNTIME_POLICY_SHA256 = ' + repr(sha(policy_raw)) + '\nRUNTIME_BASE_IMAGE = ' + repr(config['runtime_base']) + '\n'
    out[binding_name] += 'FRONTEND_ARTIFACT_SOURCE = '+repr(app['frontend_source'])+'\n'
    op_hashes = {name:sha(out['operator-r01/'+name].encode()) for name in OPS}
    bundle = sha(canonical(op_hashes))
    qb = {'OPERATOR_BUNDLE':bundle, 'OPERATOR_RUNTIME_IO_SHA256':op_hashes['runtime_io.py'],
          'STUB_SHA256':sha(out['qualifier-r05/supplier_stub.py'].encode()),
          'PRODUCTION_RESOURCE_EVIDENCE_SHA256':sha(canonical(caps)+b'\n'),
          'CANDIDATE_SOURCE':app['source'],'CANDIDATE_VERSION':app['version'],
          'CANDIDATE_ELF_SHA256':app['elf'],'CANDIDATE_ELF_BYTES':app['bytes'],
          'CANDIDATE_MAIN_SOURCE_SHA256':app['main'],'CANDIDATE_TRACKED_FILES':app['count'],
          'CANDIDATE_SOURCE_MANIFEST_SHA256':config['source_manifest']['sha256'],
          'CANDIDATE_BUILD_CLOSURE_SHA256':config['build_closure']['sha256'],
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
    old_qb=constants(original['qualifier-r05/qualifier_binding.py'])
    qtext=assignments(out['qualifier-r05/qualifier_binding.py'], qb)
    for key in ('SEEDER_BYTES','CANDIDATE_VERSION','CANDIDATE_TRACKED_FILES'):
        qtext=once(qtext,key+' != '+repr(old_qb[key]),key+' != '+repr(qb[key]))
    out['qualifier-r05/qualifier_binding.py']=qtext
    pb = {'TEMPLATE_UNARMED':False, 'OPERATOR_BUNDLE_SHA256':bundle,
          'IMAGE_PREPARE_SHA256':sha(out['image/PREPARE-IMAGE.py'].encode()),
          'EXPECTED_CANDIDATE_SOURCE':app['source'],'EXPECTED_CANDIDATE_VERSION':app['version'],
          'EXPECTED_CANDIDATE_ELF_SHA256':app['elf'],'EXPECTED_CANDIDATE_ELF_BYTES':app['bytes'],
          'EXPECTED_SOURCE_TRACKED_COUNT':app['count'],'EXPECTED_FRONTEND_COUNT':app['frontend_count'],
          'EXPECTED_SOURCE_MANIFEST_SHA256':config['source_manifest']['sha256'],
          'EXPECTED_BUILD_CLOSURE_SHA256':config['build_closure']['sha256'],
          'EXPECTED_FRONTEND_MANIFEST_SHA256':sha(artifact_raws['FRONTEND-MANIFEST.json'].encode()),
          'EXPECTED_FRONTEND_PHYSICAL_IDENTITY_SHA256':sha(artifact_raws['FRONTEND-PHYSICAL-IDENTITY.json'].encode()),
          'EXPECTED_OLD_FRONTEND_MANIFEST_SHA256':sha(artifact_raws['FRONTEND-BASELINE.json'].encode())}
    for constant, file in [('CREATEONLY_SHA256','CREATE-ONLY.py'),('PRODUCER_SHA256','PRODUCER.py'),
                           ('SUPERVISOR_SHA256','SUPERVISOR.py'),('LAUNCHER_SHA256','LAUNCH.py')]:
        pb[constant] = sha(out['production-r01/'+file].encode())
    out['production-r01/production_binding.py'] = assignments(out['production-r01/production_binding.py'],pb)
    need(not {'REMOTE_GUARD_SHA256','BASELINE_SHA256'} &
         set(constants(out['production-r01/production_binding.py'])), 'image_bindings_already_present')
    out['production-r01/production_binding.py'] += (
        '\nREMOTE_GUARD_SHA256 = '+repr(sha(out['image/remote_guard.py'].encode()))+
        '\nBASELINE_SHA256 = '+repr(sha(baseline_raw.encode()))+'\n')
    out['baseline.json'] = baseline_raw
    out['service-caps.json'] = canonical(caps).decode() + '\n'
    out['binding.json'] = canonical({'files':op_hashes,'bundle':bundle,'stage':config['stage'],
                                     'paid':0,'scope':'storage_policy_source_only'}).decode() + '\n'
    spec=decode(out['spec.json'])
    spec['candidate_image']=config.get('candidate_image') if config['phase']=='whole' else None
    spec['candidate_source']=app['source'];spec['candidate_version']=app['version']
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
            need(text == artifact_raws[name.split('/',1)[1]], 'selected_normal_artifact_bytes_changed')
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
            'phase':config['phase'],'stage':config['stage'],'app_source':app['source'],
            'deployment_source':config['deployment_source'],'runtime_policy_sha256':sha(policy_raw),
            'source_factory_sha256':sha(read(__file__)),
            'runtime_base':config['runtime_base'],
            'approved_old_image_config_sha256':policy.image_config_sha256(old_image_config),
            'target_image_config_sha256':policy.image_config_sha256(image_config),
            'rendered_candidate_dockerfile_sha256':sha(dockerfile.encode()),
            'candidate_image':config.get('candidate_image'),'template_receipt':config['template_receipt'],
            'template_application_parent':TEMPLATE_APP_SOURCE,
            'artifact_mode':artifact_mode,'frontend_artifact_source':app['frontend_source'],
            'app_artifact_refs':config.get('actual_artifact_refs',{
                'SOURCE-MANIFEST.json':config['source_manifest'],'BUILD-CLOSURE.json':config['build_closure']}),
            'new_app_build_artifacts':{n:sha(out['artifacts/'+n].encode()) for n in ARTIFACTS[:2]},
            'selected_frontend_artifact_hashes':{n:sha(out['artifacts/'+n].encode()) for n in FRONTEND_ARTIFACTS},
            'app_changed_files':app['changed_files'],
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
