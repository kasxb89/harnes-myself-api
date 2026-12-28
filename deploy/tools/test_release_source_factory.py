"""Pure local source rendering: no SSH, HTTP, VM, database or operator entry."""
import ast
import base64
import contextlib
import copy
import hashlib
import io
import json
import os
from pathlib import Path
import re
import types
import unittest
from unittest.mock import patch

import release_source_factory as factory
import release_prestart_protection as prestart
import release_platform_refund_protection as refund_protection
import runtime_storage_policy as policy


EVIDENCE = Path('/Users/kasxbls/Documents/新科技/output/diagnostics')
TEMPLATES = EVIDENCE / 'server-disk-governance-20261221-eedcd4dd/stage2-whole-sources-r01'
CURRENT = EVIDENCE / 'yc-error-release-20261223-737674df'
PRESTART_LIBRARY = EVIDENCE / 'catalog-polling-20261225-573aad38/stage4-whole-sources-r02'


class FullProofPrestartTests(unittest.TestCase):
    def test_explicit_13s_profile_preserves_reserves_and_rejects_unmarked_or_changed_limits(self):
        timing=dict(hold_ms=13000,rpc_ms=3000,natural_wait_ms=120000,
            postopen_drain_ms=120000,recovery_reserve_ms=7500,resume_margin_ms=750,
            client_budget_ms=14000,qualified_forward_remaining_ms=6500)
        recovery=dict(enabled=True,maximum_ms=7500)
        prestart.validate_hold_budget(timing,recovery,'bounded_hold_13000_v1')
        self.assertEqual(prestart.allocation_ms(timing),4500)
        self.assertEqual(prestart.admit_prehold(timing,3749,750)['available_ms'],4500)
        with self.assertRaisesRegex(ValueError,'complete_capture_not_affordable_before_hold'):
            prestart.admit_prehold(timing,3750,750)
        for marker in (None,'',False,'unbounded'):
            with self.subTest(marker=marker),self.assertRaises(ValueError):
                prestart.validate_hold_budget(timing,recovery,marker)
        for key,value in (('hold_ms',13001),('hold_ms',11000),('client_budget_ms',15000),
                          ('recovery_reserve_ms',8000),('resume_margin_ms',500),
                          ('qualified_forward_remaining_ms',6000)):
            with self.subTest(key=key,value=value),self.assertRaises(ValueError):
                prestart.validate_hold_budget(dict(timing,**{key:value}),recovery,'bounded_hold_13000_v1')
        with self.assertRaises(ValueError):
            prestart.validate_hold_budget(timing,dict(recovery,maximum_ms=8000),'bounded_hold_13000_v1')

    def test_policy_is_explicit_and_does_not_accept_unbound_options(self):
        self.assertIsNone(prestart.selected({}))
        for config in ({'prestart_protection_policy':'unknown'},
                       {'prestart_non_capture_budget_ms':100},
                       {'prestart_protection_policy':prestart.POLICY,
                        'prestart_non_capture_budget_ms':True,'prestart_restore_only_budget_ms':30000},
                       {'prestart_protection_policy':prestart.POLICY,
                        'prestart_non_capture_budget_ms':500,'prestart_restore_only_budget_ms':60001}):
            with self.subTest(config=config), self.assertRaises(ValueError):
                prestart.selected(config)

    def test_complete_prehold_cost_rejects_before_hold_at_the_same_ordinary_cutoff(self):
        timing=dict(hold_ms=11000,recovery_reserve_ms=8000,resume_margin_ms=750)
        self.assertEqual(prestart.allocation_ms(timing),2000)
        self.assertEqual(prestart.admit_prehold(timing,1200,500)['available_ms'],2000)
        for captured in (1500,1759.922,2234.263,float('nan')):
            with self.subTest(captured=captured), self.assertRaises(ValueError):
                prestart.admit_prehold(timing,captured,500)
        # This reproduces the real 250ms deadzone: the old post-cold check
        # admitted 8784ms, while its next ordinary RPC needed >9000ms.
        self.assertGreater(8784,8000+750)
        self.assertLessEqual(8784,8000+750+250)

    def test_prehold_quiet_has_one_expiry_bounded_natural_deadline(self):
        timing=dict(natural_wait_ms=120000)
        clock=[1000.0];calls=[];samples=[]
        def quiet(deadline,record):
            calls.append(deadline);clock[0]+=1;record({'sample':len(calls)})
            return len(calls)==2
        deadline=prestart.wait_prehold_quiet(timing,10030,quiet,samples.append,
            clock=lambda:clock[0],wall=lambda:10000)
        self.assertEqual(deadline,1030)
        self.assertEqual(calls,[1030,1030]);self.assertEqual(len(samples),2)
        clock[0]=1000;calls.clear()
        def busy(deadline,record):
            calls.append(deadline);clock[0]+=1;return False
        with self.assertRaisesRegex(ValueError,'natural_wait_quiet_timeout_before_bridge'):
            prestart.wait_prehold_quiet(timing,10002,busy,samples.append,
                clock=lambda:clock[0],wall=lambda:10000)
        self.assertEqual(calls,[1002,1002])
        with self.assertRaises(ValueError):
            prestart.wait_prehold_quiet(timing,9999,quiet,samples.append,
                clock=lambda:clock[0],wall=lambda:10000)
        clock[0]=1000
        self.assertEqual(prestart.wait_prehold_quiet(timing,20000,lambda *_:True,
            samples.append,clock=lambda:clock[0],wall=lambda:10000),1120)

    def test_pair_uses_one_explicit_nul_query_and_preserves_both_raw_records(self):
        auth_sql='BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\nSELECT AUTH;\nCOMMIT;\n'
        auth=b'{"auth": [\n1,2]}'
        ledger=b'{"ledger":{"duplicate":1,"duplicate":2}}'
        calls=[]
        def query(**kwargs):
            calls.append(kwargs); return auth+b'\0'+ledger+b'\0'
        pg=types.SimpleNamespace(database='synthetic',query=query)
        a,b=prestart.capture_pair(pg,auth_sql,'SELECT LEDGER',100,100)
        self.assertEqual((a,b),(auth,ledger))
        self.assertEqual(len(calls),1)
        self.assertIs(calls[0]['record_separator_zero'],True)
        self.assertNotIn('COMMIT',calls[0]['sql'])
        self.assertIn('SELECT AUTH;',calls[0]['sql'])
        self.assertIn('SELECT LEDGER',calls[0]['sql'])
        # The existing strict decoder still sees duplicate keys unchanged.
        with self.assertRaisesRegex(ValueError,'duplicate_json_key'):
            factory.decode(b)
        callback=prestart.CapturedAuthQuery('synthetic',auth_sql,100,a)
        with self.assertRaises(ValueError):
            callback(database='other',sql=auth_sql,max_result_bytes=100)
        self.assertFalse(callback.consumed)
        self.assertEqual(callback(database='synthetic',sql=auth_sql,max_result_bytes=100),auth)
        with self.assertRaises(ValueError):
            callback(database='synthetic',sql=auth_sql,max_result_bytes=100)

    def test_two_frame_transport_refuses_missing_extra_oversized_or_invalid_utf8(self):
        sql='BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\nSELECT 1;\nCOMMIT;\n'
        for raw in (b'{}\0{}',b'{}\0{}\0{}\0',b'\0{}\0',b'{"too_long":1}\0{}\0',b'\xff\0{}\0'):
            pg=types.SimpleNamespace(database='synthetic',query=lambda **_:raw)
            with self.subTest(raw=raw), self.assertRaises((ValueError,UnicodeDecodeError)):
                prestart.capture_pair(pg,sql,'SELECT 2',8,8)

    def test_restore_bridge_allows_only_same_hold_or_one_exact_expiry(self):
        held=dict(mode='committed_hold',epoch=3,deadline_unix_nano=100,alarm='',
                  rejected=0,upstream_errors=0,prepare_aborts=0,commit_alarms=0)
        expired=dict(held,epoch=4,deadline_unix_nano=0,alarm=prestart.EXPIRY_ALARM,
                     rejected=8,commit_alarms=1)
        self.assertEqual(prestart.restore_bridge_state(expired,3,100,held),expired)
        for changed in (dict(expired,epoch=5),dict(expired,commit_alarms=2),
                        dict(expired,upstream_errors=1),dict(expired,alarm='unknown'),
                        dict(held,deadline_unix_nano=101)):
            with self.subTest(changed=changed), self.assertRaises(ValueError):
                prestart.restore_bridge_state(changed,3,100,held)

    @unittest.skipUnless((PRESTART_LIBRARY/'operator-r01/cutover_driver.py').is_file(),
                         'pinned local source text required')
    def test_generated_driver_preserves_full_readers_and_default_pg_mode(self):
        original={name:(PRESTART_LIBRARY/name).read_text() for name in
                  ('operator-r01/runtime_io.py','operator-r01/cutover_driver.py')}
        out=dict(original)
        policy_source=Path(prestart.__file__).read_text()
        prestart.render(out,dict(non_capture_ms=500,restore_only_ms=30000),policy_source,'a'*64)
        for text in out.values(): ast.parse(text)
        self.assertIn('record_separator_zero=False',out['operator-r01/runtime_io.py'])
        driver=out['operator-r01/cutover_driver.py']
        for unchanged in ("protection.assert_schema_pair(self.task_schema,envelope['schema_before'])",
                          "protection.assert_schema_pair(self.task_schema,envelope['schema_after'])",
                          "protection.validate_protection(ledger,self.c['require_uid277'])",
                          "evidence_module=evidence,evidence_module_sha256=auth_capture.MODULE_SHA256,key=self.key",
                          "self.compare(self.cold if self.cold is not None else self.prehold,recovered)"):
            self.assertIn(unchanged,driver)
        tree=ast.parse(driver);cls=next(n for n in tree.body if isinstance(n,ast.ClassDef) and n.name=='Driver')
        methods={n.name:ast.unparse(n) for n in cls.body if isinstance(n,ast.FunctionDef)}
        self.assertLess(methods['preflight'].index('wait_prehold_quiet('),methods['preflight'].index("self.capture('prehold'"))
        self.assertEqual(methods['preflight'].count("self.capture('prehold'"),1)
        self.assertIn('self.natural_wait_deadline',methods['drain_prepare'])
        self.assertIn('min(self.natural_wait_deadline,',methods['drain_prepare'])
        self.assertIn('forwarding_physical_quiet(',methods['drain_prepare'])
        self.assertLess(methods['launch_bridge'].index('natural_wait_expired_before_bridge_launch'),
                        methods['launch_bridge'].index('directory.mkdir('))
        self.assertLess(methods['drain_prepare'].index('natural_wait_expired_before_nginx_forwarding'),
                        methods['drain_prepare'].index('self.nginx_switch(True)'))
        self.assertIn('ordinary_recovery_failed=True',driver)
        self.assertLess(driver.index("durable(self.j.path/'FAILED.json'"),
                        driver.index('try: self.restore_prestart_only()'))
        with self.assertRaisesRegex(ValueError,'source_fragment_changed'):
            prestart.render(out,dict(non_capture_ms=500,restore_only_ms=30000),policy_source,'a'*64)

    @unittest.skipUnless((PRESTART_LIBRARY/'operator-r01/runtime_io.py').is_file(),
                         'pinned local source text required')
    def test_actual_pg_adapter_default_stays_text_and_explicit_batch_uses_one_ro_rr_transaction(self):
        out={name:(PRESTART_LIBRARY/name).read_text() for name in
             ('operator-r01/runtime_io.py','operator-r01/cutover_driver.py')}
        prestart.render(out,dict(non_capture_ms=500,restore_only_ms=30000),
                        Path(prestart.__file__).read_text(),'a'*64)
        tree=ast.parse(out['operator-r01/runtime_io.py'])
        pg_class=next(node for node in tree.body if isinstance(node,ast.ClassDef) and node.name=='PG')
        calls=[]
        def command(argv,**kwargs):
            calls.append((argv,kwargs));return b'{}\0{}\0' if '--record-separator-zero' in argv else b'{}\n'
        namespace=dict(need=prestart.need,command=command)
        exec(compile(ast.Module(body=[pg_class],type_ignores=[]),'<pure-PG-adapter>','exec'),namespace)
        pg=namespace['PG'].__new__(namespace['PG']);pg.database='synthetic'
        pg.cfg=dict(id='syntheticPG',socket_directory='/synthetic');pg.timeout=lambda:1
        pg.user='synthetic';pg.password='synthetic-not-a-real-secret'
        self.assertEqual(pg.query(database=pg.database,sql='SELECT 1',max_result_bytes=100),b'{}\n')
        sql='BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\nSELECT AUTH;\nCOMMIT;\n'
        self.assertEqual(prestart.capture_pair(pg,sql,'SELECT LEDGER',100,100),(b'{}',b'{}'))
        self.assertNotIn('--record-separator-zero',calls[0][0])
        self.assertEqual(calls[1][0].count('--record-separator-zero'),1)
        statement=calls[1][1]['stdin'].decode()
        self.assertEqual(statement.count('BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;'),1)
        self.assertEqual(statement.count('COMMIT;'),1)
        self.assertIn('SELECT AUTH;',statement)
        self.assertIn('SELECT LEDGER',statement)

    @unittest.skipUnless((PRESTART_LIBRARY/'operator-r01/cutover_driver.py').is_file(),
                         'pinned local source text required')
    def test_nonparent_bridge_close_observes_gone_once_without_inventing_exit_code(self):
        out={name:(PRESTART_LIBRARY/name).read_text() for name in
             ('operator-r01/runtime_io.py','operator-r01/cutover_driver.py')}
        prestart.render(out,dict(non_capture_ms=500,restore_only_ms=30000),
                        Path(prestart.__file__).read_text(),'a'*64)
        tree=ast.parse(out['operator-r01/cutover_driver.py'])
        cls=next(node for node in tree.body if isinstance(node,ast.ClassDef) and node.name=='Driver')
        method=next(node for node in cls.body if isinstance(node,ast.FunctionDef) and node.name=='close_idle_bridge')
        events=[]; signals=[]; observations=iter((True,False,False))
        namespace=dict(need=prestart.need,time=types.SimpleNamespace(monotonic=lambda:1,sleep=lambda _:None),
            same_proc=lambda _:next(observations),sha_file=lambda _:'bridgeSHA',FIXED_BRIDGE='bridgeSHA',
            os=types.SimpleNamespace(kill=lambda *args:signals.append(args)),signal=types.SimpleNamespace(SIGTERM=15),
            GAUGES=('active','queued','queued_reserved_bytes','buffered_reserved_bytes'),
            INCIDENTS=('rejected','upstream_errors','prepare_aborts','commit_alarms'))
        exec(compile(ast.Module(body=[method],type_ignores=[]),'<pure-close-method>','exec'),namespace)
        state=dict(mode='forwarding',alarm='',deadline_unix_nano=0,rejected=0,upstream_errors=0,
                   prepare_aborts=0,commit_alarms=0,active=0,queued=0,queued_reserved_bytes=0,
                   buffered_reserved_bytes=0,proxy_idle=True)
        d=types.SimpleNamespace(c=dict(timing=dict(postopen_drain_ms=1000)),state=lambda:state,
            clean_state=lambda *args:None,bridge_identity=dict(pid=1,birth=2),bridge_child=None,
            j=types.SimpleNamespace(event=lambda *args:events.append(args)))
        namespace['close_idle_bridge'](d,[])
        self.assertEqual(signals,[(1,15)])
        absent=next(row[1] for row in events if row[0]=='nonparent-bridge-absence-observed')
        self.assertIsNone(absent['exit_code'])
        self.assertTrue(absent['exit_status_not_observed'])

    def driver_for_restore(self, running=False, confirmed=False):
        """Execute only the newly rendered method with inert in-memory adapters."""
        namespace=dict(need=prestart.need,restore_bridge_state=prestart.restore_bridge_state,
            incident_lock_held=lambda _:True,sha_file=lambda _:'a'*64,
            decode=json.loads,durable=lambda *args:args[1],time=types.SimpleNamespace(monotonic=lambda:1000.0),
            PRESTART_RESTORE_ONLY_BUDGET_MS=30000,quote=lambda x,**_:x,
            INCIDENTS=('rejected','upstream_errors','prepare_aborts','commit_alarms'),
            compare_recovered_receipts=lambda actual,expected,degraded:self.assertEqual(actual,expected))
        text='class Driver:\n'+prestart.RESTORE_METHOD
        exec(compile(text,'<pure-new-restore-method>','exec'),namespace)
        d=namespace['Driver'](); calls=[]
        old=dict(Id='old',Name='/api',Image='image',State=dict(Running=running,Pid=10 if running else 0,
                 ExitCode=0,OOMKilled=False),RestartCount=0)
        candidate=dict(Id='candidate',Name='/new',State=dict(Status='created',Running=False,Pid=0,
                      StartedAt='0001-01-01T00:00:00Z'),RestartCount=0)
        d.c=dict(recovery=dict(enabled=True),runtime=dict(old=dict(id='old',source='old-source',version='old-v'),
            candidate=dict(id='candidate',name='new')),bridge=dict(backend='127.0.0.1:1'),
            timing=dict(hold_ms=11000),public_base='https://synthetic.invalid')
        d.j=types.SimpleNamespace(path=Path('/not-used'),event=lambda *x:calls.append(x))
        d.docker=types.SimpleNamespace(inspect=lambda cid:old if cid=='old' else candidate)
        d.old=old; d.env={}; namespace['environment']=lambda _:{ }
        d.old_exited=True;d.candidate_may_write=False;d.inflight=None;d.resumed=False
        d.incident_lock_identity=('unused',1,1);d.commit_epoch=3;d.deadline=100;d.hold_start=900
        d.old_recovery_start_confirmed=confirmed;d.cold=dict(full='cold');d.nginx_master=None
        d.before_receipts=dict(original='receipt');d.degraded_old_health=None
        bridge=dict(mode='committed_hold',epoch=4,deadline_unix_nano=0,alarm=prestart.EXPIRY_ALARM,
                    rejected=2,upstream_errors=0,prepare_aborts=0,commit_alarms=1)
        failure=dict(old_exited=True,candidate_may_write=False,inflight=None,resumed=False,
                     observations=dict(bridge=bridge))
        namespace['private_read']=lambda _:json.dumps(failure).encode()
        d.state=lambda:dict(bridge)
        d.assert_bindings=lambda actual,expected,active:actual
        d.protected=lambda:calls.append(('protected',))
        d.one_writer=lambda active=None:calls.append(('one_writer',active))
        d.no_pg_activity=lambda:calls.append(('no_pg_activity',))
        d.ready=lambda _:calls.append(('ready',))
        d.capture=lambda phase,source:calls.append(('capture',phase)) or dict(full='warm')
        d.compare=lambda before,after:calls.append(('compare',before,after))
        d.receipts=lambda *args:d.before_receipts
        d.docker_mutate=lambda label,path:calls.append(('docker_mutate',label,path))
        # Actual fixed984 /resume returns this bounded control envelope, not
        # the /state counters. Cleanup must use the verified pre-resume state.
        d.mutate=lambda *args:calls.append(('resume',)) or dict(mode='forwarding',epoch=5,
                                                            deadline_unix_nano=0,alarm='')
        d.nginx_switch=lambda _:calls.append(('nginx_restore',))
        d.close_idle_bridge=lambda *args,**kwargs:calls.append(('bridge_close',kwargs['recovery_incidents']))
        return d,calls,candidate,namespace

    def test_restore_only_continues_confirmed_old_start_without_second_start(self):
        d,calls,_,_=self.driver_for_restore(running=True,confirmed=True)
        d.restore_prestart_only()
        self.assertFalse(any(row[0]=='docker_mutate' for row in calls))
        self.assertEqual(sum(row[0]=='resume' for row in calls),1)
        self.assertIn(('bridge_close',dict(rejected=2,upstream_errors=0,prepare_aborts=0,commit_alarms=1)),calls)
        self.assertTrue(d.resumed)
        with self.assertRaises(ValueError):d.restore_prestart_only()

    def test_restore_only_keeps_already_written_ordinary_receipts_and_CPU_proof(self):
        d,calls,_,namespace=self.driver_for_restore(running=True,confirmed=True)
        written={'recovered':b'original ordinary receipt','recovered-public':b'original ordinary public receipt'}
        original=copy.deepcopy(written);labels=[];cpu={'original_cpu503_sha256':'a'*64}
        d.degraded_old_health=cpu
        def receipts(label,*args):
            if label in written:raise FileExistsError('original receipt already exists')
            labels.append(label);written[label]=b'new separate restore receipt';return d.before_receipts
        d.receipts=receipts
        namespace['compare_recovered_receipts']=lambda actual,expected,degraded:calls.append(('CPU_proof',degraded))
        d.restore_prestart_only()
        self.assertEqual(labels,['restore-only-recovered','restore-only-recovered-public'])
        self.assertEqual({k:written[k]for k in original},original)
        self.assertIn(('CPU_proof',None),calls)
        self.assertEqual(d.restore_only_prior_degraded_old_health,cpu);self.assertTrue(d.resumed)

    def test_restore_only_public_health_inherits_original_absolute_deadline(self):
        d,calls,_,namespace=self.driver_for_restore(running=True,confirmed=True)
        clock=[1000.0];namespace['time']=types.SimpleNamespace(monotonic=lambda:clock[0])
        d.ready=lambda _:clock.__setitem__(0,1010.0)
        d.restore_prestart_only()
        self.assertEqual(d.postopen_health_deadline,1030)
        self.assertIsNone(d.restore_only_deadline)

    @unittest.skipUnless((PRESTART_LIBRARY/'operator-r01/cutover_driver.py').is_file(),
                         'pinned local source text required')
    def test_restore_only_receipt_semantics_keep_old_proofs_separate_and_reject_unknown(self):
        out={name:(PRESTART_LIBRARY/name).read_text() for name in
             ('operator-r01/runtime_io.py','operator-r01/cutover_driver.py')}
        prestart.render(out,dict(non_capture_ms=500,restore_only_ms=30000),
                        Path(prestart.__file__).read_text(),'a'*64)
        tree=ast.parse(out['operator-r01/cutover_driver.py'])
        cls=next(n for n in tree.body if isinstance(n,ast.ClassDef)and n.name=='Driver')
        method=next(n for n in cls.body if isinstance(n,ast.FunctionDef)and n.name=='receipts')
        functions=[n for n in tree.body if isinstance(n,ast.FunctionDef)and n.name in
            ('known_cpu503','old_degraded_restore_allowed','postopen_old_health_get','pointer','compare_recovered_receipts')]
        cpu=b'{"error":{"code":"system_cpu_overloaded"}}';ok=b'{"data":{"marker":"preserved"}}'
        old={'contract':'old_only_known_cpu_503_v1','http_status':503,'name':'performance','phase':'recovered','body_sha256':'a'*64}
        case={'name':'performance','path':'/v1/media-v2/models','stable_pointers':['/data/marker']}
        anonymous={'name':'anonymous-performance','path':'/v1/media-v2/models'}
        def fixture(responses):
            clock=[1000.0];calls=[];records={'OLD-RECOVERY-ACTUAL-CPU503':copy.deepcopy(old)}
            def snapshot(label,value):
                if label in records:raise FileExistsError('original proof exists')
                records[label]=copy.deepcopy(value);return value
            def get(*args):
                calls.append(args)
                if not args[2]:return 401,b'{"error":"unauthorized"}'
                return responses.pop(0)
            namespace=dict(need=prestart.need,GateError=ValueError,json=json,decode=json.loads,
                base64=base64,hashlib=hashlib,binding=types.SimpleNamespace(OLD_SOURCE='old-source'),
                OLD_RECOVERY_HEALTH_CONTRACT='old_only_known_cpu_503_v1',get_url=get,
                service_receipts=lambda:[anonymous],verify_denial=lambda path,status,raw:self.assertEqual(status,401),
                time=types.SimpleNamespace(monotonic=lambda:clock[0],time=lambda:10000,sleep=lambda seconds:clock.__setitem__(0,clock[0]+seconds)))
            exec(compile(ast.Module(body=functions+[method],type_ignores=[]),'<pure-original-receipt-semantics>','exec'),namespace)
            d=types.SimpleNamespace(c=dict(domain='synthetic',receipts=[case],recovery_health_contract='old_only_known_cpu_503_v1',
                runtime=dict(old=dict(source='old-source'))),header_cache={'performance':{'Authorization':'synthetic-no-credential'}},
                j=types.SimpleNamespace(event=lambda *args:None,snapshot=snapshot),degraded_old_health=None,
                recovering=True,candidate_may_write=False,inflight=None,old_exited=True,resumed=False,
                old_recovery_start_confirmed=True,restore_only_attempted=True,recovered_old=False,
                postopen_health_deadline=None,before_receipts={'performance':{'/data/marker':'preserved'}},timeout=lambda:10)
            return d,namespace,records,calls,clock
        # Run the real restore-only caller with the actual rendered receipts
        # and comparison functions: an ordinary proof must not decide today's
        # GET outcome, while its original file/history reference stays intact.
        for first_status,first_body in ((503,cpu),(200,ok)):
            pd,n,records,calls,_=fixture([(first_status,first_body),(200,ok)])
            d,_,_,restore_namespace=self.driver_for_restore(running=True,confirmed=True)
            d.c.update(domain='synthetic',receipts=[case],recovery_health_contract='old_only_known_cpu_503_v1')
            d.header_cache=pd.header_cache;d.timeout=pd.timeout;d.before_receipts=pd.before_receipts
            d.degraded_old_health=copy.deepcopy(old);d.j.snapshot=pd.j.snapshot
            d.receipts=types.MethodType(n['receipts'],d)
            restore_namespace['compare_recovered_receipts']=n['compare_recovered_receipts']
            d.restore_prestart_only()
            with self.subTest(original_503_then_current=first_status):
                self.assertTrue(d.resumed);self.assertEqual(d.restore_only_prior_degraded_old_health,old)
                self.assertEqual(records['OLD-RECOVERY-ACTUAL-CPU503'],old)
                if first_status==200:self.assertIsNone(d.degraded_old_health)
                else:self.assertEqual(d.degraded_old_health['phase'],'restore-only-recovered')
        d,n,records,calls,_=fixture([(503,cpu)])
        rows=n['receipts'](d,'restore-only-recovered','http://synthetic.invalid')
        self.assertEqual(rows,{})
        self.assertEqual(records['OLD-RECOVERY-ACTUAL-CPU503'],old)
        self.assertEqual(d.degraded_old_health['phase'],'restore-only-recovered')
        self.assertIn('RESTORE-ONLY-OLD-RECOVERY-ACTUAL-CPU503',records)
        self.assertEqual(len(calls),1)  # Original degraded rule skips anonymous second call.
        d,n,records,calls,_=fixture([(200,ok)])
        self.assertEqual(n['receipts'](d,'restore-only-recovered','http://synthetic.invalid'),d.before_receipts)
        self.assertIsNone(d.degraded_old_health);self.assertEqual(records['OLD-RECOVERY-ACTUAL-CPU503'],old)
        for change in ('unknown','new-writer','wrong-old-source'):
            d,n,records,calls,_=fixture([(503,b'{"error":{"code":"unknown"}}'if change=='unknown'else cpu)])
            if change=='new-writer':d.candidate_may_write=True
            if change=='wrong-old-source':d.c['runtime']['old']['source']='other-source'
            with self.subTest(change=change),self.assertRaises(ValueError):n['receipts'](d,'restore-only-recovered','http://synthetic.invalid')
            self.assertEqual(records,{'OLD-RECOVERY-ACTUAL-CPU503':old})
        d,n,records,calls,clock=fixture([(503,cpu),(200,ok)])
        d.resumed=d.recovered_old=True;d.postopen_health_deadline=1000.75
        records['POSTOPEN-OLD-HEALTH-ATTEMPT-1']={'ordinary_proof':'unchanged'}
        self.assertEqual(n['receipts'](d,'restore-only-recovered-public','http://synthetic.invalid'),d.before_receipts)
        self.assertEqual(d.postopen_health_deadline,1000.75)
        self.assertEqual(records['POSTOPEN-OLD-HEALTH-ATTEMPT-1'],{'ordinary_proof':'unchanged'})
        self.assertIn('RESTORE-ONLY-POSTOPEN-OLD-HEALTH-ATTEMPT-1',records)
        self.assertEqual(len([c for c in calls if c[2]]),2)
        self.assertTrue(all(c[3]<=.75 for c in calls if c[2]))
        d,n,records,calls,clock=fixture([(200,ok)])
        d.resumed=d.recovered_old=True;d.postopen_health_deadline=999
        with self.assertRaises(ValueError):n['receipts'](d,'restore-only-recovered-public','http://synthetic.invalid')
        self.assertEqual(calls,[])

    @unittest.skipUnless((PRESTART_LIBRARY/'operator-r01/runtime_io.py').is_file(),
                         'pinned local source text required')
    def test_snapshot_digest_reuses_exact_canonical_bytes_only_after_durable_validation(self):
        out={name:(PRESTART_LIBRARY/name).read_text() for name in
             ('operator-r01/runtime_io.py','operator-r01/cutover_driver.py')}
        prestart.render(out,dict(non_capture_ms=500,restore_only_ms=30000),
                        Path(prestart.__file__).read_text(),'a'*64)
        files={};opened={};calls=[];fault=[None];count=[10]
        class MemoryPath:
            def __init__(self,path):self.value=path.value if isinstance(path,MemoryPath)else str(path)
            def __truediv__(self,name):return MemoryPath(self.value+'/'+name)
            @property
            def parent(self):return MemoryPath(self.value.rsplit('/',1)[0])
            def read_bytes(self):
                calls.append(('readback',self.value))
                if fault[0]=='wrong':return b'{"truth":2}\n'
                if fault[0]=='equal-different-type':return b'{"truth":true}\n'
                if fault[0]=='decode':return b'not JSON'
                return files[self.value]
        class Writer:
            def __init__(self,fd):self.fd=fd
            def __enter__(self):return self
            def __exit__(self,*args):return False
            def write(self,raw):files[opened[self.fd]]=raw;calls.append(('write',raw))
            def flush(self):calls.append(('flush',self.fd))
            def fileno(self):return self.fd
        def opening(path,flags,mode=None):
            count[0]+=1;opened[count[0]]=MemoryPath(path).value
            if flags&os.O_EXCL and opened[count[0]]in files:raise FileExistsError('existing snapshot')
            calls.append(('open',flags,mode));return count[0]
        def sync(fd):
            calls.append(('fsync',fd))
            if fault[0]=='fsync':raise OSError('synthetic fsync failure')
        fake_os=types.SimpleNamespace(open=opening,fdopen=lambda fd,_:Writer(fd),fsync=sync,
            close=lambda fd:calls.append(('close',fd)),O_WRONLY=os.O_WRONLY,O_CREAT=os.O_CREAT,
            O_EXCL=os.O_EXCL,O_NOFOLLOW=os.O_NOFOLLOW,O_RDONLY=os.O_RDONLY,O_DIRECTORY=os.O_DIRECTORY)
        names={'canonical','decode','unique','durable'}
        nodes=[n for n in ast.parse(out['operator-r01/runtime_io.py']).body if isinstance(n,ast.FunctionDef)and n.name in names]
        namespace=dict(json=json,hashlib=hashlib,os=fake_os,Path=MemoryPath,need=prestart.need)
        exec(compile(ast.Module(body=nodes,type_ignores=[]),'<pure-durable-with-memory-files>','exec'),namespace)
        journal=next(n for n in ast.parse(out['operator-r01/cutover_driver.py']).body if isinstance(n,ast.ClassDef)and n.name=='Journal')
        exec(compile(ast.Module(body=[journal],type_ignores=[]),'<pure-Journal-snapshot>','exec'),namespace)
        value={'zh':'字','truth':1};expected=json.dumps(value,sort_keys=True,separators=(',',':'),ensure_ascii=True,allow_nan=False).encode()
        self.assertEqual(namespace['durable'](MemoryPath('/memory/default'),value),value)
        calls.clear()
        readback,digest=namespace['durable'](MemoryPath('/memory/optional'),value,return_digest=True)
        self.assertEqual(readback,value);self.assertEqual(digest,hashlib.sha256(expected).hexdigest())
        self.assertNotEqual(digest,hashlib.sha256(expected+b'\n').hexdigest())
        self.assertEqual(files['/memory/optional'],expected+b'\n')
        self.assertEqual(sum(c[0]=='fsync'for c in calls),2)
        self.assertEqual(sum(c[0]=='readback'for c in calls),1)
        canonical_function=namespace['canonical'];encoded=[]
        namespace['canonical']=lambda v:encoded.append(v)or canonical_function(v)
        obj=namespace['Journal'].__new__(namespace['Journal']);obj.path=MemoryPath('/memory/journal');obj.snapshot_digests={}
        self.assertEqual(obj.snapshot('good',value),value)
        self.assertEqual(encoded,[value])
        self.assertEqual(obj.snapshot_digests,{'good':digest})
        for failure in ('wrong','equal-different-type','decode','fsync'):
            fault[0]=failure
            with self.subTest(failure=failure),self.assertRaises((ValueError,OSError)):
                obj.snapshot('failed-'+failure,{'truth':1})
            self.assertEqual(obj.snapshot_digests,{'good':digest})
        fault[0]=None
        saved=namespace['durable'];namespace['durable']=lambda *args,**kw:({'wrong':True},'f'*64)
        with self.assertRaisesRegex(ValueError,'durable_readback_differs'):obj.snapshot('deep-equality',value)
        self.assertEqual(obj.snapshot_digests,{'good':digest});namespace['durable']=saved
        driver=ast.parse(out['operator-r01/cutover_driver.py'])
        cls=next(n for n in driver.body if isinstance(n,ast.ClassDef)and n.name=='Driver')
        capture=ast.unparse(next(n for n in cls.body if isinstance(n,ast.FunctionDef)and n.name=='capture'))
        self.assertIn("self.j.snapshot_digests[phase + '-task-finance']",capture)
        self.assertNotIn('digest(ledger)',capture)

    def test_restore_only_stopped_old_captures_missing_cold_then_starts_once(self):
        d,calls,_,_=self.driver_for_restore();d.cold=None
        d.restore_prestart_only()
        starts=[row for row in calls if row[0]=='docker_mutate']
        self.assertEqual(starts,[('docker_mutate','restore-only-old-current-DB-once','/containers/old/start')])
        self.assertLess(calls.index(('capture','restore-only-authoritative-cold')),
                        calls.index(starts[0]))

    def test_restore_only_unknown_candidate_or_inflight_never_starts_or_resumes(self):
        for condition in ('inflight','candidate','unconfirmed-running','proof'):
            d,calls,candidate,_=self.driver_for_restore(running=condition=='unconfirmed-running')
            if condition=='inflight':d.inflight='old-start-POSSIBLE'
            if condition=='candidate':candidate['State']['Pid']=10
            if condition=='proof':d.compare=lambda *_:(_ for _ in ()).throw(ValueError('full_proof_failed'))
            with self.subTest(condition=condition),self.assertRaises(ValueError):d.restore_prestart_only()
            if condition!='proof':self.assertFalse(any(row[0]=='docker_mutate' for row in calls))
            self.assertFalse(any(row[0]=='resume' for row in calls))

    def test_restore_only_unknown_resume_cannot_be_reissued_or_start_old_twice(self):
        d,calls,_,_=self.driver_for_restore(running=True,confirmed=True)
        def unknown(*args):
            calls.append(('resume-unknown',));d.inflight='restore-only-resume-old'
            raise TimeoutError('original acknowledgement unknown')
        d.mutate=unknown
        with self.assertRaises(TimeoutError):d.restore_prestart_only()
        with self.assertRaises(ValueError):d.restore_prestart_only()
        self.assertEqual(sum(row[0]=='resume-unknown' for row in calls),1)
        self.assertFalse(any(row[0]=='docker_mutate' for row in calls))

    @unittest.skipUnless((PRESTART_LIBRARY/'operator-r01/cutover_driver.py').is_file(),
                         'pinned local source text required')
    def test_normal_recovery_runs_first_and_failed_is_durable_before_restore_only(self):
        out={name:(PRESTART_LIBRARY/name).read_text() for name in
             ('operator-r01/runtime_io.py','operator-r01/cutover_driver.py')}
        prestart.render(out,dict(non_capture_ms=500,restore_only_ms=30000),
                        Path(prestart.__file__).read_text(),'a'*64)
        tree=ast.parse(out['operator-r01/cutover_driver.py'])
        cls=next(node for node in tree.body if isinstance(node,ast.ClassDef) and node.name=='Driver')
        method=next(node for node in cls.body if isinstance(node,ast.FunctionDef) and node.name=='execute')
        for inflight in (None,'unknown-start-POSSIBLE'):
            calls=[];written={}
            class GateError(RuntimeError):pass
            def durable(path,value):
                calls.append(('durable',path.name));written[path.name]=value;return value
            namespace=dict(GateError=GateError,durable=durable)
            exec(compile(ast.Module(body=[method],type_ignores=[]),'<pure-execute-method>','exec'),namespace)
            d=types.SimpleNamespace(old_exited=True,candidate_may_write=False,resumed=False,
                inflight=inflight,old_signal_possible=True,recovered_old=False,bridge_identity=None,
                incident_warm_verified=None,c=dict(recovery=dict(enabled=True),runtime=dict(old=dict(id='old'),
                candidate=dict(id='new'))),j=types.SimpleNamespace(path=Path('/not-used'),event=lambda *x:calls.append(x)))
            d.preflight=lambda:None;d.launch_bridge=lambda:None;d.drain_prepare=lambda:None
            d.switch=lambda:(_ for _ in ()).throw(GateError('original_phase_cutoff'))
            def ordinary():
                calls.append(('ordinary',));raise GateError('recovery_would_exceed_11s')
            d.recover_before_start=ordinary
            d.restore_prestart_only=lambda:calls.append(('restore-only',))
            d.docker=types.SimpleNamespace(inspect=lambda _:dict(State=dict(Running=False),RestartCount=0))
            with self.subTest(inflight=inflight),self.assertRaisesRegex(GateError,'original_phase_cutoff'):
                namespace['execute'](d)
            self.assertEqual(written['FAILED.json']['error_code'],'original_phase_cutoff')
            if inflight is None:
                self.assertLess(calls.index(('ordinary',)),calls.index(('durable','FAILED.json')))
                self.assertLess(calls.index(('durable','FAILED.json')),calls.index(('restore-only',)))
            else:
                self.assertNotIn(('ordinary',),calls);self.assertNotIn(('restore-only',),calls)


