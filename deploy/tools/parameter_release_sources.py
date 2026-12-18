"""Generate fresh parameter-rollout sources, never execute a release.

The reviewed R09 generator is a hash-pinned, pure source-template component.
Its CLI, historical inputs, approvals and operational entry points are never
invoked. This adapter replaces its old product-diff and protection-closure
assumptions with explicit source reviews for this rolling parameter update.

Default invocation reads no inputs. --check-only reads bounded local evidence;
--emit exclusively writes a new source directory. Neither mode opens a socket,
starts a process, creates a database, signs a GO or publishes configuration.
"""
import argparse
import ast
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import stat
import sys
import types
import uuid


BASE_SOURCE = 'df73a60b685e1af6d708a7a51cb0738028a7acec'
BASE_VERSION = '1217.1-df73a60b-codebloom-catalog'
BASE_RUNTIME = {
    'cid': '0f1ce8b8cf3efff8251bf090885c81bcc46f2c578919cf0df41d195df44f68a1',
    'pid': 2003055,
    'birth': 453855355,
    'elf': 'edc46a80163202c47605ccb55fa6d010559eab5e718961485e96f0814472e8c5',
    'image': 'sha256:40382eaba74963393edd772382b332edf9da3cc1a4068fdf877476ae4dae5b33',
    'nginxall': '9e0ff1e6373a0460c83a26b735515e29d54ecb6e5c80bc78cba6b8aab9fb9591',
    'snippet_hash': 'f18df00ad3c1d3cb64cb8b551f520afdafed40a91c0e7d2d9b9d3eda610dc8aa',
}
BASE_MANIFEST_SHA = '62a1413983e06b6b737b68d92b02f369c52f5d7d82d51e31a772d6ec9d7fa689'
R09_GENERATOR_SHA = '45f3e8029b7a38bcd4a8809807664f4c251e867b3dc7f65ecb597353bc359839'
TEMPLATE_PINS_SHA = '253e2914a031c4e44d22ad53ecc9602eb2c1e396ddba8e90bd9577e6d7009089'
SESSION_ROUTE = 'middleware/access_token_routes.go'
ASSET_SOURCE = 'service/media_generation_asset.go'
SESSION_DECLARATION = ('\t"GET /api/option/model_catalog/parameter_review":'
                       '                                     accessTokenSessionRule,\n')
DIFF_STATUS = 'APPROVED_SOURCE_DIFF_ONLY_NOT_RUNTIME_GO'
CLOSURE_STATUS = 'APPROVED_PROTECTION_SOURCE_REVIEW_NOT_RUNTIME_GO'
HEX64 = re.compile('[0-9a-f]{64}')


def need(value, label):
    if not value:
        raise ValueError(label)


def sha(raw):
    return hashlib.sha256(raw).hexdigest()


def unique(pairs):
    result = {}
    for key, value in pairs:
        need(key not in result, 'duplicate_json_field')
        result[key] = value
    return result


def decode(raw):
    return json.loads(raw, object_pairs_hook=unique,
                      parse_constant=lambda _: (_ for _ in ()).throw(ValueError('nonfinite_json')))


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(',', ':'), allow_nan=False).encode()


def read(path, expected=None, maximum=4 << 20):
    path = Path(path).absolute()
    need(path == path.resolve(strict=True), 'direct_regular_input_required')
    item = path.lstat()
    need(stat.S_ISREG(item.st_mode) and item.st_nlink == 1 and 0 < item.st_size <= maximum,
         'bounded_unique_regular_input_required')
    raw = path.read_bytes()
    need(len(raw) == item.st_size and (expected is None or sha(raw) == expected), 'input_sha_or_size_mismatch')
    return raw


def ref(value, expected=None):
    need(type(value) is dict and set(value) == {'path', 'sha256'}
         and HEX64.fullmatch(value['sha256'] or '')
         and (expected is None or value['sha256'] == expected), 'exact_evidence_reference_required')
    raw = read(value['path'], value['sha256'])
    return raw, decode(raw)


