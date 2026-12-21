"""Pure release-storage contracts; no Docker, process, network or DB execution.

Run: python3 -B deploy/tools/test_runtime_storage_policy.py
"""
import copy
import importlib.util
import json
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location(
    'runtime_storage_policy', Path(__file__).with_name('runtime_storage_policy.py'))
subject = importlib.util.module_from_spec(spec)
spec.loader.exec_module(subject)

BASE = 'sha256:' + 'a' * 64
OLD = 'sha256:' + 'b' * 64


class RuntimeStoragePolicyTests(unittest.TestCase):
    def setUp(self):
        self.config = {
            'Env': ['PATH=/usr/local/bin:/usr/bin', 'PG_SHA256=public-digest',
                    'GPG_KEYS=public-fingerprint'],
            'Entrypoint': ['/usr/local/bin/new-api'],
            'Cmd': ['--port', '3000', '--log-dir', '/app/logs'],
            'WorkingDir': '/app', 'User': 'root', 'StopSignal': 'SIGINT',
            'ExposedPorts': {'3000/tcp': {}, '5432/tcp': {}},
            'Volumes': {'/var/lib/postgresql/data': {}},
            'Labels': {'org.opencontainers.image.revision': 'c' * 40},
            'Shell': ['/bin/sh', '-c'],
            'Healthcheck': {'Test': ['CMD', 'wget', '-q', 'http://127.0.0.1:3000/api/status'],
                            'Interval': 30_000_000_000, 'Timeout': 5_000_000_000,
                            'StartPeriod': 0, 'Retries': 3},
            'OnBuild': None, 'AttachStdin': False,
        }

    def render(self, config=None, **kwargs):
        image_config = self.config if config is None else config
        options = dict(runtime_base=BASE, approved_runtime_base=BASE,
                       previous_api_image=OLD, image_config=image_config,
                       approved_config_sha256=subject.image_config_sha256(image_config))
        options.update(kwargs)
        return subject.render_candidate_dockerfile(**options)

    def test_old_unbounded_to_exact_bounded_logging_preserves_other_configuration(self):
        old = {'LogConfig': {'Type': 'json-file', 'Config': {}},
               'Memory': 1024, 'Binds': ['/data:/data'],
               'NetworkMode': 'bridge', 'ReadonlyRootfs': False}
        original = copy.deepcopy(old)
        new = subject.bounded_api_host_config(old)
        self.assertEqual(old, original)
        self.assertEqual(new['LogConfig'], {'Type': 'json-file', 'Config': {
            'max-size': '50m', 'max-file': '3', 'compress': 'true'}})
        self.assertEqual({k: v for k, v in new.items() if k != 'LogConfig'},
                         {k: v for k, v in old.items() if k != 'LogConfig'})
        subject.validate_api_host_config_transition(old, new)
        new['Binds'].append('/unexpected:/mount')
        self.assertEqual(old, original)
        with self.assertRaisesRegex(ValueError, 'only_exact_bounded'):
            subject.validate_api_host_config_transition(old, new)

    def test_invalid_or_unbounded_candidate_is_not_an_approved_delta(self):
        old = {'LogConfig': {'Type': 'json-file', 'Config': {}}}
        for change in ({'LogConfig': old['LogConfig']},
                       {'LogConfig': {'Type': 'json-file', 'Config': {'max-size': '0'}}},
                       {'LogConfig': subject.bounded_api_host_config(old)['LogConfig'], 'Privileged': True}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                subject.validate_api_host_config_transition(old, change)
        with self.assertRaises(ValueError):
            subject.bounded_api_host_config(None)

    def test_single_binary_layer_and_reviewed_runtime_metadata_are_rendered(self):
        original = copy.deepcopy(self.config)
        result = self.render()
        self.assertEqual(self.config, original)
        self.assertTrue(result.startswith('FROM ' + BASE + '\n'))
        self.assertEqual(result.count('\nCOPY '), 1)
        self.assertIn('COPY ["new-api","/usr/local/bin/new-api"]\n', result)
        self.assertIn('WORKDIR "/app"\nUSER root\nSTOPSIGNAL SIGINT\n', result)
        self.assertIn('ENV PG_SHA256="public-digest"\nENV GPG_KEYS="public-fingerprint"\n', result)
        self.assertIn('EXPOSE 3000/tcp\nEXPOSE 5432/tcp\n', result)
        self.assertIn('VOLUME ["/var/lib/postgresql/data"]\n', result)
        self.assertIn('ENTRYPOINT ["/usr/local/bin/new-api"]\n', result)
        self.assertIn('CMD ["--port","3000","--log-dir","/app/logs"]\n', result)
        self.assertIn('SHELL ["/bin/sh","-c"]\n', result)
        self.assertIn('HEALTHCHECK --interval=30000000000ns --timeout=5000000000ns --retries=3 CMD ', result)
        self.assertNotIn('\nRUN ', result)

    def test_base_is_approved_pinned_and_not_an_alias_of_previous_api(self):
        cases = [dict(runtime_base='runtime:latest'),
                 dict(approved_runtime_base='sha256:' + 'c' * 64),
                 dict(runtime_base=OLD, approved_runtime_base=OLD),
                 dict(runtime_base='repo@' + OLD, approved_runtime_base='repo@' + OLD),
                 dict(previous_api_image='api:latest')]
        for change in cases:
            with self.subTest(change=change), self.assertRaises(ValueError):
                self.render(**change)

    def test_complete_image_metadata_is_bound_to_review(self):
        approved_hash = subject.image_config_sha256(self.config)
        self.config['Cmd'] = ['unexpected']
        with self.assertRaisesRegex(ValueError, 'reviewed_image_config_hash'):
            self.render(approved_config_sha256=approved_hash)
        self.assertEqual(subject.image_config_sha256({'a': 1, 'b': 2}),
                         subject.image_config_sha256({'b': 2, 'a': 1}))

    def test_secrets_cannot_be_baked_but_public_package_fingerprints_can(self):
        self.render()
        for name in ['SQL_DSN', 'LOG_SQL_DSN', 'REDIS_CONN_STRING', 'SESSION_SECRET',
                     'API_KEY', 'PGPASSWORD', 'CUSTOM_PASSWORD', 'OPENAI_API_KEY']:
            config = copy.deepcopy(self.config)
            config['Env'].append(name + '=not-a-real-secret')
            with self.subTest(name=name), self.assertRaisesRegex(ValueError, 'must_not_be_baked'):
                self.render(config)

    def test_environment_quotes_backslashes_and_dollars_do_not_expand(self):
        self.config['Env'] = ['FORMAT=a"b\\c$HOME']
        self.config['Labels'] = {'org.example.note': 'a"b\\c$HOME'}
        text = self.render()
        self.assertIn('ENV FORMAT="a\\"b\\\\c\\$HOME"\n', text)
        self.assertIn('LABEL org.example.note="a\\"b\\\\c\\$HOME"\n', text)
        for value in ['line1\nRUN injected', 'a\rb', 'a\x00b']:
            self.config['Env'] = ['FORMAT=' + value]
            with self.subTest(value=repr(value)), self.assertRaisesRegex(ValueError, 'single_line'):
                self.render()

    def test_environment_horizontal_tabs_preserve_exact_old_value(self):
        value='llvm21-dev \t\tclang21'
        original=copy.deepcopy(self.config)
        self.config['Env']=['DOCKER_PG_LLVM_DEPS='+value]
        before=copy.deepcopy(self.config)
        text=self.render()
        self.assertIn('ENV DOCKER_PG_LLVM_DEPS="'+value+'"\n',text)
        self.assertEqual(self.config,before)
        self.assertNotIn('ENV DOCKER_PG_LLVM_DEPS="llvm21-dev   clang21"',text)
        with self.assertRaisesRegex(ValueError,'single_line'):
            subject.docker_quote(value)
        for code in [*range(9),*range(10,32),127]:
            config=copy.deepcopy(original)
            config['Env']=['DOCKER_PG_LLVM_DEPS=a'+chr(code)+'b']
            with self.subTest(control=code),self.assertRaisesRegex(ValueError,'single_line'):
                self.render(config)

    def test_unsupported_or_malformed_metadata_is_not_silently_discarded(self):
        for field, value in [('UnknownRuntimeSetting', 'value'), ('AttachStdout', True),
                             ('OnBuild', ['RUN injected']), ('Env', False),
                             ('Labels', False), ('Shell', []),
                             ('Volumes', {'relative': {}}),
                             ('ExposedPorts', {'70000/tcp': {}}),
                             ('Healthcheck', {'Test': ['CMD', 'true'], 'Unknown': 1})]:
            config = copy.deepcopy(self.config)
            config[field] = value
            with self.subTest(field=field), self.assertRaises(ValueError):
                self.render(config)
        self.config['Env'] = ['KEY=a', 'KEY=b']
        with self.assertRaisesRegex(ValueError, 'unique_image_environment'):
            self.render()

    def test_json_arguments_keep_their_actual_bytes_and_healthcheck_variants(self):
        self.config['Cmd'] = ['first\nsecond', '$LITERAL', '"quoted"']
        text = self.render()
        cmd = next(x[4:] for x in text.splitlines() if x.startswith('CMD '))
        self.assertEqual(json.loads(cmd), self.config['Cmd'])
        self.config['Healthcheck'] = {'Test': ['NONE']}
        self.assertIn('HEALTHCHECK NONE\n', self.render())
        self.config['Healthcheck'] = {'Test': ['CMD-SHELL', 'test -f /ready || exit 1'],
                                     'StartInterval': 2_000_000_000}
        self.assertIn('HEALTHCHECK --start-interval=2000000000ns CMD test -f /ready || exit 1\n', self.render())
        self.config['Healthcheck'] = {'Test': ['NONE'], 'Retries': 1}
        with self.assertRaises(ValueError):
            self.render()


if __name__ == '__main__':
    unittest.main()