class PureReleaseSourceTests(unittest.TestCase):
    def test_13s_policy_requires_full_prestart_exact_overhead_and_original_recovery(self):
        self.assertIsNone(factory.selected_hold_budget_policy({}))
        good=dict(hold_budget_policy='bounded_hold_13000_v1',
            prestart_protection_policy=prestart.POLICY,prestart_non_capture_budget_ms=750)
        self.assertEqual(factory.selected_hold_budget_policy(good),'bounded_hold_13000_v1')
        for changed in ({'hold_budget_policy':'unknown'},
                        dict(good,prestart_protection_policy=None),
                        dict(good,prestart_non_capture_budget_ms=500),
                        dict(good,prestart_non_capture_budget_ms=True),
                        dict(good,recovery_allocation_policy=factory.RECOVERY_ALLOCATION_POLICY)):
            with self.subTest(changed=changed),self.assertRaises(ValueError):
                factory.selected_hold_budget_policy(changed)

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

    def test_changed_frontend_requires_its_own_normal_build_and_exact_source_log(self):
        raws={name:Path(row['path']).read_text() for name,row in self.closed['artifact_refs'].items()}
        manifest=json.loads(raws['SOURCE-MANIFEST.json'])
        changed=next(r for r in manifest['tracked_files'] if r['path'].startswith('web/src/'))
        changed['sha256']='1'*64
        raws['SOURCE-MANIFEST.json']=factory.canonical(manifest).decode()
        closure=json.loads(raws['BUILD-CLOSURE.json'])
        baseline=json.loads(raws['FRONTEND-BASELINE.json'])
        log=b'$ rsbuild build\nready   built in 1.2s\n'
        proof=dict(command=['bun','run','build'],exit=0,source=manifest['source'],
            web_source_sha256=factory.sha(factory.canonical({r['path']:r['sha256'] for r in manifest['tracked_files']
                                                           if r['path'].startswith('web/')})),
            log=dict(path='/synthetic/own-frontend-build.log',sha256=factory.sha(log)))
        baseline['frontend_build_result']=proof
        raws['FRONTEND-BASELINE.json']=factory.canonical(baseline).decode()
        physical=json.loads(raws['FRONTEND-PHYSICAL-IDENTITY.json'])
        physical['frontend_baseline_manifest_sha256']=factory.sha(raws['FRONTEND-BASELINE.json'].encode())
        raws['FRONTEND-PHYSICAL-IDENTITY.json']=factory.canonical(physical).decode()
        closure.update(frontend_origin='own_normal_frontend_build',old_frontend_reused=False,
            source_manifest_sha256=factory.sha(raws['SOURCE-MANIFEST.json'].encode()),
            frontend_baseline_manifest_sha256=factory.sha(raws['FRONTEND-BASELINE.json'].encode()),
            frontend_physical_identity_sha256=factory.sha(raws['FRONTEND-PHYSICAL-IDENTITY.json'].encode()))
        raws['BUILD-CLOSURE.json']=factory.canonical(closure).decode()
        config=dict(self.config,source_manifest={'sha256':closure['source_manifest_sha256']})
        with self.assertRaisesRegex(ValueError,'frontend_source_changed'):
            factory.application_build(config,self.original,raws,'actual_five_normal_build')
        config['frontend_build_policy']=factory.FRONTEND_BUILD_POLICY
        original_read=factory.read
        def read(path,expected=None,maximum=8<<20):
            if path==proof['log']['path']:
                self.assertEqual(expected,factory.sha(log));return log
            return original_read(path,expected,maximum)
        with patch.object(factory,'read',side_effect=read):
            app=factory.application_build(config,self.original,raws,'actual_five_normal_build')
        self.assertEqual(app['source'],manifest['source'])
        self.assertIn(changed['path'],{r['path'] for r in app['changed_files']})
        # Current output may legitimately have different bytes, but its source,
        # actual compiler log and physical before/after proof may not be guessed.
        for key,value in [('source','0'*40),('web_source_sha256','0'*64),('exit',None)]:
            with self.subTest(key=key):
                bad=copy.deepcopy(baseline);bad['frontend_build_result'][key]=value
                bad_raws=dict(raws,**{'FRONTEND-BASELINE.json':factory.canonical(bad).decode()})
                physical_bad=copy.deepcopy(physical)
                physical_bad['frontend_baseline_manifest_sha256']=factory.sha(bad_raws['FRONTEND-BASELINE.json'].encode())
                bad_raws['FRONTEND-PHYSICAL-IDENTITY.json']=factory.canonical(physical_bad).decode()
                closure_bad=copy.deepcopy(closure)
                closure_bad['frontend_baseline_manifest_sha256']=physical_bad['frontend_baseline_manifest_sha256']
                closure_bad['frontend_physical_identity_sha256']=factory.sha(bad_raws['FRONTEND-PHYSICAL-IDENTITY.json'].encode())
                bad_raws['BUILD-CLOSURE.json']=factory.canonical(closure_bad).decode()
                with patch.object(factory,'read',side_effect=read),self.assertRaises(ValueError):
                    factory.application_build(config,self.original,bad_raws,'actual_five_normal_build')

    def test_platform_refund_policy_preserves_original_proofs_and_adds_whole_resolution_rows(self):
        original,_=self.render()
        self.config.update(platform_refund_protection_policy=refund_protection.POLICY,
            platform_refund_protection_source_sha256=factory.sha(Path(refund_protection.__file__).read_bytes()))
        with patch('builtins.exec',side_effect=AssertionError('rendering executes no source')):
            out,_=self.render()
        self.assertEqual(len(out),39)
        source=out['operator-r01/protection.py']
        self.assertIn("len(relations) == 3",source)
        self.assertIn("'public.media_platform_refunds'::regclass",source)
        self.assertIn("'platform_refund_receipt_id' in names",source)
        self.assertIn("sha256(convert_to(to_jsonb(p)::text,'UTF8'))",source)
        self.assertIn('public.media_platform_refunds IN ACCESS SHARE MODE',source)
        seed=out['seeder/main.go']
        self.assertIn('database is not fresh for one-shot seed',seed)
        self.assertIn('synthetic platform refund table already exists',seed)
        self.assertIn('model.DB.AutoMigrate(&model.MediaPlatformRefund{})',seed)
        self.assertLess(seed.index('database is not fresh for one-shot seed'),
                        seed.index('synthetic additive closing column failed'))
        # Only the newly emitted pure validators are executed. The original
        # validators remain authoritative and must be invoked for both sides.
        tree=ast.parse(source)
        selected=[node for node in tree.body if isinstance(node,ast.FunctionDef)
                  and node.name in ('validate_protection','compare_protection')]
        self.assertEqual(len(selected),2)
        calls=[]
        def validate(snapshot,required):calls.append(('validate',required))
        def compare(cold,warm,required):
            calls.append(('compare',required));return {'original_full_proofs':True}
        namespace=dict(need=factory.need,_original_validate_protection=validate,
                       _original_compare_protection=compare)
        exec(compile(ast.Module(body=selected,type_ignores=[]),'<pure-full-refund-validators>','exec'),namespace)
        before={'platform_refunds':[{'id':1,'sha256':'a'*64}]}
        result=namespace['compare_protection'](before,copy.deepcopy(before),True)
        self.assertTrue(result['original_full_proofs'])
        self.assertEqual(result['platform_refund_full_rows_preserved'],1)
        self.assertIn(('compare',True),calls)
        self.assertEqual(calls.count(('validate',True)),2)
        for rows in (None,[{'id':1,'sha256':'b'*64}],[],
                     [{'id':1,'sha256':'a'*64},{'id':1,'sha256':'a'*64}]):
            with self.subTest(rows=rows),self.assertRaises(ValueError):
                namespace['compare_protection'](before,{'platform_refunds':rows},True)
        # Run the exact original pure validators too: an extra field must not
        # be assumed compatible merely because stubs accepted its arguments.
        reference={}
        exec(compile(self.original['operator-r01/reference_protection.py'],
                     '<frozen-pure-reference-protection>','exec'),reference)
        actual=dict(need=factory.need,
            _original_validate_protection=reference['validate_protection'],
            _original_compare_protection=reference['compare_protection'])
        exec(compile(ast.Module(body=selected,type_ignores=[]),'<pure-wrapped-exact-validators>','exec'),actual)
        snap={k:[] for k in ('policy_channels','policy_abilities','policy_options','native_quotes',
            'native_assets','native_uploads','h3_admissions','media_admissions','h3_pools','media_pools',
            'fundings','events','allocations','uid277_tasks','uid277_admissions','uid277_fundings',
            'uid277_allocations','uid277_events')}
        snap.update(captured_server_epoch=1,platform_refunds=copy.deepcopy(before['platform_refunds']),
            tasks=[dict(id=1,task_id='synthetic-original',user_id=1,channel_id=1,quota=0,status='UNKNOWN',
                start_time=0,updated_at=1,identity_hash='1'*64,funding_request_id='',h3_admission_id='',
                media_admission_id='',has_provider_receipt=False)])
        result=actual['compare_protection'](snap,copy.deepcopy(snap),False)
        self.assertEqual(result['original_task_rows'],1)
        self.assertEqual(result['platform_refund_full_rows_preserved'],1)
        self.config.pop('platform_refund_protection_policy')
        self.config.pop('platform_refund_protection_source_sha256')
        self.assertEqual(self.render()[0],original)

    def test_platform_refund_task_projection_keeps_complete_original_DTO_and_keyed_memberships(self):
        self.config['snapshot_planner_policy']=factory.SNAPSHOT_PLANNER_POLICY
        original,_=self.render()
        self.config.update(platform_refund_protection_policy=refund_protection.POLICY,
            platform_refund_protection_source_sha256=factory.sha(Path(refund_protection.__file__).read_bytes()))
        out,_=self.render()
        before=original['operator-r01/protection.py'];after=out['operator-r01/protection.py']
        reference={}
        exec(compile(self.original['operator-r01/reference_protection.py'],
                     '<frozen-pure-membership-reference>','exec'),reference)
        def rendered_sql(text):
            nodes=[node for node in ast.parse(text).body if isinstance(node,ast.FunctionDef)
                   and node.name in ('_replace_once','_optimized_sql','_task_projection_sql')]
            namespace=dict(need=factory.need,reference_protection_sql=reference['protection_sql'])
            exec(compile(ast.Module(body=nodes,type_ignores=[]),'<pure-keyed-memberships>','exec'),namespace)
            return namespace['_optimized_sql']('t.id AS id')
        old_sql=rendered_sql(before);new_sql=rendered_sql(after)
        replacements=(
            ('SELECT f.* FROM wallet_funding_requests f JOIN selected_funding_ids s ON s.id=f.id',
             'SELECT f.* FROM wallet_funding_requests f WHERE f.id = ANY(ARRAY(SELECT id FROM selected_funding_ids))'),
            ('SELECT e.* FROM wallet_funding_events e JOIN selected_funding_ids f ON f.id=e.funding_request_id',
             'SELECT e.* FROM wallet_funding_events e WHERE e.funding_request_id = ANY(ARRAY(SELECT id FROM selected_funding_ids))'),
            ('SELECT a.* FROM wallet_funding_allocations a JOIN selected_funding_ids f ON f.id=a.funding_request_id',
             'SELECT a.* FROM wallet_funding_allocations a WHERE a.funding_request_id = ANY(ARRAY(SELECT id FROM selected_funding_ids))'))
        expected=old_sql
        for old,new in replacements:
            self.assertEqual(expected.count(old),1)
            expected=expected.replace(old,new,1)
            self.assertIn(new,new_sql)
        marker="'tasks',coalesce((SELECT json_agg(x) FROM ("
        end_marker=") x),'[]'::json),'h3_admissions'"
        start=expected.index(marker)+len(marker);end=expected.index(end_marker,start)
        dto=expected[start:end]
        old_from='FROM tasks t JOIN parsed_tasks p ON p.id=t.id CROSS JOIN LATERAL '
        new_from="FROM tasks t CROSS JOIN LATERAL (SELECT coalesce(t.private_data::jsonb,'{}'::jsonb) AS private_json OFFSET 0) p CROSS JOIN LATERAL "
        projection=dto.replace(old_from,new_from,1)
        self.assertIn('WITH task_projection AS MATERIALIZED (\n      '+projection,new_sql)
        self.assertIn('SELECT DISTINCT user_id,funding_request_id AS request_id FROM task_projection',new_sql)
        self.assertIn(marker+'SELECT * FROM task_projection ORDER BY id'+end_marker,new_sql)
        self.assertNotIn('parsed_tasks',new_sql)
        # Every protected part after tasks, including the original UID277
        # full-row hashes, is identical rather than inferred from row counts.
        self.assertEqual(new_sql[new_sql.index(end_marker):],expected[expected.index(end_marker):])
        # The task DTO itself has no new/dropped field or modified expression.
        self.assertEqual(projection.replace(new_from,old_from,1),dto)
        # Selection remains purpose-agnostic, DISTINCT/UNION and the fixed
        # UID277 rows are retained; every output/hash expression is identical.
        self.assertIn('r.user_id=f.user_id AND r.request_id=f.request_id',new_sql)
        self.assertIn('SELECT f.id FROM wallet_funding_requests f WHERE EXISTS '
                      '(SELECT 1 FROM task_funding_refs r WHERE r.user_id=f.user_id AND r.request_id=f.request_id)',new_sql)
        self.assertNotIn('SELECT f.id FROM wallet_funding_requests f JOIN task_funding_refs',new_sql)
        self.assertIn('UNION SELECT f.id FROM wallet_funding_requests f WHERE f.id IN (733227,733229,733435,733563)',new_sql)
        for setting in ('SET LOCAL jit=off;','SET LOCAL enable_mergejoin=off;',
                        'SET LOCAL enable_nestloop=off;','SET LOCAL enable_hashjoin=on;'):
            self.assertIn(setting,before);self.assertIn(setting,after)
        for old,_ in replacements+(
            ('SELECT f.id FROM wallet_funding_requests f JOIN task_funding_refs r ON r.user_id=f.user_id AND r.request_id=f.request_id',''),):
            for changed in (before.replace(old,old.replace('SELECT','SELECT /* changed */',1),1),before+old):
                with self.subTest(old=old,changed=changed[-60:]),self.assertRaisesRegex(ValueError,'platform_refund_protection_fragment_changed'):
                    refund_protection.render(changed)

    def test_platform_refund_cursor_changes_only_result_transport_after_all_original_assertions(self):
        original,_=self.render()
        self.config.update(platform_refund_protection_policy=refund_protection.POLICY,
            platform_refund_protection_source_sha256=factory.sha(Path(refund_protection.__file__).read_bytes()))
        out,_=self.render()
        def capture(text):
            calls=[]
            nodes=[n for n in ast.parse(text).body if isinstance(n,ast.FunctionDef)
                   and n.name in ('_sql_text','capture_sql')]
            namespace=dict(hashlib=__import__('hashlib'),json=json,need=factory.need,
                validate_schema_closure=lambda value:calls.append(value),
                schema_closure_sql=lambda:'SELECT synthetic_complete_schema',
                protection_sql=lambda _:'''SELECT '{"duplicate":1,"duplicate":2}'::json''')
            exec(compile(ast.Module(body=nodes,type_ignores=[]),'<pure-complete-cursor-capture>','exec'),namespace)
            result=namespace['capture_sql']({'synthetic_schema':True})
            self.assertEqual(calls,[{'synthetic_schema':True}])
            return result
        before=original['operator-r01/protection.py'];after=out['operator-r01/protection.py']
        expected=capture(before)
        changes=(
            ('LOCK TABLE public.tasks,public.wallet_funding_requests IN ACCESS SHARE MODE;',
             'LOCK TABLE public.tasks,public.wallet_funding_requests,public.media_platform_refunds IN ACCESS SHARE MODE;'),
            ("    to_regclass('wallet_funding_requests') IS DISTINCT FROM to_regclass('public.wallet_funding_requests')\n",
             "    to_regclass('wallet_funding_requests') IS DISTINCT FROM to_regclass('public.wallet_funding_requests') OR\n"
             "    to_regclass('media_platform_refunds') IS DISTINCT FROM to_regclass('public.media_platform_refunds')\n"),
            ('DECLARE schema_before jsonb; schema_after jsonb; ledger json;',
             "DECLARE schema_before jsonb; schema_after jsonb; ledger json;\n        capture_cursor refcursor := 'release_complete_capture';"),
            ("PERFORM set_config('harnes.task_capture_envelope',json_build_object(\n   'schema_before',schema_before,'ledger',ledger,'schema_after',schema_after)::text,true);",
             "OPEN capture_cursor NO SCROLL FOR SELECT json_build_object(\n   'schema_before',schema_before,'ledger',ledger,'schema_after',schema_after);"),
            ("SELECT current_setting('harnes.task_capture_envelope')::json",
             'FETCH ALL FROM release_complete_capture;\nCLOSE release_complete_capture'))
        for old,new in changes:
            self.assertEqual(expected.count(old),1);expected=expected.replace(old,new,1)
        actual=capture(after);self.assertEqual(actual,expected)
        self.assertLess(actual.index("complete_schema_closure_changed_after_capture"),actual.index('OPEN capture_cursor'))
        self.assertLess(actual.index('$captureca711$;'),actual.index('FETCH ALL FROM'))
        self.assertTrue(actual.endswith('CLOSE release_complete_capture'))
        self.assertIn('IF ledger IS NULL OR pg_column_size(ledger)>33554432 THEN',actual)
        self.assertNotIn('WITH HOLD',actual);self.assertNotIn('harnes.task_capture_envelope',actual)
        for fragment,keyword in ((changes[2][0],'DECLARE'),(changes[3][0],'PERFORM'),(changes[4][0],'SELECT')):
            for changed in (before.replace(fragment,fragment.replace(keyword,keyword+' /* changed */',1),1),before+fragment):
                with self.subTest(fragment=fragment[:30]),self.assertRaisesRegex(ValueError,'platform_refund_protection_fragment_changed'):
                    refund_protection.render(changed)

    def test_platform_refund_semijoin_keeps_pair_null_empty_and_fixed_union_semantics(self):
        # The source predicate is checked above; this compact relational
        # counterexample protects its DISTINCT-pair/existential contract.
        refs={(53,'same'),(54,'other'),(53,''),(None,'same')}
        fundings=[(1,53,'same'),(2,54,'same'),(3,53,'other'),(4,54,'other'),
                  (5,53,''),(6,54,''),(7,53,None),(8,None,'same'),(733227,99,'fixed')]
        def match(user,request,ref_user,ref_request):
            return user is not None and request is not None and ref_user is not None and ref_request is not None and user==ref_user and request==ref_request
        joined=[f[0] for f in fundings for user,request in refs if match(f[1],f[2],user,request)]
        semi=[f[0] for f in fundings if any(match(f[1],f[2],user,request)for user,request in refs)]
        self.assertEqual(joined,semi);self.assertEqual(set(semi)|{733227},{1,4,5,733227})
        wrong_request_only={f[0]for f in fundings if f[2] in {r[1]for r in refs}}
        wrong_user_only={f[0]for f in fundings if f[1] in {r[0]for r in refs}}
        self.assertNotEqual(set(semi),wrong_request_only);self.assertNotEqual(set(semi),wrong_user_only)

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
    def test_13s_profile_renders_all_five_case_consumers_and_default_is_unchanged(self):
        original,_=factory.load_templates(self.config())
        same=dict(original)
        factory.render_hold_budget(same,None,Path(prestart.__file__).read_text())
        self.assertEqual(same,original)
        out=dict(original)
        factory.render_hold_budget(out,'bounded_hold_13000_v1',Path(prestart.__file__).read_text())
        template=json.loads(out['templates-r09/PREPARE-INPUT.UNARMED.template.json'])
        self.assertEqual(template['hold_budget_policy'],'bounded_hold_13000_v1')
        self.assertEqual(template['driver_timing'],dict(
            json.loads(original['templates-r09/PREPARE-INPUT.UNARMED.template.json'])['driver_timing'],
            hold_ms=13000,client_budget_ms=14000))
        changed={name for name in out if out[name]!=original[name]}
        self.assertEqual(changed,{'templates-r09/PREPARE-INPUT.UNARMED.template.json',
            'operator-r01/cutover_driver.py','qualifier-r05/harness.py',
            'production-r01/PRODUCER.py','production-r01/CREATE-ONLY.py','case-runner-r09/case_chain.py',
            'templates-r09/verify_aggregate.py'})
        for name in changed:
            if name.endswith('.py'):
                ast.parse(out[name])
                self.assertIn('bounded_hold_13000_v1',out[name])
                self.assertNotRegex(out[name].replace("'within_11s':elapsed<=11000",''),
                                    r'(?<![0-9A-Za-z_])11000(?![0-9A-Za-z_])')
        self.assertIn("'hold_budget_policy':self.c.get('hold_budget_policy')",out['operator-r01/cutover_driver.py'])
        self.assertNotIn("'within_11s':True",out['operator-r01/cutover_driver.py'])
        self.assertIn("'within_11s':elapsed<=11000",out['operator-r01/cutover_driver.py'])
        driver_tree=ast.parse(out['operator-r01/cutover_driver.py'])
        event=next(node for node in ast.walk(driver_tree) if isinstance(node,ast.Call)
                   and isinstance(node.func,ast.Attribute) and node.func.attr=='event'
                   and node.args and isinstance(node.args[0],ast.Constant) and node.args[0].value=='actual-hold')
        measured=eval(compile(ast.Expression(event.args[1]),'<pure-hold-event>','eval'),
                      dict(elapsed=12000,self=types.SimpleNamespace(c=dict(
                          hold_budget_policy='bounded_hold_13000_v1',
                          timing=dict(hold_ms=13000,client_budget_ms=14000)))))
        self.assertFalse(measured['within_11s']);self.assertTrue(measured['within_declared_hold'])
        q=dict(status='ACTUAL_SYNTHETIC_CRITICAL_PATH_PASS',bundle_sha256='bundle',
            candidate_elf_sha256='elf',nginx_qualified=True,hold_ms=12999,
            hold_budget_policy='bounded_hold_13000_v1',hold_limit_ms=13000,
            declared_client_budget_ms=14000,client_budget_is_declaration=True)
        for path,label in (('production-r01/PRODUCER.py','actual_native_aggregate_required'),
                           ('production-r01/CREATE-ONLY.py','actual_native_critical_PASS_required')):
            producer=ast.parse(out[path])
            gate=next(node.args[0] for node in ast.walk(producer) if isinstance(node,ast.Call)
                      and len(node.args)==2 and isinstance(node.args[1],ast.Constant) and node.args[1].value==label)
            expression=compile(ast.Expression(gate),'<pure-producer-native-gate>','eval')
            q['candidate_performance_actual200_required']=True
            namespace=dict(q=q,BUNDLE='bundle',ELF='elf',math=__import__('math'))
            self.assertTrue(eval(expression,namespace))
            for key in ('hold_budget_policy','hold_limit_ms','declared_client_budget_ms','client_budget_is_declaration'):
                with self.subTest(path=path,key=key):
                    self.assertFalse(eval(expression,dict(namespace,q=dict(q,**{key:None}))))
        for path in ('operator-r01/runtime_io.py','operator-r01/protection.py','qualifier-r05/fault_wrapper.py'):
            self.assertEqual(out[path],original[path])
        with self.assertRaisesRegex(ValueError,'unknown_hold_budget_policy'):
            factory.render_hold_budget(dict(original),'unbounded',Path(prestart.__file__).read_text())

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
        config.update(hold_budget_policy='bounded_hold_13000_v1',
            prestart_protection_policy=prestart.POLICY,
            prestart_protection_source_sha256=factory.sha(Path(prestart.__file__).read_bytes()),
            prestart_non_capture_budget_ms=750,prestart_restore_only_budget_ms=30000)
        with patch.object(factory,'reference',side_effect=reference), \
                patch.object(factory,'application_build',return_value=app), \
                patch.object(factory,'fresh_baseline',return_value=(factory.canonical(baseline).decode(),baseline,caps,old)), \
                patch('builtins.exec',side_effect=AssertionError('no generated code executes')):
            profiled,profile_report=factory.prepare(config)
        for metadata in (profile_report,json.loads(profiled['binding.json'])):
            self.assertEqual(metadata['hold_budget_policy'],'bounded_hold_13000_v1')
            self.assertEqual(metadata['hold_limit_ms'],13000)
            self.assertEqual(metadata['declared_client_budget_ms'],14000)
            self.assertIs(metadata['client_budget_is_declaration'],True)
        self.assertIs(profile_report['hold_budget_runtime_qualified'],False)
        self.assertEqual(profile_report['planned_qualification_cases'],list(factory.selected_cases(config)))
        self.assertEqual(profiled['operator-r01/protection.py'],out['operator-r01/protection.py'])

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


