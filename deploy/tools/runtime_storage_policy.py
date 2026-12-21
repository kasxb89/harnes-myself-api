"""Pure inputs for a bounded-log API container and a single-binary image.

Callers must inspect and qualify the dedicated runtime base before approving its
immutable digest. This module neither probes that image nor builds, starts or
changes any container. ``image_config`` means Docker IMAGE.Config, never a
container's production Config or environment.
"""
import copy
import hashlib
import json
import re


IMAGE_PIN = re.compile(r'(?:[a-zA-Z0-9._:/-]+@)?sha256:([0-9a-f]{64})\Z')
HEX64 = re.compile(r'[0-9a-f]{64}\Z')
ENV_NAME = re.compile(r'[A-Za-z_][A-Za-z0-9_]*\Z')
TOKEN = re.compile(r'[A-Za-z0-9_.:/-]+\Z')
PORT = re.compile(r'([1-9][0-9]{0,4})/(tcp|udp)\Z')
RUNTIME_FIELDS = frozenset({'Env', 'Cmd', 'Entrypoint', 'WorkingDir', 'User',
    'StopSignal', 'ExposedPorts', 'Volumes', 'Healthcheck', 'Labels', 'Shell'})
EMPTY_IMAGE_FIELDS = frozenset({'Hostname', 'Domainname', 'Image', 'OnBuild',
    'AttachStdin', 'AttachStdout', 'AttachStderr', 'OpenStdin', 'StdinOnce',
    'Tty', 'ArgsEscaped', 'NetworkDisabled', 'MacAddress'})
SECRET_ENV_NAMES = frozenset({'SQL_DSN', 'LOG_SQL_DSN', 'DATABASE_URL',
    'REDIS_CONN_STRING', 'REDIS_PASSWORD', 'SESSION_SECRET', 'SESSION_KEY',
    'JWT_SECRET', 'JWT_SIGNING_KEY', 'API_KEY', 'API_TOKEN', 'PGPASSWORD',
    'MYSQL_PWD', 'DB_PASSWORD', 'PASSWORD', 'TOKEN', 'ACCESS_TOKEN',
    'REFRESH_TOKEN', 'AUTH_TOKEN', 'SECRET_KEY', 'PRIVATE_KEY',
    'AWS_SECRET_ACCESS_KEY', 'S3_SECRET_ACCESS_KEY', 'WECHAT_PAY_API_V3_KEY'})
SECRET_ENV_SUFFIXES = ('_PASSWORD', '_SECRET', '_SECRET_KEY', '_API_KEY',
    '_ACCESS_TOKEN', '_REFRESH_TOKEN', '_AUTH_TOKEN', '_PRIVATE_KEY')


def bounded_api_host_config(old_host_config):
    """Copy HostConfig, changing only the declared API logging policy."""
    if type(old_host_config) is not dict:
        raise ValueError('host_config_object_required')
    result = copy.deepcopy(old_host_config)
    result['LogConfig'] = {'Type': 'json-file', 'Config': {
        'max-size': '50m', 'max-file': '3', 'compress': 'true'}}
    return result


def validate_api_host_config_transition(old_host_config, new_host_config):
    """Reject any candidate change outside the exact approved LogConfig."""
    if type(new_host_config) is not dict or new_host_config != bounded_api_host_config(old_host_config):
        raise ValueError('only_exact_bounded_log_config_change_allowed')


def image_config_sha256(image_config):
    """Hash the complete image Config with the release JSON canonical form."""
    if type(image_config) is not dict:
        raise ValueError('image_config_object_required')
    raw = json.dumps(image_config, sort_keys=True, separators=(',', ':'),
                     allow_nan=False).encode()
    return hashlib.sha256(raw).hexdigest()


def docker_quote(value, *, allow_horizontal_tab=False):
    """Quote one Dockerfile expansion-aware string without changing its value."""
    if type(value) is not str or any((ord(c) < 32 and not (allow_horizontal_tab and c == '\t'))
                                     or ord(c) == 127 for c in value):
        raise ValueError('single_line_dockerfile_string_required')
    return '"' + value.replace('\\', '\\\\').replace('"', '\\"').replace('$', '\\$') + '"'


def json_command(value, field):
    if type(value) is not list or not value or any(type(x) is not str or '\x00' in x for x in value):
        raise ValueError(field + '_nonempty_string_array_required')
    return json.dumps(value, ensure_ascii=False, separators=(',', ':'))


def healthcheck_instruction(value):
    if type(value) is not dict or set(value) - {'Test', 'Interval', 'Timeout', 'StartPeriod', 'StartInterval', 'Retries'}:
        raise ValueError('unsupported_healthcheck_fields')
    test = value.get('Test')
    if test == ['NONE']:
        if any(x for key, x in value.items() if key != 'Test'):
            raise ValueError('disabled_healthcheck_cannot_have_options')
        return 'HEALTHCHECK NONE'
    if type(test) is not list or len(test) < 2 or test[0] not in ('CMD', 'CMD-SHELL'):
        raise ValueError('unsupported_healthcheck_test')
    options = []
    for key, flag in [('Interval', 'interval'), ('Timeout', 'timeout'),
                      ('StartPeriod', 'start-period'), ('StartInterval', 'start-interval'),
                      ('Retries', 'retries')]:
        number = value.get(key, 0)
        if type(number) is not int or number < 0:
            raise ValueError('invalid_healthcheck_option')
        if number:
            options.append('--' + flag + '=' + str(number) + ('' if key == 'Retries' else 'ns'))
    if test[0] == 'CMD':
        command = json_command(test[1:], 'healthcheck')
    else:
        if len(test) != 2:
            raise ValueError('healthcheck_shell_requires_one_command')
        docker_quote(test[1])  # Reject line breaks, without quoting shell syntax.
        command = test[1]
    return ' '.join(['HEALTHCHECK', *options, 'CMD', command])