def once(source, before, after):
    need(source.count(before) == 1, 'pinned_template_fragment_changed')
    return source.replace(before, after)


def changed_rows(before, after):
    return [{'path': name, 'before_sha256': before.get(name), 'after_sha256': after.get(name)}
            for name in sorted(set(before) | set(after)) if before.get(name) != after.get(name)]


def validate_approved_diff(config, before, files, candidate):
    raw, review = ref(config['approved_diff_review'])
    need(review.get('status') == DIFF_STATUS and review.get('base_source') == BASE_SOURCE
         and review.get('candidate_source') == candidate and review.get('stage1_policy_unchanged') is True
         and review.get('production_execution') is False, 'exact_stage1_source_review_required')
    expected = changed_rows(before, files)
    need(expected and review.get('changed_files') == expected, 'approved_diff_must_match_every_changed_source')
    need(files.get('main.go') == before.get('main.go'), 'main_signal_handling_must_be_unchanged')
    return sha(raw)


def source_pair(row, before_hash, after_hash):
    need(type(row) is dict and set(row) == {'old', 'candidate'}, 'complete_source_pair_required')
    old = read(row['old']['path'], before_hash)
    new = read(row['candidate']['path'], after_hash)
    need(row['old']['sha256'] == before_hash and row['candidate']['sha256'] == after_hash,
         'source_pair_not_bound_to_manifests')
    return old, new


def cleanup_function(raw):
    # Match the complete Go declaration without treating braces/declarations in
    # string literals or comments as syntax. No Go code is executed.
    marker = b'func CleanupExpiredMediaGenerationAssets('
    need(raw.count(marker) == 1, 'single_asset_cleanup_function_required')
    start = raw.index(marker)
    state, depth, opened = 'code', 0, False
    i = start + len(marker)
    while i < len(raw):
        value, following = raw[i:i + 1], raw[i:i + 2]
        if state == 'line':
            if value == b'\n':
                state = 'code'
        elif state == 'block':
            if following == b'*/':
                state = 'code'
                i += 1
        elif state in ('string', 'rune'):
            if value == b'\\':
                i += 1
            elif value == (b'"' if state == 'string' else b"'"):
                state = 'code'
        elif state == 'raw':
            if value == b'`':
                state = 'code'
        elif following == b'//':
            state = 'line'
            i += 1
        elif following == b'/*':
            state = 'block'
            i += 1
        elif value in (b'"', b"'", b'`'):
            state = {b'"': 'string', b"'": 'rune', b'`': 'raw'}[value]
        elif value == b'{':
            depth += 1
            opened = True
        elif value == b'}':
            depth -= 1
            need(opened and depth >= 0, 'asset_cleanup_body_unbalanced')
            if depth == 0:
                return raw[start:i + 1]
        i += 1
    raise ValueError('complete_asset_cleanup_function_required')