SUCCESSOR_LIBRARY = EVIDENCE / 'media-unconfirmed-billing-20261226-432326f8/stage18-whole-sources-r09'


@unittest.skipUnless((SUCCESSOR_LIBRARY/'SOURCE-GENERATION-RECEIPT.json').is_file(),
                     'reviewed current-parent source library required')
class SuccessorLibraryTests(unittest.TestCase):
    def config(self):
        config=InheritedFiveCaseLibraryTests.config(self)
        config.update(template_directory=str(SUCCESSOR_LIBRARY),
            template_receipt={'path':str(SUCCESSOR_LIBRARY/'SOURCE-GENERATION-RECEIPT.json'),
                              'sha256':factory.SUCCESSOR_TEMPLATE_RECEIPT_SHA},
            hold_budget_policy=factory.HOLD_BUDGET_POLICY,
            prestart_protection_policy=prestart.POLICY,
            prestart_protection_source_sha256=factory.sha(Path(prestart.__file__).read_bytes()),
            prestart_non_capture_budget_ms=750, prestart_restore_only_budget_ms=30000,
            frontend_build_policy=factory.FRONTEND_BUILD_POLICY,
            platform_refund_protection_policy=refund_protection.POLICY,
            platform_refund_protection_source_sha256=factory.sha(Path(refund_protection.__file__).read_bytes()))
        return config

    def test_current_parent_library_preserves_all_hashes_without_executing_old_sources(self):
        config=self.config()
        with patch('builtins.exec',side_effect=AssertionError('no historical source executes')):
            original,receipt=factory.load_templates(config)
        self.assertEqual(len(original),39)
        self.assertEqual(receipt['app_source'],'5322dd6c4f817cf7521c9581f7a07dd9d2b13867')
        self.assertEqual({name:factory.sha(raw.encode()) for name,raw in original.items()},receipt['sources'])
        for name,changed in (
                ('snapshot_planner_policy',None),('new_writer_incident_recovery',None),
                ('hold_budget_policy',None),('prestart_protection_policy',None),
                ('frontend_build_policy',None),('platform_refund_protection_policy',None),
                ('platform_refund_protection_source_sha256','0'*64),
                ('prestart_protection_source_sha256','0'*64),
                ('runtime_policy_sha256','0'*64),('prestart_non_capture_budget_ms',500),
                ('recovery_allocation_policy',factory.RECOVERY_ALLOCATION_POLICY)):
            with self.subTest(name=name),self.assertRaises(ValueError):
                factory.load_templates(dict(config,**{name:changed}))
        changed=copy.deepcopy(config)
        changed['template_receipt']['sha256']='0'*64
        with self.assertRaisesRegex(ValueError,'unreviewed_template_receipt'):
            factory.load_templates(changed)
        changed=dict(config,request_id=receipt['request_id'])
        with self.assertRaisesRegex(ValueError,'historical_request_must_not_replay'):
            factory.load_templates(changed)

    def test_successor_requires_the_current_parent_not_the_original_63_baseline(self):
        config=self.config()
        original,receipt=factory.load_templates(config)
        build=json.loads(original['artifacts/BUILD-CLOSURE.json'])
        baseline=json.loads(original['baseline.json'])
        caps=json.loads(original['service-caps.json'])
        live=baseline['live'];api=baseline['services']['api']
        baseline['request_id']=config['request_id']
        live.update(source=receipt['app_source'],elf=build['artifact_sha256'],
                    used=40<<30,available=30<<30)
        api['image']=receipt['candidate_image']
        caps[api['name'].lstrip('/')]['image']=api['image']
        docs={'/synthetic/baseline':baseline,'/synthetic/service-caps':caps}
        def reference(row,expected=None):
            value=docs[row['path']]
            return factory.canonical(value),copy.deepcopy(value)
        with patch.object(factory,'reference',side_effect=reference):
            _,_,_,old=factory.fresh_baseline(config,receipt,original)
            self.assertEqual(old['source'],receipt['app_source'])
            self.assertEqual(old['elf'],build['artifact_sha256'])
            for key,value in (('source','63f3675a3fa3841bd3f2d508acd0c1e40355f8c6'),
                              ('elf','0'*64)):
                with self.subTest(key=key):
                    before=live[key];live[key]=value
                    with self.assertRaisesRegex(ValueError,'fresh_current_application_identity_required'):
                        factory.fresh_baseline(config,receipt,original)
                    live[key]=before
            live['used']=93<<30;live['available']=7<<30
            with self.assertRaisesRegex(ValueError,'strict93_positive1GiB_growth_floor3GiB_required'):
                factory.fresh_baseline(config,receipt,original)

    def test_reviewed_polling_successor_is_exact_and_other_protected_sources_remain_strict(self):
        config=self.config()
        original,_=factory.load_templates(config)
        parent=json.loads(original['artifacts/SOURCE-MANIFEST.json'])
        files=factory.manifest_files(parent)
        files['service/task_polling.go']=factory.H3_POLLING_SUCCESSOR_SHA
        closure=factory.reviewed_protected_source_closure(
            config,original,parent,factory.H3_RECEIPT_SUCCESSOR_SOURCE,files)
        old=factory.constants(original['operator-r01/reference_protection.py'])['ASSET_SOURCE_CLOSURE']
        self.assertEqual(closure['old'],old['old'])
        self.assertEqual(closure['candidate'],dict(old['candidate'],**{
            'service/task_polling.go':factory.H3_POLLING_SUCCESSOR_SHA}))
        for name in ('service/task_polling.go','service/media_generation_asset.go','service/auth_session.go'):
            with self.subTest(name=name),self.assertRaisesRegex(ValueError,'protected_app_source_changed:'+re.escape(name)):
                factory.reviewed_protected_source_closure(config,original,parent,
                    factory.H3_RECEIPT_SUCCESSOR_SOURCE,dict(files,**{name:'0'*64}))
        for changed_config,changed_parent,source in (
                (dict(config,template_receipt=dict(config['template_receipt'],sha256=factory.FIVE_CASE_TEMPLATE_RECEIPT_SHA)),
                 parent,factory.H3_RECEIPT_SUCCESSOR_SOURCE),
                (config,dict(parent,source='63f3675a3fa3841bd3f2d508acd0c1e40355f8c6'),factory.H3_RECEIPT_SUCCESSOR_SOURCE),
                (config,parent,'e'*40)):
            with self.subTest(source=source,parent=changed_parent['source']),self.assertRaisesRegex(
                    ValueError,'protected_app_source_changed:service/task_polling.go'):
                factory.reviewed_protected_source_closure(changed_config,original,changed_parent,source,files)
        # Unreviewed hints cannot authorize a different candidate file.
        with self.assertRaisesRegex(ValueError,'protected_app_source_changed:service/task_polling.go'):
            factory.reviewed_protected_source_closure(dict(config,protected_source_overrides={
                'service/task_polling.go':'0'*64}),original,parent,factory.H3_RECEIPT_SUCCESSOR_SOURCE,
                dict(files,**{'service/task_polling.go':'0'*64}))

    def test_successor_rebinds_once_and_keeps_qualified_policy_bodies_and_five_cases(self):
        config=self.config()
        original,receipt=factory.load_templates(config)
        build=json.loads(original['artifacts/BUILD-CLOSURE.json'])
        baseline=json.loads(original['baseline.json'])
        caps=json.loads(original['service-caps.json'])
        image=json.loads(Path(receipt['current_image_config_ref']['path']).read_bytes())
        old=dict(source=receipt['app_source'],version=build['version'],cid='d'*64,
                 pid=222222,birth=333333,elf=build['artifact_sha256'],
                 image=receipt['candidate_image'],log_config=policy.bounded_api_host_config({})['LogConfig'])
        image['Labels']['org.opencontainers.image.revision']=old['source']
        config['approved_image_config_sha256']=policy.image_config_sha256(image)
        baseline['request_id']=config['request_id']
        baseline['live'].update(cid=old['cid'],pid=old['pid'],birth=old['birth'],source=old['source'])
        source_files=factory.manifest_files(json.loads(original['artifacts/SOURCE-MANIFEST.json']))
        source_files['service/task_polling.go']=factory.H3_POLLING_SUCCESSOR_SHA
        source_files['synthetic/new-unprotected-source.go']='a'*64
        asset_closure=factory.reviewed_protected_source_closure(config,original,
            json.loads(original['artifacts/SOURCE-MANIFEST.json']),factory.H3_RECEIPT_SUCCESSOR_SOURCE,source_files)
        app=dict(source=factory.H3_RECEIPT_SUCCESSOR_SOURCE,version='new-synthetic-version',elf='f'*64,bytes=123456,
                 count=build['source_tracked_count']+1,main='a'*64,
                 frontend_count=build['frontend_files'],changed_files=[],asset_source_closure=asset_closure)
        normal_reference=factory.reference
        def reference(row,expected=None):
            if row['path']=='/synthetic/image-config':
                return factory.canonical(image),copy.deepcopy(image)
            if row['path'].startswith('/synthetic/'):
                return b'{}',{}
            return normal_reference(row,expected)
        # These are pure source-rendering inputs, not runtime qualification or
        # a claim that the synthetic baseline/build was observed in production.
        with patch.object(factory,'reference',side_effect=reference), \
                patch.object(factory,'application_build',return_value=app), \
                patch.object(factory,'fresh_baseline',return_value=(factory.canonical(baseline).decode(),baseline,caps,old)), \
                patch('builtins.exec',side_effect=AssertionError('no generated source executes')):
            out,report=factory.prepare(config)
        plan=json.loads(out['templates-r09/FOUR-CASE-PLAN-R09.json'])
        self.assertEqual([row['case'] for row in plan['cases']],list(factory.selected_cases(config)))
        self.assertEqual([row['api_port'] for row in plan['cases']],[59000,59004,59008,59012,59016])
        self.assertEqual(len(out),39)
        self.assertEqual(out['operator-r01/cutover_driver.py'].count('def recover_verified_new_writer_incident('),1)
        self.assertEqual(out['operator-r01/cutover_driver.py'].count('def validate_hold_budget('),1)
        self.assertEqual(out['operator-r01/cutover_driver.py'].count('PRESTART_PROTECTION_POLICY_SHA256 = '),1)
        self.assertEqual(out['operator-r01/protection.py'].count('_original_validate_protection = validate_protection'),1)
        self.assertIn("need(cold['platform_refunds']==warm['platform_refunds']",out['operator-r01/protection.py'])
        self.assertEqual(out['operator-r01/protection.py'].count('SET LOCAL jit=off;'),1)
        self.assertIn('LOCK TABLE public.tasks,public.wallet_funding_requests,public.media_platform_refunds IN ACCESS SHARE MODE;',
                      out['operator-r01/protection.py'])
        self.assertNotIn('AddColumn(',out['seeder/main.go'])
        self.assertNotIn('AutoMigrate(',out['seeder/main.go'])
        self.assertIn('HasColumn(&model.WalletFundingRequest{}, "PlatformRefundReceiptID")',out['seeder/main.go'])
        self.assertIn('platformRefunds == 0',out['seeder/main.go'])
        self.assertIn('database is not fresh for one-shot seed',out['seeder/main.go'])
        reference_path='operator-r01/reference_protection.py'
        old_assets=factory.constants(original[reference_path])['ASSET_SOURCE_CLOSURE']
        new_assets=factory.constants(out[reference_path])['ASSET_SOURCE_CLOSURE']
        self.assertEqual(new_assets['old'],old_assets['old'])
        self.assertEqual(new_assets['candidate'],dict(old_assets['candidate'],**{
            'service/task_polling.go':factory.H3_POLLING_SUCCESSOR_SHA}))
        self.assertEqual(factory.assignments(out[reference_path],{'ASSET_SOURCE_CLOSURE':old_assets}),
                         original[reference_path])
        self.assertEqual(factory.constants(out['qualifier-r05/qualifier_binding.py'])[
            'OPERATOR_REFERENCE_PROTECTION_SHA256'],factory.sha(out[reference_path].encode()))
        qb=factory.constants(out['qualifier-r05/qualifier_binding.py'])
        auth=factory.constants(out['operator-r01/auth_capture.py'])['AUTH_SOURCE_CLOSURE']
        self.assertEqual(qb['AUTH_SHA256'],factory.sha(factory.canonical(auth)))
        self.assertEqual(qb['ASSET_SHA256'],factory.sha(factory.canonical(new_assets)))
        # Exercise the actual compound semantic-closure admission expression,
        # rather than only checking the enclosing reference module's file SHA.
        harness=ast.parse(out['qualifier-r05/harness.py'])
        gate=next(node.args[0] for node in ast.walk(harness) if isinstance(node,ast.Call)
                  and isinstance(node.func,ast.Name) and node.func.id=='need' and len(node.args)==2
                  and isinstance(node.args[1],ast.Constant)
                  and node.args[1].value=='reviewed_exact_auth_and_asset_closures_required')
        expression=compile(ast.Expression(gate),'<pure-harness-source-closure-gate>','eval')
        namespace=dict(operator=types.SimpleNamespace(
            binding=types.SimpleNamespace(**factory.constants(out['operator-r01/release_binding.py'])),
            auth_capture=types.SimpleNamespace(AUTH_SOURCE_CLOSURE=auth),
            protection=types.SimpleNamespace(ASSET_SOURCE_CLOSURE=new_assets)),
            CANDIDATE_SOURCE=app['source'],OLD_SOURCE=old['source'],binding=types.SimpleNamespace(**qb),
            digest=lambda value:factory.sha(factory.canonical(value)),files=source_files,
            self=types.SimpleNamespace(config=dict(auth_files_sha256=auth,asset_cleanup_sources=new_assets)))
        self.assertTrue(eval(expression,namespace))
        for key in ('AUTH_SHA256','ASSET_SHA256'):
            with self.subTest(semantic_digest=key):
                self.assertFalse(eval(expression,dict(namespace,binding=types.SimpleNamespace(**dict(qb,**{key:'0'*64})))))
        original_qb=factory.constants(original['qualifier-r05/qualifier_binding.py'])
        self.assertNotEqual(qb['ASSET_SHA256'],original_qb['ASSET_SHA256'])
        self.assertFalse(eval(expression,dict(namespace,binding=types.SimpleNamespace(**dict(qb,
            ASSET_SHA256=original_qb['ASSET_SHA256'])))))
        for name,text in out.items():
            if name.startswith('artifacts/'):
                continue
            self.assertNotIn(receipt['request_id'],text)
            if name.endswith('.py'):ast.parse(text)
        for metadata in (report,json.loads(out['binding.json'])):
            self.assertEqual(metadata['hold_budget_policy'],factory.HOLD_BUDGET_POLICY)
            self.assertEqual(metadata['hold_limit_ms'],13000)
            self.assertEqual(metadata['declared_client_budget_ms'],14000)
        self.assertEqual(report['template_application_parent'],receipt['app_source'])
        self.assertEqual(report['planned_qualification_cases'],list(factory.selected_cases(config)))
        for key in ('execution','approvals','operation_nonces','database_creations','network','production_changes'):
            self.assertEqual(report[key],0)
        self.assertIs(report['hold_budget_runtime_qualified'],False)


