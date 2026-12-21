"""Pure tests. Actual frozen template bytes are inputs, never imported/run."""
import ast
import contextlib
import copy
import io
import json
from pathlib import Path
import types
import unittest
from unittest.mock import patch

import runtime_storage_policy as policy
import storage_release_sources as factory


TEMPLATES = Path('/Users/kasxbls/Documents/新科技/output/diagnostics/'
                 'yc-audio30-blockers-20261220-205960a9/new-whole-sources-r02')


class StorageReleaseSourcesTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if not TEMPLATES.is_dir():
            raise unittest.SkipTest('frozen39 local template is not available')
        cls.receipt = json.loads((TEMPLATES/'SOURCE-GENERATION-RECEIPT.json').read_text())
        cls.original = {name:(TEMPLATES/name).read_text() for name in cls.receipt['sources']}
        cls.baseline = json.loads(cls.original['baseline.json'])
        cls.baseline['request_id'] = factory.REQUEST
        cls.baseline['source_observation'] = {'path':'/synthetic/new-observation','sha256':'d'*64}
        cls.baseline.pop('production_complete_normalization',None)
        cls.baseline['live'].update(used=50 << 30, available=20 << 30)
        cls.caps = json.loads(cls.original['service-caps.json'])
        cls.image_config = {'Env':['PATH=/usr/local/bin:/usr/bin:/bin'],
            'Entrypoint':['/usr/local/bin/new-api'],'Cmd':['--port','3000','--log-dir','/app/logs'],
            'WorkingDir':'/app','User':'root','StopSignal':'SIGINT',
            'ExposedPorts':{'5432/tcp':{}},'Volumes':{'/var/lib/postgresql/data':{}},
            'Labels':{'org.opencontainers.image.revision':factory.OLD_SOURCE}}
        cls.new_manifest=json.loads(cls.original['artifacts/SOURCE-MANIFEST.json'])
        cls.new_manifest.update(source='c'*40,tree='d'*40)
        logger=next(row for row in cls.new_manifest['tracked_files'] if row['path']=='common/sys_log.go')
        logger.update(sha256='b'*64,bytes=logger['bytes']+1)
        cls.new_manifest['tracked_files'].append({'path':'deploy/tools/new-logger-fixture.json',
            'kind':'file','bytes':1,'sha256':'a'*64})
        cls.new_build=json.loads(cls.original['artifacts/BUILD-CLOSURE.json'])
        cls.new_build.update(source='c'*40,version='1221.2-cccccccc-logger',artifact_sha256='f'*64,
            artifact_bytes=174462114,source_manifest_sha256=factory.sha(factory.canonical(cls.new_manifest)),
            verifiedGnuBuildID='c'*40,source_tracked_count=len(cls.new_manifest['tracked_files']),
            source_tracked_files=len(cls.new_manifest['tracked_files']))
        cls.new_build['binary_identity']['st_size']=174462114
        cls.new_build['normal_build'].update(source='c'*40,version='1221.2-cccccccc-logger')
        cls.new_build['normal_build']['command']=[v.replace(factory.TEMPLATE_APP_SOURCE,'c'*40)
            .replace('1221.1-f56a9431-avatar-audio30','1221.2-cccccccc-logger')
            for v in cls.new_build['normal_build']['command']]

    def setUp(self):
        self.baseline=copy.deepcopy(type(self).baseline)
        self.new_manifest=copy.deepcopy(type(self).new_manifest)
        self.new_build=copy.deepcopy(type(self).new_build)
        self.actual_frontend={name:json.loads(self.original['artifacts/'+name]) for name in factory.FRONTEND_ARTIFACTS}
        for item in self.actual_frontend.values():
            item['candidate_source']='c'*40
            if 'source_frontend_baseline' in item:item['source_frontend_baseline']='c'*40
        self.actual_frontend['FRONTEND-BASELINE.json']['source_tree']=self.new_manifest['tree']
        physical=self.actual_frontend['FRONTEND-PHYSICAL-IDENTITY.json']
        physical['supplements_manifest_sha256']=factory.sha(factory.canonical(self.actual_frontend['FRONTEND-MANIFEST.json']))
        physical['frontend_baseline_manifest_sha256']=factory.sha(factory.canonical(self.actual_frontend['FRONTEND-BASELINE.json']))
        self.actual_build=copy.deepcopy(self.new_build)
        for key,name in [('frontend_manifest_sha256','FRONTEND-MANIFEST.json'),
                         ('frontend_baseline_manifest_sha256','FRONTEND-BASELINE.json'),
                         ('frontend_physical_identity_sha256','FRONTEND-PHYSICAL-IDENTITY.json')]:
            self.actual_build[key]=factory.sha(factory.canonical(self.actual_frontend[name]))

    def config(self,phase='image-seeder'):
        return {'schema':1,'request_id':factory.REQUEST,'execution':False,'phase':phase,
            'new_backups':0,'production_db_copies':0,'stage':'/root/'+factory.PREFIX+'1'*32,
            'case_scopes':{case:factory.QUAL_PREFIX+str(i+2)*32 for i,case in enumerate(factory.CASES)},
            'port_base':55720,'deployment_source':'a'*40,'app_source':'c'*40,
            'elf_sha256':'f'*64,'elf_bytes':174462114,
            'source_manifest':{'path':'/synthetic/new-manifest','sha256':factory.sha(factory.canonical(self.new_manifest))},
            'build_closure':{'path':'/synthetic/new-build','sha256':factory.sha(factory.canonical(self.new_build))},
            'template_directory':str(TEMPLATES),
            'template_receipt':{'path':str(TEMPLATES/'SOURCE-GENERATION-RECEIPT.json'),
                                'sha256':factory.TEMPLATE_RECEIPT_SHA},
            'runtime_policy_sha256':factory.sha(Path(policy.__file__).read_bytes()),
            'image_config':{'path':'/synthetic/image-config','sha256':'c'*64},
            'approved_image_config_sha256':policy.image_config_sha256(self.image_config),
            'runtime_base':'sha256:'+'6'*64,'approved_runtime_base':'sha256:'+'6'*64,
            'baseline':{'path':'/synthetic/baseline','sha256':'b'*64},
            'service_caps':{'path':'/synthetic/caps','sha256':'e'*64},
            'candidate_image':'sha256:'+'7'*64}

    def prepare(self, config=None):
        config=config or self.config()
        docs={'/synthetic/image-config':self.image_config,'/synthetic/baseline':self.baseline,
              '/synthetic/caps':self.caps,'/synthetic/new-manifest':self.new_manifest,
              '/synthetic/new-build':self.new_build,'/synthetic/actual-five-build':self.actual_build}
        docs.update({'/synthetic/'+name:value for name,value in self.actual_frontend.items()})
        original_ref=factory.reference
        def reference(row,*args):
            if row['path'] in docs:
                value=copy.deepcopy(docs[row['path']])
                return factory.canonical(value),value
            return original_ref(row,*args)
        with patch.object(factory,'reference',side_effect=reference):
            return factory.prepare(config)

    def new_app_config(self):
        config=self.config()
        config.update(app_source='c'*40,elf_sha256='f'*64,elf_bytes=174462114,
            source_manifest={'path':'/synthetic/new-manifest','sha256':factory.sha(factory.canonical(self.new_manifest))},
            build_closure={'path':'/synthetic/new-build','sha256':factory.sha(factory.canonical(self.new_build))})
        return config

    def actual_five_config(self):
        config=self.config()
        refs={'SOURCE-MANIFEST.json':config.pop('source_manifest'),
              'BUILD-CLOSURE.json':{'path':'/synthetic/actual-five-build',
                  'sha256':factory.sha(factory.canonical(self.actual_build))}}
        config.pop('build_closure')
        refs.update({name:{'path':'/synthetic/'+name,'sha256':factory.sha(factory.canonical(value))}
                     for name,value in self.actual_frontend.items()})
        config['actual_artifact_refs']=refs
        return config

    def test_actual_five_normal_artifacts_are_used_byte_exact(self):
        out,report=self.prepare(self.actual_five_config())
        self.assertEqual(report['artifact_mode'],'actual_five_normal_build')
        self.assertEqual(json.loads(out['artifacts/BUILD-CLOSURE.json']),self.actual_build)
        for name,value in self.actual_frontend.items():
            self.assertEqual(out['artifacts/'+name],factory.canonical(value).decode())
        self.assertNotIn('binding.FRONTEND_ARTIFACT_SOURCE',out['production-r01/PRODUCER.py'])
        self.assertIn("frontend.get('candidate_source')==SOURCE",out['production-r01/PRODUCER.py'])

    def test_actual_five_missing_ref_wrong_hash_and_inode_fail_closed(self):
        config=self.actual_five_config()
        config['actual_artifact_refs'].pop('FRONTEND-BASELINE.json')
        with self.assertRaisesRegex(ValueError,'complete_five_actual'):
            self.prepare(config)
        self.actual_build['frontend_manifest_sha256']='0'*64
        with self.assertRaisesRegex(ValueError,'selected_frontend'):
            self.prepare(self.actual_five_config())
        self.actual_build['frontend_manifest_sha256']=factory.sha(factory.canonical(self.actual_frontend['FRONTEND-MANIFEST.json']))
        self.actual_frontend['FRONTEND-PHYSICAL-IDENTITY.json']['files'][0]['ino']+=1
        self.actual_build['frontend_physical_identity_sha256']=factory.sha(factory.canonical(self.actual_frontend['FRONTEND-PHYSICAL-IDENTITY.json']))
        with self.assertRaisesRegex(ValueError,'hash_dev_inode_changed'):
            self.prepare(self.actual_five_config())

    def test_actual_five_original_reuse_source_is_not_relabelled(self):
        self.actual_build['frontend_reuse_source']='c'*40
        with self.assertRaisesRegex(ValueError,'original_reuse_provenance'):
            self.prepare(self.actual_five_config())

    def test_new_normal_logger_build_is_derived_without_relabelling_frontend(self):
        out,report=self.prepare(self.new_app_config())
        self.assertEqual(report['app_source'],'c'*40)
        binding=factory.constants(out['operator-r01/release_binding.py'])
        self.assertEqual(binding['CANDIDATE_SOURCE'],'c'*40)
        self.assertEqual(binding['CANDIDATE_ELF_SHA256'],'f'*64)
        self.assertEqual(binding['CANDIDATE_ELF_BYTES'],174462114)
        self.assertEqual(binding['SOURCE_TRACKED_COUNT'],len(self.new_manifest['tracked_files']))
        self.assertEqual(json.loads(out['artifacts/SOURCE-MANIFEST.json']),self.new_manifest)
        self.assertEqual(json.loads(out['artifacts/BUILD-CLOSURE.json']),self.new_build)
        for name in ('FRONTEND-MANIFEST.json','FRONTEND-BASELINE.json','FRONTEND-PHYSICAL-IDENTITY.json'):
            self.assertEqual(out['artifacts/'+name],self.original['artifacts/'+name])
        prod_tree=ast.parse(out['production-r01/production_binding.py'])
        namespace={'re':__import__('re'),'binding':types.SimpleNamespace(**binding)}
        exec(compile(ast.Module(body=[n for n in prod_tree.body if not isinstance(n,(ast.Import,ast.ImportFrom))],
                                type_ignores=[]),'<pure-production-binding>','exec'),namespace)
        namespace['require_ready']('image')

    def test_same_application_and_deployment_commit_and_derived_hints(self):
        config=self.config()
        config['deployment_source']='c'*40
        for key in ('app_source','elf_sha256','elf_bytes'):
            config.pop(key)
        out,report=self.prepare(config)
        self.assertEqual(report['deployment_source'],report['app_source'])
        self.assertEqual(factory.constants(out['operator-r01/release_binding.py'])['CANDIDATE_ELF_BYTES'],174462114)

    def test_build_mismatch_and_changed_protection_are_rejected(self):
        self.new_build['artifact_bytes']+=1
        with self.assertRaisesRegex(ValueError,'ELF_identity'):
            self.prepare()
        self.new_build=copy.deepcopy(type(self).new_build)
        self.new_build['artifact_sha256']=json.loads(self.original['artifacts/BUILD-CLOSURE.json'])['artifact_sha256']
        with self.assertRaisesRegex(ValueError,'ELF_identity'):
            self.prepare()
        self.new_build=copy.deepcopy(type(self).new_build)
        self.new_build['source']='e'*40
        with self.assertRaisesRegex(ValueError,'source_pair'):
            self.prepare()
        self.new_build=copy.deepcopy(type(self).new_build)
        row=next(r for r in self.new_manifest['tracked_files'] if r['path']=='model/user.go')
        row['sha256']='0'*64
        self.new_build['source_manifest_sha256']=factory.sha(factory.canonical(self.new_manifest))
        with self.assertRaisesRegex(ValueError,'protected_app_source_changed:model/user.go'):
            self.prepare()

    def producer(self,out):
        fn=next(n for n in ast.parse(out['production-r01/PRODUCER.py']).body
                if isinstance(n,ast.FunctionDef) and n.name=='validate_source_artifacts')
        values=factory.constants(out['operator-r01/release_binding.py'])
        prod=factory.constants(out['production-r01/production_binding.py'])
        namespace={'need':factory.need,'Path':Path,'re':__import__('re'),
                   'binding':types.SimpleNamespace(**values),'prod':types.SimpleNamespace(**prod),
                   'SOURCE':'c'*40,'ELF':'f'*64}
        exec(compile(ast.Module(body=[fn],type_ignores=[]),'<pure-producer-validator>','exec'),namespace)
        manifest=json.loads(out['artifacts/SOURCE-MANIFEST.json'])
        closure=json.loads(out['artifacts/BUILD-CLOSURE.json'])
        frontend=json.loads(out['artifacts/FRONTEND-MANIFEST.json'])
        physical=json.loads(out['artifacts/FRONTEND-PHYSICAL-IDENTITY.json'])
        b={'manifest_counts':{'files':len(manifest['tracked_files']),'web_dist':frontend['count']},
           'source_manifest':{'sha256':factory.sha(out['artifacts/SOURCE-MANIFEST.json'].encode())},
           'frontend_manifest':{'sha256':factory.sha(out['artifacts/FRONTEND-MANIFEST.json'].encode())},
           'frontend_physical_identity':{'sha256':factory.sha(out['artifacts/FRONTEND-PHYSICAL-IDENTITY.json'].encode())}}
        return namespace['validate_source_artifacts'],(manifest,frontend,closure,b,physical)

    def test_pure_producer_accepts_old_frontend_provenance_but_not_changed_rows(self):
        out,_=self.prepare()
        validate,args=self.producer(out)
        manifest,frontend,closure,b,physical=args
        result=validate(*args)
        self.assertTrue(result['original_frontend_manifest_unchanged'])
        bad=copy.deepcopy(frontend);bad['candidate_source']='c'*40
        with self.assertRaisesRegex(ValueError,'original_frontend_hash_baseline'):
            validate(manifest,bad,closure,b,physical)
        bad=copy.deepcopy(physical);bad['files'][0]['ino']+=1
        with self.assertRaisesRegex(ValueError,'physical_identity'):
            validate(manifest,frontend,closure,b,bad)

    def test_pure_producer_actual_five_uses_original_strict_new_source_rules(self):
        out,_=self.prepare(self.actual_five_config())
        validate,args=self.producer(out)
        manifest,frontend,closure,b,physical=args
        self.assertTrue(validate(*args)['original_frontend_manifest_unchanged'])
        bad=copy.deepcopy(frontend);bad['candidate_source']=factory.TEMPLATE_APP_SOURCE
        with self.assertRaisesRegex(ValueError,'original_frontend_hash_baseline'):
            validate(manifest,bad,closure,b,physical)
        bad=copy.deepcopy(physical);bad['files'][0]['dev']+=1
        with self.assertRaisesRegex(ValueError,'physical_identity'):
            validate(manifest,frontend,closure,b,bad)

    def test_actual39_compile_and_original_artifact_provenance(self):
        before={n:factory.sha(v.encode()) for n,v in self.original.items()}
        out,report=self.prepare()
        self.assertEqual(len(out),39)
        self.assertEqual(len(report['qualification_source_closure']),19)
        for name,text in out.items():
            if name.endswith('.py'):
                compile(text,name,'exec')
            if name in {'artifacts/'+n for n in factory.FRONTEND_ARTIFACTS}:
                self.assertEqual(text,self.original[name])
            elif not name.startswith('artifacts/'):
                self.assertNotIn(factory.OLD_REQUEST,text)
                self.assertNotIn('205960a9',text)
                self.assertNotIn(factory.OLD_STAGE,text)
        self.assertEqual(before,{n:factory.sha(v.encode()) for n,v in self.original.items()})
        self.assertEqual(report['app_source'],'c'*40)
        self.assertEqual(report['deployment_source'],'a'*40)
        self.assertEqual(report['execution'],0)

    def test_real_template_policy_and_image_source_changes(self):
        out,_=self.prepare()
        self.assertIn("purpose == 'api-old'",out['qualifier-r05/harness.py'])
        self.assertIn("host['LogConfig'] = {'Type': 'json-file', 'Config': {}}",out['qualifier-r05/harness.py'])
        self.assertIn('ops.bounded_api_host_config(h)',out['production-r01/CREATE-ONLY.py'])
        self.assertNotIn("'expected_warm_host_config_sha256':HOST",out['production-r01/CREATE-ONLY.py'])
        self.assertNotIn("old['host_config_sha256'] == candidate",out['qualifier-r05/harness.py'])
        image=out['image/PREPARE-IMAGE.py']
        self.assertIn("BASE='sha256:"+'6'*64+"'",image)
        self.assertNotIn('BASE=prod.OLD_IMAGE',image)
        self.assertNotIn('base_image[',image)
        self.assertIn('actual_full_target_image_Config_changed',image)
        dockerfiles=[ast.literal_eval(node.value) for node in ast.walk(ast.parse(image))
                     if isinstance(node,ast.Assign) and any(isinstance(t,ast.Name) and t.id=='dockerfile'
                     for t in node.targets)]
        self.assertEqual(len(dockerfiles),1)
        self.assertEqual(dockerfiles[0].count(b'COPY ["new-api","/usr/local/bin/new-api"]'),1)
        self.assertNotIn(factory.OLD_IMAGE.encode(),dockerfiles[0])
        values=factory.constants(image)
        expected=copy.deepcopy(self.image_config)
        expected['Labels']['org.opencontainers.image.revision']='c'*40
        self.assertEqual(values['TARGET_IMAGE_CONFIG'],expected)
        prod_source=out['production-r01/production_binding.py']
        prod_constants=factory.constants(prod_source)
        exports={'__file__'}|set(prod_constants)|{n.name for n in ast.parse(prod_source).body if isinstance(n,ast.FunctionDef)}
        used={n.attr for n in ast.walk(ast.parse(image)) if isinstance(n,ast.Attribute)
              and isinstance(n.value,ast.Name) and n.value.id=='prod'}
        self.assertLessEqual(used,exports)
        self.assertEqual(prod_constants['REMOTE_GUARD_SHA256'],factory.sha(out['image/remote_guard.py'].encode()))
        self.assertEqual(prod_constants['BASELINE_SHA256'],factory.sha(out['baseline.json'].encode()))

    def test_new_names_scopes_ports_and_seeder_source_binding(self):
        config=self.config()
        first,_=self.prepare(config)
        plan=json.loads(first['templates-r09/FOUR-CASE-PLAN-R09.json'])
        self.assertEqual([r['api_port'] for r in plan['cases']],[55720,55724,55728,55732])
        self.assertEqual({r['case']:r['scope_name'] for r in plan['cases']},config['case_scopes'])
        for name in ('CASE-RUNNER-R09.py','EXACT-CASE-TEARDOWN-R09.py'):
            nodes=[n for n in ast.parse(first['case-runner-r09/'+name]).body
                   if isinstance(n,ast.Assign) and any(isinstance(t,ast.Name)and t.id=='SCOPES'for t in n.targets)]
            namespace={'CASES':factory.CASES}
            exec(compile(ast.Module(body=nodes,type_ignores=[]),'<pure-scope-dict>','exec'),namespace)
            self.assertEqual(namespace['SCOPES'],config['case_scopes'],msg=name)
        self.assertIn('55721|55725|55729|55733',first['seeder/main.go'])
        self.assertIn('\tproductSource       = "'+'c'*40+'"',first['seeder/main.go'])
        self.assertNotIn('\tproductSource       = "'+factory.TEMPLATE_APP_SOURCE+'"',first['seeder/main.go'])
        config['phase']='whole'
        config['seeder']={'source_sha256':factory.sha(first['seeder/main.go'].encode()),
                          'sha256':'8'*64,'bytes':123456}
        out,report=self.prepare(config)
        qb=factory.constants(out['qualifier-r05/qualifier_binding.py'])
        self.assertEqual(qb['SEEDER_SHA256'],'8'*64)
        self.assertFalse(qb['TEMPLATE_UNARMED'])
        self.assertEqual(qb['CANDIDATE_IMAGE'],config['candidate_image'])
        self.assertEqual(qb['PRODUCTION_RESOURCE_EVIDENCE_SHA256'],
                         factory.sha(out['service-caps.json'].encode()))
        self.assertEqual(report['candidate_image'],config['candidate_image'])
        namespace={}
        exec(compile(out['qualifier-r05/qualifier_binding.py'],'<pure-binding>','exec'),namespace)
        namespace['require_complete_binding']()

    def test_old_runtime_identity_is_distinct_from_new_runtime_base(self):
        out,_=self.prepare()
        image=out['image/PREPARE-IMAGE.py']
        self.assertIn("old['Image']==prod.OLD_IMAGE",image)
        self.assertNotIn("old['Image']==BASE",image)
        values=factory.constants(image)
        self.assertEqual(values['BASE'],'sha256:'+'6'*64)
        self.assertNotEqual(values['BASE'],factory.OLD_IMAGE)
        self.assertEqual(factory.constants(out['production-r01/production_binding.py'])['OLD_IMAGE'],
                         factory.OLD_IMAGE)

    def test_new_ram_stage_matches_root_stage_in_all_actual_templates(self):
        config=self.config()
        out,_=self.prepare(config)
        expected='/dev/shm/'+Path(config['stage']).name
        qb=factory.constants(out['qualifier-r05/qualifier_binding.py'])
        self.assertEqual(qb['RAM_INPUT_DIRECTORY'],expected)
        template=json.loads(out['templates-r09/PREPARE-INPUT.UNARMED.template.json'])
        self.assertEqual(template['candidate']['elf'],expected+'/new-api')
        self.assertEqual(template['seeder'],expected+'/seeder')
        for name,text in out.items():
            if not name.startswith('artifacts/'):
                self.assertNotIn(Path(factory.OLD_STAGE).name.rsplit('-',1)[1],text,msg=name)

    def test_generated_create_clone_receives_policy_dependency_explicitly(self):
        out,_=self.prepare()
        tree=ast.parse(out['production-r01/CREATE-ONLY.py'])
        fn=next(n for n in tree.body if isinstance(n,ast.FunctionDef) and n.name=='clone')
        namespace={'need':factory.need,'copy':copy,'VOLUME':'v'*64,'IMAGE':'new-image',
                   'SOURCE':'c'*40}
        exec(compile(ast.Module(body=[fn],type_ignores=[]),'<pure-clone>','exec'),namespace)
        target='/var/lib/postgresql/data'
        old={'Config':{'StopSignal':'SIGINT','StopTimeout':150,'Hostname':'same-host',
                       'Volumes':{target:{}},'Labels':{}},
             'HostConfig':{'Mounts':[{'Type':'volume','Source':'v'*64,'Target':target}],
                           'VolumesFrom':[],'OomKillDisable':None,
                           'LogConfig':{'Type':'json-file','Config':{}},'Memory':128},
             'Mounts':[{'Type':'volume','Name':'v'*64,'Destination':target,'Driver':'local','RW':True}],
             'NetworkSettings':{'Networks':{}}}
        image={'Config':{'Volumes':{target:{}}}}
        result=namespace['clone'](old,image,types.SimpleNamespace(
            bounded_api_host_config=policy.bounded_api_host_config))
        self.assertNotIn('ops',namespace)
        self.assertEqual(result['HostConfig'],policy.bounded_api_host_config(old['HostConfig']))
        self.assertEqual(result['HostConfig']['Memory'],128)
        self.assertIn('payload=clone(old,image,ops);warm=',out['production-r01/CREATE-ONLY.py'])

    def test_default_cli_is_inert_and_has_no_source_read(self):
        output=io.StringIO()
        with patch.object(factory.sys,'argv',['storage_release_sources.py']),\
             patch.object(factory,'read',side_effect=AssertionError('no default read')),\
             contextlib.redirect_stdout(output):
            factory.main()
        self.assertEqual(json.loads(output.getvalue())['status'],'INERT_NO_INPUT_NO_ACTION')

    def test_whole_rejects_old_candidate_and_old_seeder(self):
        config=self.config('whole')
        config['candidate_image']=factory.OLD_CANDIDATE_IMAGE
        with self.assertRaisesRegex(ValueError,'new_actual_candidate_image'):
            self.prepare(config)
        config['candidate_image']='sha256:'+'7'*64
        config['seeder']={'source_sha256':'9'*64,'sha256':'8'*64,'bytes':123}
        with self.assertRaisesRegex(ValueError,'new_namespace_seeder'):
            self.prepare(config)

    def test_canonical_module_is_pinned_and_unsafe_base_rejected(self):
        config=self.config();config['runtime_policy_sha256']='0'*64
        with self.assertRaisesRegex(ValueError,'source_hash_mismatch'):
            self.prepare(config)
        config=self.config();config['runtime_base']=factory.OLD_IMAGE
        config['approved_runtime_base']=factory.OLD_IMAGE
        with self.assertRaisesRegex(ValueError,'previous_api_image'):
            self.prepare(config)

    def test_new_scope_resource_and_mount_failure_closed(self):
        config=self.config();config['stage']=factory.OLD_STAGE
        with self.assertRaisesRegex(ValueError,'new_stage'):
            self.prepare(config)
        saved=copy.deepcopy(self.baseline)
        try:
            self.baseline['services']['api']['mounts_full_entries'][0]['Mode']='different'
            with self.assertRaisesRegex(ValueError,'complete_mount'):
                self.prepare()
        finally:
            self.baseline=saved

    def paired(self):
        out,_=self.prepare()
        functions=[]
        for name in ['operator-r01/runtime_io.py','operator-r01/cutover_driver.py']:
            tree=ast.parse(out[name])
            functions.extend(n for n in tree.body if isinstance(n,ast.FunctionDef) and n.name in
                ('bounded_api_host_config','validate_api_host_config_transition','paired_configuration','validate_startup_phase'))
        namespace={'copy':copy,'re':__import__('re'),'canonical':factory.canonical,
                   'digest':lambda v:factory.sha(factory.canonical(v)),'need':factory.need,
                   'mounts_signature':lambda c:c['Mounts'],
                   'binding':types.SimpleNamespace(SYNTHETIC_PREFIX=factory.QUAL_PREFIX)}
        exec(compile(ast.Module(body=functions,type_ignores=[]),'<pure-selected-functions>','exec'),namespace)
        return namespace

    def recover_with_responses(self, responses):
        out,_=self.prepare()
        tree=ast.parse(out['operator-r01/cutover_driver.py'])
        driver=next(n for n in tree.body if isinstance(n,ast.ClassDef)and n.name=='Driver')
        names={'known_cpu503','old_degraded_restore_allowed','compare_recovered_receipts','postopen_old_health_get'}
        nodes=[n for n in tree.body if isinstance(n,ast.FunctionDef)and n.name in names]
        nodes += [n for n in driver.body if isinstance(n,ast.FunctionDef)and n.name in {'receipts','recover_before_start'}]
        clock={'t':100.0};records=[];calls=[]
        def get(base,path,headers,timeout):
            calls.append((base,path,timeout))
            response=responses[len(calls)-1]
            if isinstance(response,Exception):raise response
            return response
        fake_time=types.SimpleNamespace(monotonic=lambda:clock['t'],
            sleep=lambda seconds:clock.update(t=clock['t']+seconds),time=lambda:clock['t'])
        namespace={'time':fake_time,'need':factory.need,'GateError':ValueError,'decode':json.loads,
            'hashlib':__import__('hashlib'),'base64':__import__('base64'),'quote':lambda v,**kw:v,
            'environment':lambda value:{},'service_receipts':lambda:[],
            'get_url':get,'pointer':lambda body,path:body['ok'],
            'OLD_RECOVERY_HEALTH_CONTRACT':'old_only_known_cpu_503_v1',
            'binding':types.SimpleNamespace(OLD_SOURCE=factory.OLD_SOURCE)}
        exec(compile(ast.Module(body=nodes,type_ignores=[]),'<pure-recovery>','exec'),namespace)
        old={'Id':'old','Name':'/old','Image':'old-image','State':{'Running':False}}
        candidate={'Id':'candidate','Name':'/candidate','State':{'Status':'created','Running':False,'StartedAt':'0001-01-01T00:00:00Z'}}
        journal=types.SimpleNamespace(event=lambda name,detail=None,**kw:records.append((name,detail)),
             snapshot=lambda name,value:(records.append((name,value)) or value))
        noop=lambda *a,**kw:None
        obj=types.SimpleNamespace(old_exited=True,candidate_may_write=False,inflight=None,resumed=False,
             recovering=False,recovered_old=False,old_recovery_start_confirmed=False,
             recovery_entry=None,recovery_deadline=None,postopen_health_deadline=None,
             degraded_old_health=None,hold_start=99.5,deadline=None,commit_epoch=2,
             old=old,env={},cold={},prehold={},nginx_master=False,j=journal,
             c={'domain':'synthetic','recovery_health_contract':'old_only_known_cpu_503_v1',
                'recovery':{'enabled':True,'maximum_ms':7500},
                'timing':{'hold_ms':11000,'resume_margin_ms':750},
                'runtime':{'old':{'id':'old','image':'old-image','source':factory.OLD_SOURCE,'version':'old'},
                           'candidate':{'id':'candidate','name':'candidate'}},
                'bridge':{'backend':'127.0.0.1:1'},'public_base':'http://localhost',
                'receipts':[{'name':'performance','path':'/v1/media-v2/models','stable_pointers':['/ok']}]},
             before_receipts={'performance':{'/ok':True}},header_cache={'performance':{}},
             remaining=lambda:10,timeout=lambda:3,held=noop,one_writer=noop,no_pg_activity=noop,
             ready=noop,protected=noop,assert_bindings=noop,capture=lambda *a:{},compare=noop,
             nginx_switch=noop,close_idle_bridge=noop,
             mutate=lambda *a,**kw:{'mode':'forwarding','epoch':3,'deadline_unix_nano':0},
             bridge_raw=noop,docker_mutate=noop,
             docker=types.SimpleNamespace(inspect=lambda name:candidate if name=='candidate'else old))
        obj.receipts=types.MethodType(namespace['receipts'],obj)
        obj.recover=types.MethodType(namespace['recover_before_start'],obj)
        return obj,records,calls

    def test_generated_recovery_postopen_known_cpu503_then_actual200(self):
        good=(200,b'{"ok":true}')
        cpu=(503,b'{"error":{"code":"system_cpu_overloaded"}}')
        obj,records,calls=self.recover_with_responses([good,cpu,good])
        obj.recover()
        self.assertEqual(len(calls),3)
        self.assertTrue(obj.recovered_old and obj.resumed)
        self.assertIsNone(obj.degraded_old_health)
        statuses=[value['http_status']for name,value in records if name.startswith('POSTOPEN-OLD-HEALTH-ATTEMPT-')]
        self.assertEqual(statuses,[503,200])
        opened=next(value for name,value in records if name=='DEFINITE-PRESTART-RECOVERED-OLD-CURRENT-DB')
        self.assertEqual(opened['old_performance_at_OPEN'],'ACTUAL_200')
        self.assertTrue(all(value['not_preOPEN_timing_proof']for name,value in records if name.startswith('POSTOPEN-OLD-HEALTH-ATTEMPT-')))

    def test_generated_recovery_unknown503_not_retried(self):
        for bad in [b'{"error":{"code":"unclassified"}}',b'not-json']:
            obj,records,calls=self.recover_with_responses([(200,b'{"ok":true}'),(503,bad)])
            with self.subTest(body=bad),self.assertRaisesRegex(ValueError,'original_receipt_GET_failed'):
                obj.recover()
            self.assertEqual(len(calls),2)
            self.assertTrue(obj.resumed)

    def test_generated_recovery_auth_and_transport_remain_terminal(self):
        for response,error in [((401,b'{"error":"unauthorized"}'),ValueError),
                               (TimeoutError('synthetic transport timeout'),TimeoutError)]:
            obj,records,calls=self.recover_with_responses([(200,b'{"ok":true}'),response])
            with self.subTest(response=response),self.assertRaises(error):
                obj.recover()
            self.assertEqual(len(calls),2)
            self.assertTrue(obj.resumed)

    def test_generated_pair_allows_only_log_delta_and_exact_lifecycle(self):
        ns=self.paired()
        old={'Config':{'Image':'old','Labels':{},'Hostname':'host'},
             'HostConfig':{'LogConfig':{'Type':'json-file','Config':{}},'OomKillDisable':None,
                           'Memory':128,'Binds':['/owned:/data']},'Mounts':[{'Mode':'rw'}]}
        candidate=copy.deepcopy(old)
        candidate['HostConfig']=policy.bounded_api_host_config(old['HostConfig'])
        candidate['HostConfig']['OomKillDisable']=False
        candidate['Config'].update(Image='new',Labels={'revision':'c'*40})
        candidate.update(Id='a'*64,State={'Status':'created','Pid':0,'StartedAt':'0001-01-01T00:00:00Z'})
        warm=copy.deepcopy(candidate['Config'])
        phase={'schema':1,'expected_warm_config_sha256':ns['digest'](warm),
            'expected_warm_host_config_sha256':ns['digest'](policy.bounded_api_host_config(old['HostConfig'])),
            'witness':{'root':'/root/'+factory.QUAL_PREFIX+'b'*32,'container_id':'c'*64,
                       'candidate_source':'c'*40,'docker_version':'28.0.1',
                       'intent_sha256':'d'*64,'actual_sha256':'e'*64}}
        config={'domain':'production','runtime':{'revision_label':'revision',
                 'candidate':{'id':'a'*64,'image':'new','source':'c'*40,'startup_phase':phase}}}
        self.assertEqual(ns['paired_configuration'](config,old,candidate)['expected_warm_HostConfig_sha256'],
                         phase['expected_warm_host_config_sha256'])
        for key,value in [('Memory',129),('Binds',['/other:/data']),('LogConfig',{'Type':'json-file','Config':{'max-size':'100m'}})]:
            bad=copy.deepcopy(candidate);bad['HostConfig'][key]=value
            with self.assertRaises(ValueError):ns['paired_configuration'](config,old,bad)
        bad=copy.deepcopy(candidate);bad['Mounts'][0]['Mode']='ro'
        with self.assertRaises(ValueError):ns['paired_configuration'](config,old,bad)
        self.assertEqual(old['HostConfig']['LogConfig']['Config'],{})


if __name__=='__main__':
    unittest.main()
