"""Pure local source rendering: no SSH, HTTP, VM, database or operator entry."""
import ast
import contextlib
import copy
import io
import json
from pathlib import Path
import re
import types
import unittest
from unittest.mock import patch

import release_source_factory as factory
import runtime_storage_policy as policy


EVIDENCE = Path('/Users/kasxbls/Documents/新科技/output/diagnostics')
TEMPLATES = EVIDENCE / 'server-disk-governance-20261221-eedcd4dd/stage2-whole-sources-r01'
CURRENT = EVIDENCE / 'yc-error-release-20261223-737674df'


class PureReleaseSourceTests(unittest.TestCase):
    def test_snapshot_planner_default_is_exact_and_unknown_policy_refuses(self):
        text = 'unmodified source text\n'
        self.assertIsNone(factory.selected_snapshot_planner_policy({}))
        self.assertEqual(factory.render_snapshot_planner_policy(text, None), text)
        for value in ('full_snapshot_no_jit_v2', '', False, 1, [], {}):
            with self.subTest(value=value), self.assertRaisesRegex(ValueError, 'unknown_snapshot_planner_policy'):
                factory.selected_snapshot_planner_policy({'snapshot_planner_policy': value})

    def test_snapshot_planner_only_rewrites_the_exact_capture_prefix(self):
        before = '''    return """SET LOCAL enable_mergejoin=off;
SET LOCAL enable_nestloop=off;
SET LOCAL enable_hashjoin=on;
LOCK TABLE public.tasks,public.wallet_funding_requests IN ACCESS SHARE MODE;'''
        original = 'def capture_sql(schema):\n' + before + '\nFULL_PROJECTION_UNCHANGED\n'
        rendered = factory.render_snapshot_planner_policy(original, factory.SNAPSHOT_PLANNER_POLICY)
        self.assertEqual(rendered.replace('SET LOCAL jit=off;\n', '', 1), original)
        self.assertEqual(rendered.count('SET LOCAL jit=off;'), 1)
        self.assertEqual(factory.render_snapshot_planner_policy(rendered, factory.SNAPSHOT_PLANNER_POLICY), rendered)
        for changed in (original.replace('enable_hashjoin=on', 'enable_hashjoin=off'), original + original):
            with self.subTest(changed=changed), self.assertRaisesRegex(ValueError, 'pinned_rewrite_fragment_changed'):
                factory.render_snapshot_planner_policy(changed, factory.SNAPSHOT_PLANNER_POLICY)

    def test_reviewed_rewrite_accepts_only_the_two_exact_reviewed_forms(self):
        self.assertEqual(factory.reviewed_rewrite('old', 'old', 'new'), 'new')
        self.assertEqual(factory.reviewed_rewrite('new', 'old', 'new'), 'new')
        for value in ('changed', 'old old', 'new new'):
            with self.subTest(value=value), self.assertRaises(ValueError):
                factory.reviewed_rewrite(value, 'old', 'new')

    def test_simultaneous_role_rebinding_does_not_rebind_its_own_output(self):
        self.assertEqual(factory.substitute('old-parent current-app', {
            'old-parent': 'current-app', 'current-app': 'new-app'}), 'current-app new-app')

    def test_duplicate_keys_and_nonfinite_inputs_are_rejected(self):
        for raw in ('{"request_id":"a","request_id":"b"}', '{"growth":NaN}'):
            with self.subTest(raw=raw), self.assertRaises(ValueError):
                factory.decode(raw)

    def test_numeric_bindings_preserve_hex_digests_and_identifier_substrings(self):
        text = 'count != 3756; ports="56120|56124"; digest="a3756b"; field3756=1'
        self.assertEqual(factory.rebind_text(text, {}, {3756:3757,56120:56220,56124:56224}),
                         'count != 3757; ports="56220|56224"; digest="a3756b"; field3756=1')

    def test_default_cli_is_inert_without_reading_sources(self):
        output = io.StringIO()
        with patch('sys.argv', ['release_source_factory.py']), \
                patch.object(factory, 'read', side_effect=AssertionError('default must not read')), \
                contextlib.redirect_stdout(output):
            factory.main()
        self.assertEqual(json.loads(output.getvalue()), {'status': 'INERT_NO_INPUT_NO_ACTION'})


@unittest.skipUnless((TEMPLATES/'SOURCE-GENERATION-RECEIPT.json').is_file()
                     and (CURRENT/'APP-BUILD-CLOSED-R01.json').is_file()
                     and (CURRENT/'FRESH-BASELINE-REFS-R01.json').is_file(),
                     'pinned local text library and current read-only build references are required')
class FrozenLibraryRebindingTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.template_receipt = json.loads((TEMPLATES/'SOURCE-GENERATION-RECEIPT.json').read_bytes())
        cls.original = {name:(TEMPLATES/name).read_text() for name in cls.template_receipt['sources']}
        cls.closed = json.loads((CURRENT/'APP-BUILD-CLOSED-R01.json').read_bytes())
        cls.fresh = json.loads((CURRENT/'FRESH-BASELINE-REFS-R01.json').read_bytes())

    def setUp(self):
        self.docs = {}
        self.config = dict(schema=1, request_id=self.fresh['request_id'], execution=False,
            new_backups=0, production_db_copies=0, phase='image-seeder',
            stage='/root/harnes-release-737674df-'+'1'*32,
            case_scopes={case:'harnes-qual-737674df-'+str(i+2)*32
                         for i,case in enumerate(factory.CASES)},
            port_base=56120, deployment_source='a'*40,
            template_directory=str(TEMPLATES),
            template_receipt={'path':str(TEMPLATES/'SOURCE-GENERATION-RECEIPT.json'),
                              'sha256':factory.TEMPLATE_RECEIPT_SHA},
            actual_artifact_refs=copy.deepcopy(self.closed['artifact_refs']),
            baseline=copy.deepcopy(self.fresh['refs']['BASELINE.json']),
            service_caps=copy.deepcopy(self.fresh['refs']['SERVICE-CAPS.json']),
            image_config=copy.deepcopy(self.fresh['refs']['CURRENT-API-IMAGE-CONFIG.private.json']),
            approved_image_config_sha256=self.fresh['api_image_config_canonical_sha256'],
            runtime_base=self.fresh['runtime_base'], approved_runtime_base=self.fresh['runtime_base'],
            runtime_policy_sha256=factory.sha(Path(policy.__file__).read_bytes()))

    def replace_document(self, key, value, artifact=False):
        raw = factory.canonical(value)
        path = '/synthetic/'+key
        self.docs[path] = (raw, copy.deepcopy(value))
        row = {'path':path, 'sha256':factory.sha(raw)}
        if artifact:
            self.config['actual_artifact_refs'][key] = row
        else:
            self.config[key] = row
        return row

    def render(self):
        original_reference = factory.reference
        def reference(row, expected=None):
            if row['path'] in self.docs:
                raw, value = self.docs[row['path']]
                self.assertEqual(factory.sha(raw), row['sha256'])
                if expected is not None:
                    self.assertEqual(expected, row['sha256'])
                return raw, copy.deepcopy(value)
            return original_reference(row, expected)
        with patch.object(factory, 'reference', side_effect=reference):
            return factory.prepare(self.config)

    def test_actual39_roles_artifacts_and_source_only_boundary(self):
        before = {name:factory.sha(text.encode()) for name,text in self.original.items()}
        # Rendering must never execute any generated or historical source module.
        with patch('builtins.exec', side_effect=AssertionError('no source execution')):
            out, report = self.render()
        self.assertEqual(len(out), 39)
        self.assertEqual(len(report['qualification_source_closure']), 19)
        binding = factory.constants(out['operator-r01/release_binding.py'])
        self.assertEqual(binding['OLD_SOURCE'], self.fresh['live_source'])
        self.assertEqual(binding['OLD_CID'], self.fresh['live_cid'])
        self.assertEqual(binding['OLD_PID'], self.fresh['live_pid'])
        self.assertEqual(binding['CANDIDATE_SOURCE'], self.closed['application_source'])
        self.assertEqual(binding['CANDIDATE_ELF_SHA256'], self.closed['binary_sha256'])
        self.assertEqual(binding['DEPLOYMENT_SOURCE'], 'a'*40)
        self.assertNotEqual(binding['CANDIDATE_SOURCE'], binding['DEPLOYMENT_SOURCE'])
        for name,row in self.config['actual_artifact_refs'].items():
            self.assertEqual(out['artifacts/'+name].encode(), Path(row['path']).read_bytes())
        self.assertEqual(before, {name:factory.sha((TEMPLATES/name).read_bytes()) for name in before})
        self.assertEqual(report['status'], 'SOURCE_ONLY_NOT_RUNTIME_QUALIFIED')
        self.assertEqual(report['current_baseline_ref'], self.config['baseline'])
        self.assertEqual(report['current_runtime_identity']['source'], self.fresh['live_source'])
        for key in ('execution','approvals','operation_nonces','database_creations','network','production_changes'):
            self.assertEqual(report[key], 0)
        self.assertIn('productSource       = "'+self.closed['application_source']+'"', out['seeder/main.go'])

    def test_snapshot_planner_opt_in_changes_only_planner_and_normal_bundle_bindings(self):
        original, original_report = self.render()
        self.assertNotIn('snapshot_planner_policy', original_report)
        self.assertNotIn('SET LOCAL jit=off;', original['operator-r01/protection.py'])
        self.config['snapshot_planner_policy'] = factory.SNAPSHOT_PLANNER_POLICY
        with patch('builtins.exec', side_effect=AssertionError('source rendering executes no code')):
            out, report = self.render()
        self.assertEqual(out['operator-r01/protection.py'].replace('SET LOCAL jit=off;\n', '', 1),
                         original['operator-r01/protection.py'])
        changed = {name for name in out if out[name] != original[name]}
        self.assertEqual(changed, {'operator-r01/protection.py', 'qualifier-r05/qualifier_binding.py',
                                  'production-r01/production_binding.py', 'binding.json'})
        bundle = factory.sha(factory.canonical({name:factory.sha(out['operator-r01/'+name].encode())
                                               for name in factory.OPS}))
        self.assertEqual(report['operator_bundle_sha256'], bundle)
        self.assertNotEqual(bundle, original_report['operator_bundle_sha256'])
        self.assertEqual(factory.constants(out['qualifier-r05/qualifier_binding.py'])['OPERATOR_BUNDLE'], bundle)
        self.assertEqual(factory.constants(out['production-r01/production_binding.py'])['OPERATOR_BUNDLE_SHA256'], bundle)
        self.assertEqual(json.loads(out['binding.json'])['bundle'], bundle)
        self.assertEqual(report['qualification_source_closure']['operator-r01/protection.py'],
                         factory.sha(out['operator-r01/protection.py'].encode()))
        self.assertEqual(report['snapshot_planner_policy'], factory.SNAPSHOT_PLANNER_POLICY)
        self.assertFalse(report['snapshot_planner_policy_runtime_qualified'])
        self.assertIn('prior failure cause not proven', report['snapshot_planner_policy_scope'])
        self.assertEqual(report['status'], 'SOURCE_ONLY_NOT_RUNTIME_QUALIFIED')
        self.config.pop('snapshot_planner_policy')
        self.assertEqual(self.render(), (original, original_report))

    def test_unknown_snapshot_planner_policy_is_rejected_before_rendering(self):
        self.config['snapshot_planner_policy'] = 'unknown'
        with patch.object(factory, 'load_templates', side_effect=AssertionError('must reject before reading template')):
            with self.assertRaisesRegex(ValueError, 'unknown_snapshot_planner_policy'):
                self.render()

    def test_opted_in_recovery_adds_fresh_actual_fifth_case_inside_same39_file_closure(self):
        self.config.update(new_writer_incident_recovery=factory.INCIDENT_RECOVERY_CONTRACT,
            incident_recovery_policy_sha256=factory.sha(Path(factory.incident_recovery.__file__).read_bytes()))
        self.config['case_scopes']['queue-incident-new-writer']='harnes-qual-737674df-'+'6'*32
        with patch('builtins.exec', side_effect=AssertionError('rendering executes no source')):
            out, report = self.render()
        self.assertEqual(len(out),39)
        self.assertEqual(len(report['qualification_source_closure']),19)
        plan=json.loads(out['templates-r09/FOUR-CASE-PLAN-R09.json'])
        self.assertEqual([row['case'] for row in plan['cases']],list(factory.selected_cases(self.config)))
        self.assertEqual(plan['cases'][-1]['api_port'],56136)
        self.assertEqual(plan['cases'][-1]['bridge_port'],56139)
        self.assertEqual(report['incident_recovery_policy_sha256'],self.config['incident_recovery_policy_sha256'])
        text=out['operator-r01/cutover_driver.py']
        self.assertIn("'actual_queue_incident_new_writer_qualification_required'",text)
        self.assertIn("'only_unexpired_current_queue_incident_is_qualified'",text)
        self.assertIn("'recover-resume-current-new'",text)
        self.assertEqual(text.count("durable(self.j.path/'FAILED.json'"),1)
        self.assertIn("postwarm_queue_incident_new_writer_qualified=True",out['case-runner-r09/case_chain.py'])
        self.assertIn("if c=='queue-incident-new-writer'",out['templates-r09/verify_aggregate.py'])
        harness_tree=ast.parse(out['qualifier-r05/harness.py'])
        constructor=next(fn for cls in harness_tree.body if isinstance(cls,ast.ClassDef) and cls.name=='Harness'
                         for fn in cls.body if isinstance(fn,ast.FunctionDef) and fn.name=='__init__')
        port_admission=next(node for node in constructor.body if isinstance(node,ast.Expr)
            and isinstance(node.value,ast.Call) and len(node.value.args)==2
            and isinstance(node.value.args[1],ast.Constant)
            and node.value.args[1].value=='exact CB4DCC isolated port group')
        def need_ports(ok,label):
            if not ok:raise ValueError(label)
        for index in range(6):
            start=self.config['port_base']+4*index
            namespace=dict(ports=list(range(start,start+4)),need=need_ports)
            statement=compile(ast.Module(body=[port_admission],type_ignores=[]),'<pure-rendered-Harness-port-admission>','exec')
            if index<5:exec(statement,namespace)
            else:
                with self.assertRaisesRegex(ValueError,'exact CB4DCC isolated port group'):exec(statement,namespace)
        stub_tree=ast.parse(out['qualifier-r05/supplier_stub.py'])
        stub_main=next(node for node in stub_tree.body if isinstance(node,ast.FunctionDef) and node.name=='main')
        supplier_admission=next(node for node in stub_main.body if isinstance(node,ast.If)
            and any(isinstance(child,ast.Constant) and child.value=='bounded fixture nonce/port required'
                    for child in ast.walk(node)))
        for index in range(6):
            namespace=dict(args=types.SimpleNamespace(nonce='1'*32,port=self.config['port_base']+4*index+1),
                root=Path('/root/synthetic-'+'1'*32),re=re)
            statement=compile(ast.Module(body=[supplier_admission],type_ignores=[]),'<pure-rendered-supplier-port-admission>','exec')
            if index<5:exec(statement,namespace)
            else:
                with self.assertRaisesRegex(SystemExit,'bounded fixture nonce/port required'):exec(statement,namespace)
        create_tree=ast.parse(out['production-r01/CREATE-ONLY.py'])
        required_labels={'full_current_qualification_required','actual_queue_incident_new_writer_qualification_required'}
        admission=[node for node in ast.walk(create_tree) if isinstance(node,ast.Expr)
            and isinstance(node.value,ast.Call) and isinstance(node.value.func,ast.Name)
            and node.value.func.id=='need' and len(node.value.args)==2
            and isinstance(node.value.args[1],ast.Constant) and node.value.args[1].value in required_labels]
        self.assertEqual(len(admission),2)
        def require(ok,label):
            if not ok:raise ValueError(label)
        q=dict(request_id='new-request',source='new-source',old_source='old-source',domain='synthetic',
            paid=0,new_backups=0,production_DBcopies=0,cases={name:{} for name in factory.selected_cases(self.config)},
            prestart_current_DB_recovery_qualified=True,poststart_no_old_restart_qualified=True,
            unknown_ACK_no_repeat_qualified=True,postwarm_queue_incident_new_writer_qualified=True,
            incident_recovery_policy_sha256=self.config['incident_recovery_policy_sha256'])
        for mutation in ('none','four_only','missing_postwarm','changed_policy'):
            with self.subTest(pure_create_admission=mutation):
                value=copy.deepcopy(q)
                if mutation=='four_only':value['cases'].pop('queue-incident-new-writer')
                if mutation=='missing_postwarm':value['postwarm_queue_incident_new_writer_qualified']=False
                if mutation=='changed_policy':value['incident_recovery_policy_sha256']='0'*64
                namespace=dict(q=value,REQUEST='new-request',SOURCE='new-source',
                    binding=types.SimpleNamespace(OLD_SOURCE='old-source'),need=require)
                executable=compile(ast.Module(body=admission,type_ignores=[]),'<pure-create-qualification-only>','exec')
                if mutation=='none':exec(executable,namespace)
                else:
                    with self.assertRaises(ValueError):exec(executable,namespace)
        fn=next(node for node in ast.parse(out['case-runner-r09/case_chain.py']).body
                if isinstance(node,ast.FunctionDef) and node.name=='close_or_finish')
        finishing=next(node for node in fn.body if isinstance(node,ast.If)
                       and isinstance(node.test,ast.Name) and node.test.id=='finishing')
        route=next(node for node in finishing.body if isinstance(node,ast.If))
        for case in ('prestart-recovery','queue-incident-new-writer'):
            with self.subTest(finish_original_result=case):
                def no_close_result(*_):
                    self.fail('self-closed recovery case must not read nonexistent CLOSE.stdout or resume again')
                namespace=dict(case=case,cfg={'root':'/new-synthetic','driver_nonce':'same-original-nonce'},
                    out=Path('/no-actual-directory'),private_json=no_close_result)
                exec(compile(ast.Module(body=[route],type_ignores=[]),'<pure-finish-result-route>','exec'),namespace)
                self.assertEqual(namespace['result'],'/new-synthetic/FAULT-RESULT-same-original-nonce.json')

    def test_opted_in_recovery_adds_only_the_exact_fifth_seeder_supplier_port(self):
        original, _ = self.render()
        source = original['seeder/main.go']
        # This deliberately recognizes only the finite anchored decimal-port
        # grammar, not arbitrary Go/Python regular-expression equivalence.
        def admitted_ports(text):
            patterns = re.findall(r'regexp\.MustCompile\(`(\^\([0-9|]+\)\$)`\)\.MatchString\(base\.Port\(\)\)', text)
            self.assertEqual(len(patterns), 1)
            pattern = patterns[0]
            values = pattern[2:-2].split('|')
            self.assertTrue(values and all(re.fullmatch('[1-9][0-9]{0,4}', value) for value in values))
            self.assertEqual(len(values), len(set(values)))
            ports = {int(value) for value in values}
            self.assertTrue(all(1 <= value <= 65535 for value in ports))
            self.assertEqual(pattern, '^('+'|'.join(values)+')$')
            for port in range(1, 65536):
                self.assertEqual(re.fullmatch(pattern, str(port)) is not None, port in ports)
            for invalid in ('0', '65536', '056121', '56121x', '', 'localhost:56121'):
                self.assertIsNone(re.fullmatch(pattern, invalid))
            return pattern, ports
        original_pattern, original_ports = admitted_ports(source)
        self.assertEqual(original_ports, {56121, 56125, 56129, 56133})
        self.config.update(new_writer_incident_recovery=factory.INCIDENT_RECOVERY_CONTRACT,
            incident_recovery_policy_sha256=factory.sha(Path(factory.incident_recovery.__file__).read_bytes()))
        self.config['case_scopes']['queue-incident-new-writer'] = 'harnes-qual-737674df-'+'6'*32
        out, report = self.render()
        current_pattern, current_ports = admitted_ports(out['seeder/main.go'])
        self.assertEqual(current_ports, {56121, 56125, 56129, 56133, 56137})
        self.assertEqual(out['seeder/main.go'].replace(current_pattern, original_pattern, 1), source)
        self.assertEqual(report['sources']['seeder/main.go'], factory.sha(out['seeder/main.go'].encode()))
        self.config.pop('new_writer_incident_recovery')
        self.config.pop('incident_recovery_policy_sha256')
        self.config['case_scopes'].pop('queue-incident-new-writer')
        self.assertEqual(self.render()[0]['seeder/main.go'], source)

    def test_opted_in_policy_requires_exact_source_binding_and_new_distinct_scope(self):
        self.config.update(new_writer_incident_recovery=factory.INCIDENT_RECOVERY_CONTRACT,
            incident_recovery_policy_sha256='0'*64)
        self.config['case_scopes']['queue-incident-new-writer']='harnes-qual-737674df-'+'6'*32
        with self.assertRaisesRegex(ValueError,'explicit_current_incident_recovery_source_hash_required'):
            self.render()
        self.config['port_base']=64980
        factory.validate_config(self.config)
        self.config['port_base']=64981
        with self.assertRaisesRegex(ValueError,'bounded_case_ports_required'):
            factory.validate_config(self.config)
        del self.config['new_writer_incident_recovery']
        self.config['case_scopes'].pop('queue-incident-new-writer')
        self.config['port_base']=64985
        factory.validate_config(self.config)

    def test_current505_template_pin_checks39_original_hashes_without_loading_a_driver(self):
        path=CURRENT/'stage2-whole-sources-r02'
        if not (path/'SOURCE-GENERATION-RECEIPT.json').is_file():
            self.skipTest('current reviewed template text unavailable')
        config=dict(request_id='11111111-2222-4333-8444-555555555555',template_directory=str(path),template_receipt={
            'path':str(path/'SOURCE-GENERATION-RECEIPT.json'),
            'sha256':factory.CURRENT_TEMPLATE_RECEIPT_SHA})
        with patch('builtins.exec',side_effect=AssertionError('text library not executed')):
            files,receipt=factory.load_templates(config)
            rendered=factory.incident_recovery.render_driver(files['operator-r01/cutover_driver.py'],
                Path(factory.incident_recovery.__file__).read_text(),'d'*64)
            wrapped=factory.incident_recovery.render_fault_wrapper(files['qualifier-r05/fault_wrapper.py'])
        self.assertEqual(len(files),39)
        self.assertEqual(receipt['app_source'],'50512fcc47bfd9ea54fc6fde632113e2b2c584b6')
        self.assertIn('recover_verified_new_writer_incident',rendered)
        self.assertIn('actual_queue_rejected',wrapped)

    def test_fresh_whole_phase_has_new_image_and_seeder_bindings(self):
        first, _ = self.render()
        self.config.update(phase='whole', candidate_image='sha256:'+'6'*64,
            seeder={'source_sha256':factory.sha(first['seeder/main.go'].encode()),
                    'sha256':'f'*64, 'bytes':777777})
        out, report = self.render()
        qb = factory.constants(out['qualifier-r05/qualifier_binding.py'])
        pb = factory.constants(out['production-r01/production_binding.py'])
        self.assertFalse(qb['TEMPLATE_UNARMED'])
        self.assertEqual(qb['CANDIDATE_IMAGE'], self.config['candidate_image'])
        self.assertEqual(qb['SEEDER_SHA256'], 'f'*64)
        self.assertEqual(pb['OLD_IMAGE'], self.fresh['api_image'])
        self.assertNotEqual(qb['CANDIDATE_IMAGE'], pb['OLD_IMAGE'])
        self.assertEqual(qb['OPERATOR_BUNDLE'], report['operator_bundle_sha256'])
        self.assertEqual(qb['PRODUCTION_RESOURCE_EVIDENCE_SHA256'], factory.sha(out['service-caps.json'].encode()))
        self.assertIn("binding.OLD_SOURCE != '"+self.fresh['live_source']+"'", out['production-r01/production_binding.py'])
        # Evaluate only the new bindings' pure readiness predicates, never an operator entry.
        rb = factory.constants(out['operator-r01/release_binding.py'])
        for path,name,values in [('qualifier-r05/qualifier_binding.py','require_complete_binding',qb),
                                 ('production-r01/production_binding.py','require_ready',pb)]:
            fn = next(n for n in ast.parse(out[path]).body if isinstance(n,ast.FunctionDef) and n.name == name)
            namespace = dict(values, re=re, binding=types.SimpleNamespace(**rb))
            exec(compile(ast.Module(body=[fn],type_ignores=[]),'<new-pure-binding>', 'exec'), namespace)
            if name == 'require_ready':
                namespace[name]('image')
                namespace[name]('createonly')
            else:
                namespace[name]()
        plan = json.loads(out['templates-r09/FOUR-CASE-PLAN-R09.json'])
        self.assertEqual([r['api_port'] for r in plan['cases']], [56120,56124,56128,56132])
        self.assertTrue(all(r['nonce'] is r['expiry'] is r['accounts'] is None for r in plan['cases']))
        for name,text in out.items():
            if not name.startswith('artifacts/'):
                self.assertNotIn(self.template_receipt['request_id'], text)

    def test_scope_is_input_bound_without_a_special_request_global(self):
        request = '11111111-2222-4333-8444-555555555555'
        self.config.update(request_id=request, stage='/root/harnes-release-11111111-'+'7'*32,
            case_scopes={case:'harnes-qual-11111111-'+str(i+2)*32
                         for i,case in enumerate(factory.CASES)})
        baseline = json.loads(Path(self.config['baseline']['path']).read_bytes())
        baseline['request_id'] = request
        self.replace_document('baseline', baseline)
        out, report = self.render()
        self.assertEqual(report['request_id'], request)
        self.assertIn(request, out['operator-r01/release_binding.py'])

    def test_log_configuration_and_metadata_use_actual_facts_without_weaker_checks(self):
        out, _ = self.render()
        self.assertNotIn("host['LogConfig'] = {'Type': 'json-file', 'Config': {}}", out['qualifier-r05/harness.py'])
        self.assertIn("host['LogConfig'] = "+repr(self.fresh['api_log_config']), out['qualifier-r05/harness.py'])
        old_fn = next(n for n in ast.parse(self.original['operator-r01/cutover_driver.py']).body
                      if isinstance(n, ast.FunctionDef) and n.name == 'paired_configuration')
        new_fn = next(n for n in ast.parse(out['operator-r01/cutover_driver.py']).body
                      if isinstance(n, ast.FunctionDef) and n.name == 'paired_configuration')
        need_calls = lambda fn:[ast.dump(n, include_attributes=False) for n in ast.walk(fn)
                               if isinstance(n,ast.Call) and isinstance(n.func,ast.Name) and n.func.id == 'need']
        self.assertEqual(need_calls(old_fn), need_calls(new_fn))
        namespace = {'need':factory.need, 'bounded_api_host_config':policy.bounded_api_host_config,
                     'mounts_signature':lambda actor:actor['Mounts']}
        # Only the newly rendered, pure comparison function is evaluated with synthetic dictionaries.
        exec(compile(ast.Module(body=[new_fn], type_ignores=[]), '<new-pure-comparison>', 'exec'), namespace)
        old = {'Config':{'Image':'old'}, 'HostConfig':policy.bounded_api_host_config({'Memory':128}), 'Mounts':[]}
        candidate = copy.deepcopy(old)
        candidate['Config']['Image'] = 'new'
        context = {'runtime':{'candidate':{}}}
        self.assertFalse(namespace['paired_configuration'](context, old, candidate)['raw_prestart_Config_HostConfig_equal'])
        candidate['Config'] = copy.deepcopy(old['Config'])
        self.assertTrue(namespace['paired_configuration'](context, old, candidate)['raw_prestart_Config_HostConfig_equal'])
        candidate['Config']['Image'] = 'new'
        old['HostConfig']['LogConfig'] = {'Type':'json-file','Config':{}}
        self.assertFalse(namespace['paired_configuration'](context, old, candidate)['raw_prestart_Config_HostConfig_equal'])
        candidate['HostConfig']['Memory'] = 256
        with self.assertRaisesRegex(ValueError, 'not_cloned_exactly'):
            namespace['paired_configuration'](context, old, candidate)

    def test_resource_mount_and_log_fact_changes_fail_closed(self):
        for change in ('space','mounts','logs','service'):
            with self.subTest(change=change):
                baseline = json.loads(Path(self.fresh['refs']['BASELINE.json']['path']).read_bytes())
                if change == 'space': baseline['live']['available'] = 3<<30
                if change == 'mounts': baseline['services']['api']['mounts_full_entries'][0]['Mode'] = 'changed'
                if change == 'logs': baseline['live']['api_log_config'] = {'Type':'json-file','Config':{}}
                if change == 'service': baseline['services']['api']['config_sha256'] = '0'*64
                self.replace_document('baseline', baseline)
                with self.assertRaises(ValueError): self.render()

    def test_original_frontend_origin_and_protected_application_sources_cannot_be_relabelled(self):
        build = json.loads(Path(self.closed['artifact_refs']['BUILD-CLOSURE.json']['path']).read_bytes())
        build['frontend_reuse_source'] = self.fresh['live_source']
        self.replace_document('BUILD-CLOSURE.json', build, artifact=True)
        with self.assertRaisesRegex(ValueError, 'reuse_provenance'):
            self.render()
        build = json.loads(Path(self.closed['artifact_refs']['BUILD-CLOSURE.json']['path']).read_bytes())
        manifest = json.loads(Path(self.closed['artifact_refs']['SOURCE-MANIFEST.json']['path']).read_bytes())
        next(r for r in manifest['tracked_files'] if r['path'] == 'model/user.go')['sha256'] = '0'*64
        ref = self.replace_document('SOURCE-MANIFEST.json', manifest, artifact=True)
        build['source_manifest_sha256'] = ref['sha256']
        self.replace_document('BUILD-CLOSURE.json', build, artifact=True)
        with self.assertRaisesRegex(ValueError, 'protected_app_source_changed'):
            self.render()

    def test_old_image_bad_seeder_and_incomplete_artifacts_are_rejected(self):
        self.config.update(phase='whole', candidate_image=self.fresh['api_image'])
        with self.assertRaisesRegex(ValueError, 'new_actual_candidate_image'):
            self.render()
        self.config['candidate_image'] = 'sha256:'+'6'*64
        self.config['seeder'] = {'source_sha256':'0'*64,'sha256':'f'*64,'bytes':123}
        with self.assertRaisesRegex(ValueError, 'new_namespace_seeder'):
            self.render()
        self.config['actual_artifact_refs'].pop('FRONTEND-BASELINE.json')
        with self.assertRaisesRegex(ValueError, 'five_actual_normal'):
            self.render()