H3_RESPONSE_LIBRARY = EVIDENCE / 'h3-receipt-association-20261227-9317a8c5/stage4-whole-sources-r02'


@unittest.skipUnless((H3_RESPONSE_LIBRARY/'SOURCE-GENERATION-RECEIPT.json').is_file(),
                     'reviewed H3 response application source library required')
class H3ResponseLibraryTests(unittest.TestCase):
    def config(self):
        config=SuccessorLibraryTests.config(self)
        config.update(template_directory=str(H3_RESPONSE_LIBRARY),
            template_receipt={'path':str(H3_RESPONSE_LIBRARY/'SOURCE-GENERATION-RECEIPT.json'),
                              'sha256':factory.H3_RESPONSE_TEMPLATE_RECEIPT_SHA})
        return config

    def test_response_library_is_exact_and_preserves_all_required_policy_markers(self):
        config=self.config()
        with patch('builtins.exec',side_effect=AssertionError('historical source must not execute')):
            original,receipt=factory.load_templates(config)
        self.assertEqual((receipt['app_source'],receipt['deployment_source']),
            (factory.H3_RECEIPT_SUCCESSOR_SOURCE,factory.H3_RESPONSE_TEMPLATE_DEPLOYMENT_SOURCE))
        self.assertEqual(len(original),39)
        self.assertEqual({name:factory.sha(raw.encode()) for name,raw in original.items()},receipt['sources'])
        for name,value in (('hold_budget_policy',None),('prestart_non_capture_budget_ms',500),
                           ('platform_refund_protection_policy',None),
                           ('new_writer_incident_recovery',None),
                           ('recovery_allocation_policy',factory.RECOVERY_ALLOCATION_POLICY)):
            with self.subTest(name=name),self.assertRaises(ValueError):
                factory.load_templates(dict(config,**{name:value}))
        with self.assertRaisesRegex(ValueError,'historical_request_must_not_replay'):
            factory.load_templates(dict(config,request_id=receipt['request_id']))

    def test_response_library_promotes_only_exact_current_polling_bytes_to_old_role(self):
        config=self.config();original,_=factory.load_templates(config)
        parent=json.loads(original['artifacts/SOURCE-MANIFEST.json'])
        files=factory.manifest_files(parent)
        closure=factory.reviewed_protected_source_closure(config,original,parent,'e'*40,files)
        prior=factory.constants(original['operator-r01/reference_protection.py'])['ASSET_SOURCE_CLOSURE']
        self.assertEqual(closure['candidate'],prior['candidate'])
        self.assertEqual(closure['old'],dict(prior['old'],**{
            'service/task_polling.go':factory.H3_POLLING_SUCCESSOR_SHA}))
        for name in ('service/task_polling.go','service/media_generation_asset.go','service/auth_session.go'):
            with self.subTest(name=name),self.assertRaisesRegex(ValueError,'protected_app_source_changed:'):
                factory.reviewed_protected_source_closure(config,original,parent,'e'*40,
                    dict(files,**{name:'0'*64}))
        with self.assertRaisesRegex(ValueError,'reviewed_H3_response_parent_binding_changed'):
            factory.reviewed_protected_source_closure(config,original,
                dict(parent,source=factory.H3_RECEIPT_PARENT_SOURCE),'e'*40,files)

    def test_response_parent_renders_new_five_case_scope_without_duplicate_schema_or_policy_overlay(self):
        config=self.config();original,receipt=factory.load_templates(config)
        build=json.loads(original['artifacts/BUILD-CLOSURE.json'])
        baseline=json.loads(original['baseline.json']);caps=json.loads(original['service-caps.json'])
        image=json.loads(Path(receipt['current_image_config_ref']['path']).read_bytes())
        old=dict(source=receipt['app_source'],version=build['version'],cid='d'*64,
                 pid=222222,birth=333333,elf=build['artifact_sha256'],image=receipt['candidate_image'],
                 log_config=policy.bounded_api_host_config({})['LogConfig'])
        image['Labels']['org.opencontainers.image.revision']=old['source']
        config['approved_image_config_sha256']=policy.image_config_sha256(image)
        baseline['request_id']=config['request_id']
        baseline['live'].update(cid=old['cid'],pid=old['pid'],birth=old['birth'],source=old['source'])
        parent=json.loads(original['artifacts/SOURCE-MANIFEST.json'])
        files=factory.manifest_files(parent)
        closure=factory.reviewed_protected_source_closure(config,original,parent,'e'*40,files)
        app=dict(source='e'*40,version='new-synthetic-version',elf='f'*64,bytes=123456,
            count=build['source_tracked_count']+1,main='a'*64,frontend_count=build['frontend_files'],
            changed_files=[],asset_source_closure=closure)
        normal_reference=factory.reference
        def reference(row,expected=None):
            if row['path']=='/synthetic/image-config':
                return factory.canonical(image),copy.deepcopy(image)
            if row['path'].startswith('/synthetic/'):
                return b'{}',{}
            return normal_reference(row,expected)
        # Only the rendering layer is exercised; these inputs grant no
        # application build, baseline, runtime or production qualification.
        with patch.object(factory,'reference',side_effect=reference), \
                patch.object(factory,'application_build',return_value=app), \
                patch.object(factory,'fresh_baseline',return_value=(factory.canonical(baseline).decode(),baseline,caps,old)), \
                patch('builtins.exec',side_effect=AssertionError('generated source must not execute')):
            out,report=factory.prepare(config)
        plan=json.loads(out['templates-r09/FOUR-CASE-PLAN-R09.json'])
        self.assertEqual([row['case'] for row in plan['cases']],list(factory.selected_cases(config)))
        self.assertEqual([row['api_port'] for row in plan['cases']],[59000,59004,59008,59012,59016])
        self.assertEqual(len(out),39)
        self.assertNotIn('AddColumn(',out['seeder/main.go'])
        self.assertNotIn('AutoMigrate(',out['seeder/main.go'])
        self.assertEqual(out['seeder/main.go'].count('database is not fresh for one-shot refund seed'),1)
        driver=out['operator-r01/cutover_driver.py']
        self.assertEqual(driver.count('def validate_hold_budget('),1)
        self.assertEqual(driver.count('def recover_verified_new_writer_incident('),1)
        protection=out['operator-r01/protection.py']
        self.assertEqual(protection.count('_original_validate_protection = validate_protection'),1)
        self.assertIn("need(cold['platform_refunds']==warm['platform_refunds']",protection)
        assets=factory.constants(out['operator-r01/reference_protection.py'])['ASSET_SOURCE_CLOSURE']
        self.assertEqual(assets['old'],assets['candidate'])
        self.assertEqual(assets,closure)
        qb=factory.constants(out['qualifier-r05/qualifier_binding.py'])
        self.assertEqual(qb['ASSET_SHA256'],factory.sha(factory.canonical(assets)))
        self.assertEqual(qb['ASSET_SHA256'],factory.sha(factory.canonical(closure)))
        self.assertEqual(report['template_application_parent'],factory.H3_RECEIPT_SUCCESSOR_SOURCE)
        self.assertEqual(report['hold_limit_ms'],13000)
        self.assertEqual(report['prestart_protection_budgets'],{'non_capture_ms':750,'restore_only_ms':30000})
        for name,text in out.items():
            if not name.startswith('artifacts/'):
                self.assertNotIn(receipt['request_id'],text)
            if name.endswith('.py'):ast.parse(text)
        for name in ('execution','approvals','operation_nonces','database_creations','network','production_changes'):
            self.assertEqual(report[name],0)