def reviewed_closures(config, before, files, auth, asset):
    _, review = ref(config['protection_source_review'])
    need(review.get('status') == CLOSURE_STATUS and review.get('base_source') == BASE_SOURCE
         and review.get('candidate_source') == config['_candidate_source']
         and review.get('stage1_policy_options_channels_abilities_unchanged') is True
         and review.get('auth_predicates_and_asset_cleanup_unchanged') is True
         and review.get('production_execution') is False, 'complete_protection_review_required')
    need(auth['old'] == auth['candidate'] and asset['old'] == asset['candidate'],
         'historical_closure_template_changed')
    old_auth = dict(auth['old'])
    old_auth[SESSION_ROUTE] = before[SESSION_ROUTE]
    old_asset = dict(asset['old'])
    for old in (old_auth, old_asset):
        need(all(before.get(name) == digest for name, digest in old.items()),
             'released_DF_source_does_not_match_old_closure')
    current_auth = {name: files.get(name) for name in old_auth}
    current_asset = {name: files.get(name) for name in old_asset}
    need(all(HEX64.fullmatch(value or '') for value in [*current_auth.values(), *current_asset.values()]),
         'candidate_protection_source_missing')
    need({name for name in old_auth if old_auth[name] != current_auth[name]} <= {SESSION_ROUTE}
         and {name for name in old_asset if old_asset[name] != current_asset[name]} <= {ASSET_SOURCE},
         'unexpected_auth_or_asset_closure_change')
    auth_result = {'old': old_auth, 'candidate': current_auth}
    asset_result = {'old': old_asset, 'candidate': current_asset}
    need(review.get('auth_source_closure') == auth_result
         and review.get('asset_source_closure') == asset_result, 'reviewed_complete_closure_maps_differ')
    source_refs = review.get('changed_source_pairs')
    need(type(source_refs) is dict and set(source_refs) == {SESSION_ROUTE, ASSET_SOURCE},
         'two_exact_changed_source_pairs_required')
    old, new = source_pair(source_refs[SESSION_ROUTE], before[SESSION_ROUTE], files[SESSION_ROUTE])
    declaration = SESSION_DECLARATION.encode()
    need(old.count(declaration) == 0 and new.count(declaration) == 1
         and new.replace(declaration, b'', 1) == old, 'only_session_only_review_GET_declaration_allowed')
    old, new = source_pair(source_refs[ASSET_SOURCE], before[ASSET_SOURCE], files[ASSET_SOURCE])
    old_body, new_body = cleanup_function(old), cleanup_function(new)
    need(old_body == new_body and review.get('asset_cleanup_function_sha256') == sha(old_body),
         'asset_cleanup_function_or_predicates_changed')
    return auth_result, asset_result


def strict_resource_inputs(live):
    need(type(live.get('used')) is int and type(live.get('available')) is int
         and live['used'] >= 0 and live['available'] >= 0, 'actual_statvfs_resource_inputs_required')
    growth = 1 << 30
    need(100 * (live['used'] + growth) < 93 * (live['used'] + live['available'])
         and live['available'] - growth >= 3 << 30,
         'strict93_positive1GiB_growth_and3GiB_floor_required')


def validate_inputs(config, module):
    need(config.get('schema') == 1 and config.get('execution') is False
         and config.get('new_backups') == config.get('production_db_copies') == 0,
         'source_only_input_required')
    request = config.get('request_id')
    need(type(request) is str and str(uuid.UUID(request)) == request
         and request not in ('4dcceb10-ef31-4b31-85a6-706dac0afff7', '1eb60c7d-204d-462a-b305-84af971439bd'),
         'new_canonical_request_id_required')
    baseline_raw, baseline = ref(config['baseline'])
    _, caps = ref(config['service_caps'])
    live = baseline['live']
    need(live.get('source') == BASE_SOURCE and live.get('stop') == 'SIGINT'
         and live.get('port3011open') is False and live.get('strictSpacePass') is True,
         'fresh_observed_DF_baseline_required')
    need(all(live.get(key) == value for key, value in BASE_RUNTIME.items() if key != 'image')
         and caps[module.ROLES['api']]['image'] == BASE_RUNTIME['image'],
         'frozen_DF_runtime_identity_changed')
    need(type(live.get('lock')) is list and len(live['lock']) == 2
         and all(type(value) is int and value > 0 for value in live['lock']), 'observed_deploy_lock_identity_required')
    strict_resource_inputs(live)
    raw, previous = ref(config['old_source_manifest'], BASE_MANIFEST_SHA)
    need(previous.get('source') == BASE_SOURCE, 'exact_DF_source_manifest_required')
    # These are identities, not operations. The delegated generator still checks
    # every runtime/caps/build/frontend constraint before generating any source.
    module.REQUEST = request
    module.PRODUCTION_PREFIX = 'harnes-param-rollout-' + request[:8] + '-'
    module.SYNTHETIC_PREFIX = 'harnes-param-qual-' + request[:8] + '-'
    module.OLD_SOURCE = BASE_SOURCE
    # The exact observed ELF/source binding is separately checked by R09. The
    # rich baseline intentionally does not invent an application status field.
    module.OLD_VERSION = BASE_VERSION
    module.OLD_CID = live['cid']
    module.OLD_PID = live['pid']
    module.OLD_BIRTH = live['birth']
    module.OLD_ELF = live['elf']
    module.OLD_IMAGE = caps[module.ROLES['api']]['image']
    module.NGINX_FULL = live['nginxall']
    module.NGINX_SNIPPET = live['snippet_hash']
    module.NGINX_ELF = caps['ngHash']
    module.SERVICE_IDS = {role: baseline['services'][role]['id'] for role in module.ROLES}
    module.OBSERVED_LOCK = live['lock']
    module.DF_MANIFEST_REF = config['old_source_manifest']
    # R09 exposes complete source manifest validation; no candidate is accepted
    # here solely by trusting a review's source string.
    _, candidate = ref(config['source_manifest'])
    module.tracked(previous)
    module.tracked(candidate)
    config['_candidate_source'] = candidate['source']
    need(type(config.get('scale_seeder_source')) is dict
         and config['scale_seeder_source']['sha256'] == config.get('reviewed_seeder_source_sha256')
         and HEX64.fullmatch(config['reviewed_seeder_source_sha256'] or ''),
         'new_frozen_seeder_source_review_required')
    return baseline_raw