FIVE_CASE_LIBRARY = EVIDENCE / 'h3-settlement-20261224-f192ce74/stage8-whole-sources-r07'


@unittest.skipUnless((FIVE_CASE_LIBRARY/'SOURCE-GENERATION-RECEIPT.json').is_file(),
                     'reviewed five-case text library required')
class InheritedFiveCaseLibraryTests(unittest.TestCase):
    def test_disappearing_procfs_identity_accepts_only_actual_absence(self):
        original,_=factory.load_templates(self.config())
        before=original['operator-r01/runtime_io.py']
        text=factory.render_process_disappearance(before)
        self.assertEqual(text.replace('except (FileNotFoundError, ProcessLookupError):',
                                     'except FileNotFoundError:'),before)
        self.assertEqual(factory.render_process_disappearance(text),text)
        tree=ast.parse(text)
        node=next(n for n in tree.body if isinstance(n,ast.FunctionDef) and n.name=='proc_identity')
        namespace={'Path':Path}
        exec(compile(ast.Module(body=[node],type_ignores=[]),'proc_identity-test','exec'),namespace)
        for error in (FileNotFoundError(),ProcessLookupError()):
            with patch.object(Path,'read_text',side_effect=error):
                self.assertIsNone(namespace['proc_identity'](12345))
        with patch.object(Path,'read_text',side_effect=PermissionError()):
            with self.assertRaises(PermissionError):namespace['proc_identity'](12345)

    def config(self):
        request = '11111111-2222-4333-8444-555555555555'
        return dict(schema=1, request_id=request, execution=False, new_backups=0,
            production_db_copies=0, phase='image-seeder',
            stage='/root/harnes-release-11111111-'+'1'*32,
            case_scopes={case:'harnes-qual-11111111-'+str(i+2)*32
                         for i,case in enumerate(factory.CASES+('queue-incident-new-writer',))},
            port_base=59000, deployment_source='a'*40,
            template_directory=str(FIVE_CASE_LIBRARY),
            template_receipt={'path':str(FIVE_CASE_LIBRARY/'SOURCE-GENERATION-RECEIPT.json'),
                              'sha256':factory.FIVE_CASE_TEMPLATE_RECEIPT_SHA},
            actual_artifact_refs={name:{'path':'/synthetic/'+name,'sha256':'b'*64}
                                  for name in factory.ARTIFACTS},
            new_writer_incident_recovery=factory.INCIDENT_RECOVERY_CONTRACT,
            incident_recovery_policy_sha256=factory.sha(Path(factory.incident_recovery.__file__).read_bytes()),
            snapshot_planner_policy=factory.SNAPSHOT_PLANNER_POLICY,
            runtime_policy_sha256=factory.sha(Path(policy.__file__).read_bytes()),
            runtime_base='sha256:'+'c'*64, approved_runtime_base='sha256:'+'c'*64,
            image_config={'path':'/synthetic/image-config','sha256':'b'*64},
            baseline={'path':'/synthetic/baseline','sha256':'b'*64},
            service_caps={'path':'/synthetic/service-caps','sha256':'b'*64})

    def test_reviewed_library_requires_existing_recovery_policy_and_never_executes_it(self):
        config=self.config()
        with patch('builtins.exec', side_effect=AssertionError('historical text must not execute')):
            original,receipt=factory.load_templates(config)
        self.assertEqual(len(original),39)
        self.assertEqual(receipt['app_source'],'63f3675a3fa3841bd3f2d508acd0c1e40355f8c6')
        config.pop('new_writer_incident_recovery')
        with self.assertRaisesRegex(ValueError,'five_case_policy_must_remain_enabled'):
            factory.load_templates(config)

    def test_inherited_five_cases_rebind_all_ports_without_duplicate_recovery(self):
        config=self.config()
        original,receipt=factory.load_templates(config)
        old_build=json.loads(original['artifacts/BUILD-CLOSURE.json'])
        base_ref=receipt['current_baseline_ref']
        baseline=json.loads(Path(base_ref['path']).read_bytes())
        image=json.loads(Path(receipt['current_image_config_ref']['path']).read_bytes())
        old=dict(source=receipt['app_source'],version=old_build['version'],cid='d'*64,
                 pid=222222,birth=333333,elf=old_build['artifact_sha256'],
                 image=receipt['candidate_image'],log_config=policy.bounded_api_host_config({})['LogConfig'])
        image['Labels']['org.opencontainers.image.revision']=old['source']
        config['approved_image_config_sha256']=policy.image_config_sha256(image)
        caps=json.loads(original['service-caps.json'])
        baseline['request_id']=config['request_id']
        baseline['live'].update(cid=old['cid'],pid=old['pid'],birth=old['birth'],source=old['source'])
        app=dict(source='e'*40,version='new-synthetic-version',elf='f'*64,bytes=123456,
                 count=old_build['source_tracked_count']+1,main='a'*64,
                 frontend_count=old_build['frontend_files'],changed_files=[])
        original_reference=factory.reference
        def reference(row,expected=None):
            if row['path']=='/synthetic/image-config':
                return factory.canonical(image),copy.deepcopy(image)
            if row['path'].startswith('/synthetic/'):
                return b'{}',{}
            return original_reference(row,expected)
        # These two pure qualification inputs are synthetic stubs. This test
        # qualifies source rendering only, never an application or live baseline.
        with patch.object(factory,'reference',side_effect=reference), \
                patch.object(factory,'application_build',return_value=app), \
                patch.object(factory,'fresh_baseline',return_value=(factory.canonical(baseline).decode(),baseline,caps,old)), \
                patch('builtins.exec',side_effect=AssertionError('no generated code executes')):
            out,report=factory.prepare(config)
        plan=json.loads(out['templates-r09/FOUR-CASE-PLAN-R09.json'])
        self.assertEqual([r['case'] for r in plan['cases']],list(factory.selected_cases(config)))
        self.assertEqual([r['api_port'] for r in plan['cases']],[59000,59004,59008,59012,59016])
        self.assertEqual(len(out),39)
        self.assertEqual(out['operator-r01/cutover_driver.py'].count('def recover_verified_new_writer_incident('),1)
        self.assertEqual(out['operator-r01/cutover_driver.py'].count('INCIDENT_RECOVERY_POLICY_SHA256 = '),1)
        self.assertIn('^(59001|59005|59009|59013|59017)$',out['seeder/main.go'])
        self.assertIn('ports[0] in (59000,59004,59008,59012,59016)',out['qualifier-r05/harness.py'])
        for name,text in out.items():
            if name.startswith('artifacts/'):
                continue
            self.assertNotIn(receipt['request_id'],text)
            self.assertNotIn('58216',text)
            self.assertNotIn('58217',text)
        self.assertEqual(report['planned_qualification_cases'],list(factory.selected_cases(config)))
        self.assertEqual(report['execution'],0)

    def test_recovery_allocation_is_explicit_finite_and_keeps_outer_deadlines(self):
        original,_ = factory.load_templates(self.config())
        same = dict(original)
        factory.render_recovery_allocation(same, None)
        self.assertEqual(same, original)
        out = dict(original)
        factory.render_recovery_allocation(out, factory.RECOVERY_ALLOCATION_POLICY)
        changed = {name for name in out if out[name] != original[name]}
        self.assertEqual(changed, {'templates-r09/PREPARE-INPUT.UNARMED.template.json',
            'templates-r09/verify_aggregate.py','case-runner-r09/case_chain.py',
            'production-r01/PRODUCER.py'})
        template=json.loads(out['templates-r09/PREPARE-INPUT.UNARMED.template.json'])
        self.assertEqual(template['driver_timing']['recovery_reserve_ms'],8000)
        self.assertEqual(template['driver_recovery']['maximum_ms'],8000)
        self.assertEqual(template['driver_timing']['hold_ms'],11000)
        self.assertEqual(template['driver_timing']['client_budget_ms'],12000)
        self.assertEqual(template['driver_timing']['resume_margin_ms'],750)
        self.assertEqual(template['driver_timing']['qualified_forward_remaining_ms'],6500)
        # Reserve consumes admission time before STOP; it does not grant a
        # longer overall hold or weaken the authoritative recovery algorithm.
        self.assertLess(8000+750,11000)
        self.assertEqual(out['operator-r01/cutover_driver.py'],original['operator-r01/cutover_driver.py'])
        self.assertEqual(out['operator-r01/runtime_io.py'],original['operator-r01/runtime_io.py'])
        self.assertEqual(out['operator-r01/protection.py'],original['operator-r01/protection.py'])
        for name in changed:
            if name.endswith('.py'):
                compile(out[name],name,'exec')
        with self.assertRaisesRegex(ValueError,'unknown_recovery_allocation_policy'):
            factory.render_recovery_allocation(dict(original),'unbounded')
        damaged=dict(original)
        damaged['production-r01/PRODUCER.py'] += '\n# 7500\n'
        with self.assertRaisesRegex(ValueError,'recovery_allocation_fragment_count'):
            factory.render_recovery_allocation(damaged,factory.RECOVERY_ALLOCATION_POLICY)


if __name__ == '__main__':
    unittest.main()