H3_BALANCE_LIBRARY = EVIDENCE / 'h3-402-task6434-20261227-a9a17767/stage2-whole-a4-r01'
H3_BALANCE_RECEIPT_SHA = '8172ca6a06f5640aab189da1163ba0ef2b7e164160ca4ee01c8723b3bf6f6969'
H3_BALANCE_SOURCE = 'a4a03bc42f8dd2f84f473e7559b9f79b7a921739'


@unittest.skipUnless((H3_BALANCE_LIBRARY/'SOURCE-GENERATION-RECEIPT.json').is_file(),
                     'reviewed current a4 balance-receipt source library required')
class H3BalanceLibraryTests(unittest.TestCase):
    def config(self):
        config=SuccessorLibraryTests.config(self)
        config.update(template_directory=str(H3_BALANCE_LIBRARY),
            template_receipt={'path':str(H3_BALANCE_LIBRARY/'SOURCE-GENERATION-RECEIPT.json'),
                              'sha256':H3_BALANCE_RECEIPT_SHA})
        return config

    def test_a4_parent_keeps_exact_reviewed_sources_and_all_policies(self):
        config=self.config()
        with patch('builtins.exec',side_effect=AssertionError('historical source must not execute')):
            original,receipt=factory.load_templates(config)
        self.assertEqual((receipt['app_source'],receipt['deployment_source']),
                         (H3_BALANCE_SOURCE,H3_BALANCE_SOURCE))
        self.assertEqual(len(original),39)
        self.assertEqual({name:factory.sha(raw.encode()) for name,raw in original.items()},receipt['sources'])
        for name,value in (('hold_budget_policy',None),('new_writer_incident_recovery',None),
                           ('snapshot_planner_policy',None),('prestart_non_capture_budget_ms',500),
                           ('frontend_build_policy',None),('platform_refund_protection_policy',None),
                           ('recovery_allocation_policy',factory.RECOVERY_ALLOCATION_POLICY)):
            with self.subTest(name=name),self.assertRaises(ValueError):
                factory.load_templates(dict(config,**{name:value}))
        with self.assertRaisesRegex(ValueError,'historical_request_must_not_replay'):
            factory.load_templates(dict(config,request_id=receipt['request_id']))

    def test_a4_fresh_baseline_and_protected_closure_do_not_accept_prior_writer(self):
        config=self.config();original,receipt=factory.load_templates(config)
        parent=json.loads(original['artifacts/SOURCE-MANIFEST.json'])
        files=factory.manifest_files(parent)
        closure=factory.reviewed_protected_source_closure(config,original,parent,'e'*40,files)
        previous=factory.constants(original['operator-r01/reference_protection.py'])['ASSET_SOURCE_CLOSURE']
        self.assertEqual(closure,previous)
        self.assertEqual(closure['old'],closure['candidate'])
        for name in ('service/task_polling.go','service/media_generation_asset.go','service/auth_session.go'):
            with self.subTest(name=name),self.assertRaisesRegex(ValueError,'protected_app_source_changed:'):
                factory.reviewed_protected_source_closure(config,original,parent,'e'*40,
                    dict(files,**{name:'0'*64}))
        with self.assertRaisesRegex(ValueError,'reviewed_H3_balance_parent_binding_changed'):
            factory.reviewed_protected_source_closure(config,original,
                dict(parent,source=factory.H3_RECEIPT_SUCCESSOR_SOURCE),'e'*40,files)
        build=json.loads(original['artifacts/BUILD-CLOSURE.json'])
        baseline=json.loads(original['baseline.json']);caps=json.loads(original['service-caps.json'])
        live=baseline['live'];api=baseline['services']['api']
        baseline['request_id']=config['request_id']
        live.update(source=H3_BALANCE_SOURCE,elf=build['artifact_sha256'],used=40<<30,available=30<<30)
        api['image']=receipt['candidate_image'];caps[api['name'].lstrip('/')]['image']=api['image']
        docs={'/synthetic/baseline':baseline,'/synthetic/service-caps':caps}
        def reference(row,expected=None):
            value=docs[row['path']]
            return factory.canonical(value),copy.deepcopy(value)
        with patch.object(factory,'reference',side_effect=reference):
            _,_,_,old=factory.fresh_baseline(config,receipt,original)
            self.assertEqual(old['source'],H3_BALANCE_SOURCE)
            live['source']=factory.H3_RECEIPT_SUCCESSOR_SOURCE
            with self.assertRaisesRegex(ValueError,'fresh_current_application_identity_required'):
                factory.fresh_baseline(config,receipt,original)

    def test_a4_successor_rebinds_five_cases_without_reapplying_schema_or_policy(self):
        config=self.config();original,receipt=factory.load_templates(config)
        build=json.loads(original['artifacts/BUILD-CLOSURE.json'])
        baseline=json.loads(original['baseline.json']);caps=json.loads(original['service-caps.json'])
        image=json.loads(Path(receipt['current_image_config_ref']['path']).read_bytes())
        old=dict(source=H3_BALANCE_SOURCE,version=build['version'],cid='d'*64,
                 pid=222222,birth=333333,elf=build['artifact_sha256'],image=receipt['candidate_image'],
                 log_config=policy.bounded_api_host_config({})['LogConfig'])
        image['Labels']['org.opencontainers.image.revision']=old['source']
        config['approved_image_config_sha256']=policy.image_config_sha256(image)
        baseline['request_id']=config['request_id']
        baseline['live'].update(cid=old['cid'],pid=old['pid'],birth=old['birth'],source=old['source'])
        parent=json.loads(original['artifacts/SOURCE-MANIFEST.json'])
        closure=factory.reviewed_protected_source_closure(config,original,parent,'e'*40,
                    factory.manifest_files(parent))
        app=dict(source='e'*40,version='new-synthetic-version',elf='f'*64,bytes=123456,
            count=build['source_tracked_count']+1,main='a'*64,frontend_count=build['frontend_files'],
            changed_files=[],asset_source_closure=closure)
        normal_reference=factory.reference
        def reference(row,expected=None):
            if row['path']=='/synthetic/image-config':
                return factory.canonical(image),copy.deepcopy(image)
            if row['path'].startswith('/synthetic/'):
                return b'{}',{}
            return normal_reference(row,expected)
        with patch.object(factory,'reference',side_effect=reference), \
                patch.object(factory,'application_build',return_value=app), \
                patch.object(factory,'fresh_baseline',return_value=(factory.canonical(baseline).decode(),baseline,caps,old)), \
                patch('builtins.exec',side_effect=AssertionError('generated source must not execute')):
            out,report=factory.prepare(config)
        plan=json.loads(out['templates-r09/FOUR-CASE-PLAN-R09.json'])
        self.assertEqual([row['case'] for row in plan['cases']],list(factory.selected_cases(config)))
        self.assertEqual(len(out),39)
        self.assertEqual(out['operator-r01/cutover_driver.py'].count('def validate_hold_budget('),1)
        self.assertEqual(out['operator-r01/cutover_driver.py'].count('def recover_verified_new_writer_incident('),1)
        self.assertEqual(out['operator-r01/protection.py'].count('_original_validate_protection = validate_protection'),1)
        self.assertIn("need(cold['platform_refunds']==warm['platform_refunds']",out['operator-r01/protection.py'])
        self.assertNotIn('AddColumn(',out['seeder/main.go'])
        self.assertNotIn('AutoMigrate(',out['seeder/main.go'])
        self.assertEqual(factory.constants(out['operator-r01/reference_protection.py'])['ASSET_SOURCE_CLOSURE'],closure)
        self.assertEqual(report['template_application_parent'],H3_BALANCE_SOURCE)
        self.assertEqual(report['hold_limit_ms'],13000)
        self.assertEqual(report['prestart_protection_budgets'],{'non_capture_ms':750,'restore_only_ms':30000})
        for name,text in out.items():
            if not name.startswith('artifacts/'):
                self.assertNotIn(receipt['request_id'],text)
            if name.endswith('.py'):ast.parse(text)
        for name in ('execution','approvals','operation_nonces','database_creations','network','production_changes'):
            self.assertEqual(report[name],0)


if __name__ == '__main__':
    unittest.main()