def load_component(config):
    row = config['template_generator']
    need(row['sha256'] == R09_GENERATOR_SHA, 'reviewed_R09_generator_source_required')
    raw = read(row['path'], R09_GENERATOR_SHA)
    path = Path(row['path']).absolute()
    read(path.parent / 'TEMPLATE-PINS.json', TEMPLATE_PINS_SHA)
    source = raw.decode()
    source = once(source,
        "old_manifest_raw = read(PRIOR / 'tools/artifacts/SOURCE-MANIFEST.json', OLD_MANIFEST_SHA)",
        "old_manifest_raw = ref(DF_MANIFEST_REF)[0]")
    source = once(source,
        "(OLD_SOURCE, OLD_CID, OLD_PID, OLD_BIRTH, OLD_ELF, [66307, 1443203])",
        "(OLD_SOURCE, OLD_CID, OLD_PID, OLD_BIRTH, OLD_ELF, OBSERVED_LOCK)")
    tree = ast.parse(source)
    matches = [node for node in ast.walk(tree) if isinstance(node, ast.Call)
               and isinstance(node.func, ast.Name) and node.func.id == 'need'
               and len(node.args) == 2 and isinstance(node.args[1], ast.Constant)
               and node.args[1].value == 'only CodeBloom exact reviewed pricing capacity callers and named tests permitted']
    need(len(matches) == 1, 'old_product_whitelist_template_changed')
    node = matches[0]
    lines = source.splitlines(keepends=True)
    lines[node.lineno - 1:node.end_lineno] = ['    validate_approved_diff(config, before, files, source)\n']
    source = ''.join(lines)
    old_closure = """    for closure in (auth, asset):
        need(closure['old'] == closure['candidate'] and all(files.get(k) == v for k, v in closure['candidate'].items()),
             'auth/asset protection source closure changed; independent review required')
"""
    new_closure = """    auth, asset = parameter_reviewed_closures(config, files, auth, asset)
    out['operator-r01/auth_capture.py'] = bind_assignments(out['operator-r01/auth_capture.py'], {'AUTH_SOURCE_CLOSURE': auth})
    out['operator-r01/reference_protection.py'] = bind_assignments(out['operator-r01/reference_protection.py'], {'ASSET_SOURCE_CLOSURE': asset})
"""
    source = once(source, old_closure, new_closure)
    source = once(source,
        "need(config['scale_seeder_source']['sha256'] == 'a2fad794a5904ba1b8c7d5cf41ebc7d0bb777a219c9d462e31272e364e124c65', 'reviewed_scale_fixture_source_required')",
        "need(config['scale_seeder_source']['sha256'] == config['reviewed_seeder_source_sha256'], 'new_reviewed_scale_fixture_source_required')")
    source = once(source, "scope='codebloom_no_interactive_login'", "scope='parameter_compat_stage1_no_interactive_login'")
    module = types.ModuleType('_reviewed_parameter_template_component')
    module.__file__ = str(path)
    exec(compile(source, str(path) + ':parameter-source-adapter', 'exec'), module.__dict__)
    module.validate_approved_diff = validate_approved_diff

    def map_closures(current, files, auth, asset):
        _, manifest = ref(current['old_source_manifest'], BASE_MANIFEST_SHA)
        return reviewed_closures(current, module.tracked(manifest), files, auth, asset)

    module.parameter_reviewed_closures = map_closures
    validate_inputs(config, module)
    return module


