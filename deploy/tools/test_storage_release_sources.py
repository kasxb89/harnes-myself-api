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

    def setUp(self):
        self.baseline=copy.deepcopy(type(self).baseline)

    def config(self,phase='image-seeder'):
        return {'schema':1,'request_id':factory.REQUEST,'execution':False,'phase':phase,
            'new_backups':0,'production_db_copies':0,'stage':'/root/'+factory.PREFIX+'1'*32,
            'case_scopes':{case:factory.QUAL_PREFIX+str(i+2)*32 for i,case in enumerate(factory.CASES)},
            'port_base':55720,'deployment_source':'a'*40,'app_source':factory.APP_SOURCE,
            'elf_sha256':factory.APP_ELF,'elf_bytes':factory.APP_ELF_BYTES,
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
              '/synthetic/caps':self.caps}
        original_ref=factory.reference
        def reference(row,*args):
            if row['path'] in docs:
                value=copy.deepcopy(docs[row['path']])
                return factory.canonical(value),value
            return original_ref(row,*args)
        with patch.object(factory,'reference',side_effect=reference):
            return factory.prepare(config)

    def test_actual39_compile_and_original_artifact_provenance(self):
        before={n:factory.sha(v.encode()) for n,v in self.original.items()}
        out,report=self.prepare()
        self.assertEqual(len(out),39)
        self.assertEqual(len(report['qualification_source_closure']),19)
        for name,text in out.items():
            if name.endswith('.py'):
                compile(text,name,'exec')
            if name.startswith('artifacts/'):
                self.assertEqual(text,self.original[name])
            else:
                self.assertNotIn(factory.OLD_REQUEST,text)
                self.assertNotIn('205960a9',text)
                self.assertNotIn(factory.OLD_STAGE,text)
        self.assertEqual(before,{n:factory.sha(v.encode()) for n,v in self.original.items()})
        self.assertEqual(report['app_source'],factory.APP_SOURCE)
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
        expected['Labels']['org.opencontainers.image.revision']=factory.APP_SOURCE
        self.assertEqual(values['TARGET_IMAGE_CONFIG'],expected)

    def test_new_names_scopes_ports_and_seeder_source_binding(self):
        config=self.config()
        first,_=self.prepare(config)
        plan=json.loads(first['templates-r09/FOUR-CASE-PLAN-R09.json'])
        self.assertEqual([r['api_port'] for r in plan['cases']],[55720,55724,55728,55732])
        self.assertEqual({r['case']:r['scope_name'] for r in plan['cases']},config['case_scopes'])
        self.assertIn('55721|55725|55729|55733',first['seeder/main.go'])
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
                   'SOURCE':factory.APP_SOURCE}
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

    def test_generated_pair_allows_only_log_delta_and_exact_lifecycle(self):
        ns=self.paired()
        old={'Config':{'Image':'old','Labels':{},'Hostname':'host'},
             'HostConfig':{'LogConfig':{'Type':'json-file','Config':{}},'OomKillDisable':None,
                           'Memory':128,'Binds':['/owned:/data']},'Mounts':[{'Mode':'rw'}]}
        candidate=copy.deepcopy(old)
        candidate['HostConfig']=policy.bounded_api_host_config(old['HostConfig'])
        candidate['HostConfig']['OomKillDisable']=False
        candidate['Config'].update(Image='new',Labels={'revision':factory.APP_SOURCE})
        candidate.update(Id='a'*64,State={'Status':'created','Pid':0,'StartedAt':'0001-01-01T00:00:00Z'})
        warm=copy.deepcopy(candidate['Config'])
        phase={'schema':1,'expected_warm_config_sha256':ns['digest'](warm),
            'expected_warm_host_config_sha256':ns['digest'](policy.bounded_api_host_config(old['HostConfig'])),
            'witness':{'root':'/root/'+factory.QUAL_PREFIX+'b'*32,'container_id':'c'*64,
                       'candidate_source':factory.APP_SOURCE,'docker_version':'28.0.1',
                       'intent_sha256':'d'*64,'actual_sha256':'e'*64}}
        config={'domain':'production','runtime':{'revision_label':'revision',
                 'candidate':{'id':'a'*64,'image':'new','source':factory.APP_SOURCE,'startup_phase':phase}}}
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