def render_candidate_dockerfile(*, runtime_base, approved_runtime_base,
                                previous_api_image, image_config,
                                approved_config_sha256):
    """Render one API COPY above an independently approved runtime-only base.

    The base's actual filesystem and inherited metadata must be independently
    inspected by the caller. After building, the caller must compare the actual
    image metadata with its reviewed target; rendering is not qualification.
    Newlines/control characters in expansion-aware metadata are rejected rather
    than silently converted to a different value.
    """
    if any(type(value) is not str for value in (runtime_base, approved_runtime_base, previous_api_image, approved_config_sha256)):
        raise ValueError('image_digest_and_review_hash_strings_required')
    base = IMAGE_PIN.fullmatch(runtime_base)
    previous = IMAGE_PIN.fullmatch(previous_api_image)
    if base is None or previous is None or runtime_base != approved_runtime_base:
        raise ValueError('exact_approved_runtime_digest_required')
    if base[1] == previous[1]:
        raise ValueError('previous_api_image_cannot_be_runtime_base')
    if not HEX64.fullmatch(approved_config_sha256 or '') or image_config_sha256(image_config) != approved_config_sha256:
        raise ValueError('reviewed_image_config_hash_mismatch')
    for field, value in image_config.items():
        empty = value is None or value is False or (type(value) in (str, list, dict) and len(value) == 0)
        if field not in RUNTIME_FIELDS and (field not in EMPTY_IMAGE_FIELDS or not empty):
            raise ValueError('unsupported_image_config_field:' + field)

    lines = ['FROM ' + runtime_base, 'COPY ["new-api","/usr/local/bin/new-api"]']
    env = image_config.get('Env')
    if env is None:
        env = []
    if type(env) is not list:
        raise ValueError('image_environment_array_required')
    seen = set()
    for entry in env:
        if type(entry) is not str or '=' not in entry:
            raise ValueError('image_environment_assignment_required')
        key, value = entry.split('=', 1)
        if not ENV_NAME.fullmatch(key) or key in seen:
            raise ValueError('unique_image_environment_name_required')
        seen.add(key)
        upper = key.upper()
        if upper in SECRET_ENV_NAMES or upper.endswith(SECRET_ENV_SUFFIXES):
            raise ValueError('runtime_secret_must_not_be_baked_into_image:' + key)
        lines.append('ENV ' + key + '=' + docker_quote(value, allow_horizontal_tab=True))

    for field, instruction in [('WorkingDir', 'WORKDIR'), ('User', 'USER'), ('StopSignal', 'STOPSIGNAL')]:
        value = image_config.get(field)
        if value in (None, ''):
            continue
        if field == 'WorkingDir':
            if type(value) is not str or not value.startswith('/'):
                raise ValueError('absolute_working_directory_required')
            lines.append(instruction + ' ' + docker_quote(value))
        else:
            if type(value) is not str or not TOKEN.fullmatch(value):
                raise ValueError('unsupported_' + field.lower())
            lines.append(instruction + ' ' + value)

    for field, instruction in [('ExposedPorts', 'EXPOSE'), ('Volumes', 'VOLUME'), ('Labels', 'LABEL')]:
        value = image_config.get(field)
        if value is None:
            value = {}
        if type(value) is not dict:
            raise ValueError(field + '_object_required')
        if field == 'Volumes':
            if any(type(k) is not str or not k.startswith('/') or v != {} for k, v in value.items()):
                raise ValueError('absolute_volume_paths_required')
            if value:
                for path in value:
                    docker_quote(path)
                lines.append('VOLUME ' + json.dumps(list(value), ensure_ascii=False, separators=(',', ':')))
        else:
            for key, entry in value.items():
                if field == 'ExposedPorts':
                    match = PORT.fullmatch(key) if type(key) is str else None
                    if match is None or int(match[1]) > 65535 or entry != {}:
                        raise ValueError('supported_exposed_port_required')
                    lines.append('EXPOSE ' + key)
                else:
                    if type(key) is not str or not re.fullmatch(r'[A-Za-z0-9_./-]+', key):
                        raise ValueError('supported_label_key_required')
                    lines.append('LABEL ' + key + '=' + docker_quote(entry))

    for field, instruction in [('Shell', 'SHELL'), ('Entrypoint', 'ENTRYPOINT'), ('Cmd', 'CMD')]:
        value = image_config.get(field)
        if value is not None:
            if value == [] and field != 'Shell':
                lines.append(instruction + ' []')
            else:
                lines.append(instruction + ' ' + json_command(value, field))
    healthcheck = image_config.get('Healthcheck')
    if healthcheck is not None:
        lines.append(healthcheck_instruction(healthcheck))
    return '\n'.join(lines) + '\n'