def generate(config):
    # Do not mutate a caller's frozen input descriptor with private helper keys.
    config = decode(canonical(config))
    previous_bytecode = sys.dont_write_bytecode
    sys.dont_write_bytecode = True
    try:
        module = load_component(config)
        out, report = module.generate(config)
    finally:
        sys.dont_write_bytecode = previous_bytecode
    need(report['execution'] == report['approvals'] == report['database_creations'] == 0,
         'source_generation_must_not_execute_or_approve')
    report.update(status='PARAMETER_STAGE1_FRESH_SOURCES_ONLY_NOT_QUALIFIED_OR_EXECUTED',
                  template_generator_sha256=R09_GENERATOR_SHA,
                  approved_diff_review_sha256=config['approved_diff_review']['sha256'],
                  protection_source_review_sha256=config['protection_source_review']['sha256'],
                  stage1_policy_options_channels_abilities_unchanged=True,
                  parameter_hot_publication_in_hold=False,
                  hot_publication_separately_requires_normal_Root_CAS=True)
    for name in out:
        relative = PurePosixPath(name)
        need(not relative.is_absolute() and '..' not in relative.parts and str(relative) == name,
             'bounded_generated_relative_name_required')
    return out, report


def emit(target, out, report):
    target = Path(target).absolute()
    need(target.parent == target.parent.resolve(strict=True), 'direct_existing_output_parent_required')
    need(not os.path.lexists(target), 'generated_closure_must_not_overwrite_any_existing_path')
    target.mkdir(mode=0o700)
    for name, value in out.items():
        path = target / name
        path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        need(path.parent == path.parent.resolve(strict=True), 'indirect_output_directory')
        raw = value.encode()
        with path.open('xb') as stream:
            os.chmod(path, 0o600)
            stream.write(raw)
            stream.flush()
            os.fsync(stream.fileno())
        need(read(path, sha(raw)) == raw, 'generated_source_readback_mismatch')
    with (target / 'SOURCE-GENERATION-RECEIPT.json').open('x') as stream:
        json.dump(report, stream, indent=2)
        stream.write('\n')


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--bindings')
    parser.add_argument('--check-only', action='store_true')
    parser.add_argument('--emit', action='store_true')
    parser.add_argument('--output')
    args = parser.parse_args(argv)
    if not args.bindings:
        need(not (args.check_only or args.emit or args.output), 'bindings_required_for_nondefault_mode')
        print(json.dumps({'status': 'SOURCE_ONLY_NO_INPUT_READ_OR_ACTION', 'execution': 0, 'approvals': 0}))
        return
    need(args.check_only != args.emit, 'choose_check_only_or_emit')
    need(bool(args.output) == args.emit, 'output_only_for_emit')
    out, report = generate(decode(read(args.bindings)))
    if args.emit:
        emit(args.output, out, report)
    print(json.dumps(report, indent=2))


if __name__ == '__main__':
    main()
