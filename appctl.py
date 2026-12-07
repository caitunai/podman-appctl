#!/usr/bin/env python3
# appctl V4.2 — Compose -> Podlet -> Quadlet -> systemd (Rootless Podman)
#
# Usage (run as the configured non-root deployment account):
#   appctl deploy APP [--pull] [--force] [--env-file FILE] [--pod NAME | --managed-pod NAME | --default-network] [--bridge NAME] [--ipv4 ADDRESS]
#   appctl appnet-status [SERVICE | --project PROJECT]
#   appctl {start,stop,restart} APP [SERVICE]
#   appctl status APP [SERVICE] [--view runtime|network]
#   appctl remove APP [SERVICE] [--volumes] [--networks] [--pod]
#   appctl {list,ps} [APP [SERVICE]]
#   appctl stats APP [SERVICE] [--no-stream] [--interval SECONDS | --processes]
#   appctl inspect APP [SERVICE] [--env-file FILE]
#   appctl logs APP [SERVICE] [-n N] [-f] [--since TIME] [--source journald|podman]
#   appctl history APP [--limit N]
#   appctl gc
#   appctl --help | --version
#   Global output flags: --verbose/-v, --no-color (also accepted after command).
#
# Environment configuration (set before invoking appctl):
#   APPCTL_USER                     Optional expected account; defaults to the invoking user.
#   APPCTL_BASE_DIR=/var/www         Absolute root containing APP/compose.yml or APP/compose.yaml.
#   APPCTL_PODMAN_VERSION=5.4        Podlet compatibility target (major.minor).
#   Unset variables use the defaults above; empty or invalid values are rejected.
#   The target must be supported by Podlet and compatible with installed Podman.
#   State, ownership and locking remain per deployment account (XDG directories).
#   Use consistent settings across invocations; changing accounts does not migrate state.
#
# Features:
#   * Reads compose.yml or compose.yaml in APPCTL_BASE_DIR/APP. Generates .container/.network/.volume
#     via Podlet for APPCTL_PODMAN_VERSION. No podman compose up/down.
#   * Substitutes ${NAME} from the project's compose.env or --env-file.
#   * Supports top-level Compose extensions via PyYAML when Podlet rejects them.
#   * Immutable image tags: use local cache; --pull checks registry even if cached.
#   * Per-service fingerprints: Quadlet, image ID, regular bind-mounted files,
#     EnvironmentFile, and local Quadlet drop-ins. No recursive data-dir hashing.
#   * Updates only changed/inactive services; --force restarts all desired services.
#   * Atomic state/file writes, global flock, ownership manifest, crash retry.
#   * Stops/removes deleted owned services and prunes their current state.
#   * Detects cross-project unit/resource names and existing unmanaged units/objects.
#   * Fresh installations only: rejects unmanaged Quadlets and runtime objects.
#   * start/stop/restart/status operate only on already deployed project-owned
#     container units; optionally select one Compose service (Quadlet filename stem).
#     No compose conversion, image pull, daemon-reload, or deletion of definitions.
#     Unit source, identity and existing container ownership are checked first.
#     systemd dependencies may affect other units. Stop is temporary: deploy or
#     a later boot may start the service again. Quadlet can remove stopped runtime
#     containers; images, bind data and named volumes remain. No persistent disable.
#   * start/restart use installed unit definitions, not pending Compose changes;
#     may read current bind files. Last successful deploy fingerprint is retained.
#     status displays systemd state and actual container state; does not deploy.
#   * list (ps) shows deployed services and their runtime states across projects.
#   * stats shows Podman resource usage or a snapshot of container processes.
#   * inspect lists ports and mounts from the current Compose file.
#   * logs reads deployed containers' stdout and stderr from journald or Podman.
#   * remove uninstalls deployed services, with opt-in named volume and network cleanup.
#   * JSON history for deploy/start/stop/restart/remove, including failure and no-op;
#     read-only calls are not logged. No config values in history.
#     Retain 90 days AND at most 100 attempts/project (constants below).
#     GC runs on every mutating deployment/control, across all projects.
#   * State: $XDG_STATE_HOME/appctl (default ~/.local/state/appctl).
#     State/ownership is not aged out; deleted service state is pruned.
#   * Operator output: phase headings, per-service change reasons, concise image
#     names, status/history tables, elapsed time and operation totals.
#     Color only on a TTY; NO_COLOR / --no-color disables ANSI. --verbose shows
#     child commands and non-query output. Failures show diagnostics and journalctl hints.
#     No secrets or config values intentionally stored in operation history.
#   * Preserves named volumes, networks, bind data and images. Removed resource
#     definitions stay reserved; changed network/volume definitions require manual migration.
#   * Quadlet generator preflight and recovery of definitions after failed live
#     validation. No application-level health check or runtime rollback.
#   * Scope: ordinary long-running, image-based services, static literal names,
#     explicit absolute bind paths (Podlet resolves relative host paths), normal
#     Volume/EnvironmentFile and Mount=type=bind. Supports joining existing pods.
#     No builds/oneshot/template units, custom aliases, arbitrary PodmanArgs/GlobalArgs, or dynamic specifiers
#     in resource names/config paths. Do not put credentials in image references.
#     Put identity, mounts and lifecycle in Compose, not local drop-ins.
#     Config directories, secret values, remote dependencies, ports across projects,
#     and arbitrary external runtime changes are not comprehensively audited.
#   * Install as root-owned /usr/local/bin/appctl; PyYAML is optional.
#     Requires podlet, podman, systemctl and deployment user linger/session bus.
#     Never use concurrently with another deployment tool or edit units during deploy.

import argparse
import csv
import datetime as dt
import fcntl
import pwd
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import socket
import stat
from collections import Counter
import subprocess
from graphlib import CycleError, TopologicalSorter
import sys
import tempfile
import time
import uuid

VERSION = '4.2'
DEFAULT_BASE_DIR = '/var/www'
DEFAULT_PODMAN_VERSION = '5.4'
BASE = Path(DEFAULT_BASE_DIR)
HOME = Path.home()
CONFIG = Path(os.environ.get('XDG_CONFIG_HOME') or HOME / '.config')
QUAD = CONFIG / 'containers/systemd'
ROOT = Path(os.environ.get('XDG_STATE_HOME', HOME / '.local/state')) / 'appctl'
DAYS = 90
MAX_HISTORY = 100
PODMAN_VERSION = DEFAULT_PODMAN_VERSION
NAME = re.compile(r'[A-Za-z0-9][A-Za-z0-9_.-]*\Z')
TYPES = {'.container': ('Container', 'ContainerName', ''),
         '.network': ('Network', 'NetworkName', '-network'),
         '.volume': ('Volume', 'VolumeName', '-volume')}
ADMIN_QUAD = Path('/etc/containers/systemd/users')
APPNET = '/usr/local/bin/appnet'
APPCTL = '/usr/local/bin/appctl'
SUDO_APPNET = ('/usr/bin/sudo', '-n', APPNET)
RESOLV = '/etc/resolv.conf'
APPNET_DROPIN = '90-appctl-appnet.conf'

class DeployError(Exception): pass

class CommandError(DeployError):
    def __init__(self, args, code, stdout, stderr):
        self.args_run = args
        self.stdout = stdout
        self.stderr = stderr
        self.details = '\n'.join(x.strip() for x in (stdout, stderr) if x and x.strip())
        super().__init__(f'{shlex.join(args)} failed (exit {code})')

class Output:
    def __init__(self):
        self.verbose = False
        self.color = sys.stdout.isatty() and 'NO_COLOR' not in os.environ and os.environ.get('TERM') != 'dumb'
    def style(self, text, code):
        return f'\033[{code}m{text}\033[0m' if self.color else text
    def header(self, action, app=None, service=None):
        target = ' / '.join(x for x in (app, service) if x)
        print(self.style(f'appctl {VERSION}', '1;36') + f'  |  {action.upper()}' + (f'  {target}' if target else ''), flush=True)
        print(self.style('-' * 64, '2'), flush=True)
    def phase(self, label):
        print('\n' + self.style(label, '1;36'), flush=True)
    def line(self, label, message, detail=None):
        colors = {'OK':'32','DONE':'32','START':'36','STOP':'36','RESTART':'36',
                  'PULL':'36','CACHE':'2','SKIP':'2','PLAN':'33','REMOVE':'33',
                  'WARN':'33','ERROR':'31','INFO':'36','INSTALL':'36','GC':'36','KEEP':'2'}
        print('  ' + self.style(f'{label:<8}', colors.get(label, '0')) + str(message), flush=True)
        if detail: print('           ' + self.style(str(detail), '2'), flush=True)
    def diagnostic(self, message, stream=None):
        stream = stream or sys.stderr
        for line in message.splitlines():
            print('    ' + line, file=stream, flush=True)
    def error(self, exc):
        print(f'  ERROR    {exc}', file=sys.stderr, flush=True)
        if isinstance(exc, CommandError) and exc.details:
            # Preserve diagnostic context on failure, without copying raw child
            # output into persistent history (it may contain sensitive values).
            self.diagnostic(exc.details)
    def table(self, headers, rows, colored=None, *, stream=None):
        widths = [max(len(str(r[i])) for r in [headers, *rows]) for i in range(len(headers))]
        def format_row(r, header=False):
            values = []
            for i, v in enumerate(r):
                raw = str(v).ljust(widths[i])
                code = '1' if header else (colored or {}).get(str(v))
                values.append(self.style(raw, code) if code else raw)
            return '  ' + '  '.join(values).rstrip()
        print(format_row(headers, True), file=stream)
        print('  ' + '  '.join('-' * w for w in widths), file=stream)
        for r in rows: print(format_row(r), file=stream)
    def summary(self, result, seconds, events):
        counts = Counter(e['action'] for e in events)
        fields = [('restarted','updated'),('started','started'),('stopped','stopped'),
                  ('removed','removed'),('resource_removed','resources removed'),
                  ('skip','unchanged'),('image_pulled','pulled'),
                  ('image_cached','cached')]
        stats = '  |  '.join(f'{counts[k]} {label}' for k,label in fields if counts[k])
        print('\n' + self.style('-' * 64, '2'), flush=True)
        title = {'success':'SUCCESS','noop':'NO CHANGES','failed':'FAILED'}[result]
        print(self.style(title, '1;31' if result=='failed' else '1;32') + f'  |  {seconds:.2f}s' + (f'  |  {stats}' if stats else ''), flush=True)
        if result == 'failed':
            self.line('WARN','Deployment/operation may be partially applied. Check the operation history.')

OUT = Output()

def fail(message): raise DeployError(message)


def configure():
    """Read and validate environment overrides before touching deployment state."""
    global BASE, PODMAN_VERSION
    uid = os.getuid()
    if uid == 0 or os.geteuid() == 0:
        fail('Run appctl as a non-root deployment account, not root')
    try:
        actual_user = pwd.getpwuid(uid).pw_name
    except KeyError:
        fail(f'No deployment account name found for UID {uid}')
    user = os.environ.get('APPCTL_USER', actual_user)
    base = os.environ.get('APPCTL_BASE_DIR', DEFAULT_BASE_DIR)
    version = os.environ.get('APPCTL_PODMAN_VERSION', DEFAULT_PODMAN_VERSION)
    if not user or any(c.isspace() for c in user):
        fail('APPCTL_USER must be a non-empty deployment account name')
    if not base or not Path(base).is_absolute() or not base.strip():
        fail('APPCTL_BASE_DIR must be a non-empty absolute path')
    if not re.fullmatch(r'[0-9]+\.[0-9]+', version):
        fail('APPCTL_PODMAN_VERSION must use major.minor format (e.g. 5.4)')
    if actual_user != user:
        fail(f'Run as {user} (APPCTL_USER); current user is {actual_user}')
    BASE, PODMAN_VERSION = Path(base), version
    return actual_user

def now(): return dt.datetime.now(dt.timezone.utc).isoformat(timespec='seconds')

def run(*args, ok=(0,), capture=True, env=None, input_text=None):
    # Capture noisy tools even in normal mode; show success warnings and full
    # failure diagnostics. Query exit codes (e.g. not-found) are expected.
    if OUT.verbose: OUT.line('INFO', '$ ' + shlex.join(args))
    p = subprocess.run(args, text=True, errors='replace', stdout=subprocess.PIPE,
                       stderr=subprocess.PIPE, env=env, input=input_text)
    if p.returncode not in ok:
        raise CommandError(args, p.returncode, p.stdout, p.stderr)
    if OUT.verbose and not capture and p.stdout: OUT.diagnostic(p.stdout, sys.stdout)
    if p.stderr and (OUT.verbose or (p.returncode == 0 and not capture and args[0] != 'podman')):
        message=p.stderr if OUT.verbose else '\n'.join(line for line in p.stderr.splitlines() if not line.lstrip().startswith('Wrote to file:'))
        if message: OUT.diagnostic(message)
    return p

def system(*args, **kw): return run('systemctl', '--user', *args, **kw)


def stream_command(command, env=None):
    if OUT.verbose:
        OUT.line('INFO', '$ ' + shlex.join(command))
    # Inherit stdout and stderr so native output can be displayed immediately.
    result = subprocess.run(command, env=env)
    if result.returncode == -signal.SIGINT:
        return 130
    return int(result.returncode != 0)


def atomic(path, data, mode=0o600):
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix='.appctl-', dir=path.parent)
    try:
        with os.fdopen(fd, 'wb') as f:
            os.fchmod(f.fileno(), mode)
            f.write(data)
            f.flush(); os.fsync(f.fileno())
        os.replace(tmp, path)
    finally:
        if os.path.exists(tmp): os.unlink(tmp)

def save(path, obj):
    atomic(path, (json.dumps(obj, indent=2, ensure_ascii=False, sort_keys=True)+'\n').encode())

def load(path, default):
    return json.loads(path.read_text()) if path.exists() else default

def digest(path):
    h = hashlib.sha256()
    with path.open('rb') as f:
        for part in iter(lambda: f.read(1024*1024), b''): h.update(part)
    return h.hexdigest()

def exists(kind, name):
    return run('podman', kind, 'exists', name, ok=(0,1)).returncode == 0

def unit_info(unit):
    p = system('show', '--property=LoadState,SourcePath,FragmentPath,DropInPaths,NeedDaemonReload,ActiveState,SubState,'
               'InvocationID,Job,After,Requires,Requisite,BindsTo,PartOf', unit, ok=(0,1,4))
    info = dict(line.split('=',1) for line in p.stdout.splitlines() if '=' in line)
    if not info.get('LoadState'): fail(f'Cannot inspect systemd unit {unit}')
    return info

def same_path(a, b): return bool(a) and Path(a).resolve() == Path(b).resolve()

def inspect_container(name):
    if not exists('container', name): return None
    return json.loads(run('podman','container','inspect',name).stdout)[0]


def assert_container_owner(name, allowed_units):
    container = inspect_container(name)
    if container is not None:
        labels = container.get('Config', {}).get('Labels') or {}
        if labels.get('PODMAN_SYSTEMD_UNIT') not in allowed_units:
            fail(f'Container name conflict or unverified owner: {name}')
    return container


def assert_runtime(meta, allowed):
    kind, name, unit = meta['kind'], meta['resource'], meta['unit']
    if kind == 'container':
        return assert_container_owner(name, (unit,) if allowed else ())
    if exists(kind, name) and not allowed:
        fail(f'Existing unmanaged {kind}: {name}')
    return None

def parse(path, data=None):
    sections = {}
    group = None
    continued = []
    for line in (path.read_text() if data is None else data.decode()).splitlines():
        line = line.strip()
        if not line or line.startswith(('#',';')): continue
        if line.endswith('\\'):
            continued.append(line[:-1])
            continue
        if continued:
            line = ' '.join([*continued, line])
            continued.clear()
        if line.startswith('[') and line.endswith(']'):
            group = line[1:-1]; sections.setdefault(group, {}); continue
        if group is None or '=' not in line:
            fail(f'Unsupported Quadlet syntax in {path.name}')
        k,v = line.split('=',1)
        sections[group].setdefault(k.strip(), []).append(v.strip())
    if continued: fail(f'Unterminated continuation in {path.name}')
    return sections

def one(section, key, default=''):
    values = section.get(key, [])
    if len(values)>1: fail(f'Duplicate {key} unsupported')
    return values[0] if values else default

def literal(s, label):
    if not NAME.fullmatch(s): fail(f'Unsupported static {label}: {s}')
    return s

def container_platform(fields, filename):
    if 'PodmanArgs' not in fields:
        return ''
    args = one(fields, 'PodmanArgs')
    platform = re.fullmatch(r'(?:--platform(?:=|[ \t]+)(linux/[a-z0-9]+))?'
                            r'(?: *(--pod=[A-Za-z0-9][A-Za-z0-9_.-]*))?', args)
    if not platform or not any(platform.groups()):
        fail(f'Unsupported PodmanArgs in {filename}')
    return platform[1] or ''


def metadata(path):
    group, key, suffix = TYPES[path.suffix]
    parsed = parse(path); fields = parsed.get(group, {})
    if not fields: fail(f'Missing [{group}] in {path.name}')
    if 'GlobalArgs' in fields or 'Pod' in fields or (group != 'Container' and 'PodmanArgs' in fields):
        fail(f'Unsupported raw arguments or pod in {path.name}')
    if any(k in parsed.get('Install', {}) for k in ('Alias',)):
        fail(f'Custom unit alias unsupported in {path.name}')
    stem = literal(path.stem, 'Quadlet name')
    unitbase = literal(one(fields, 'ServiceName', stem+suffix), 'unit name')
    resource = literal(one(fields,key,'systemd-'+(unitbase if group=='Container' else stem)), 'resource name')
    if group == 'Container':
        container_platform(fields, path.name)
        if one(parsed.get('Service',{}),'Type') == 'oneshot': fail('Oneshot unsupported')
        image = one(fields,'Image')
        if not image or any(c.isspace() for c in image) or '%' in image or image.endswith(('.image','.build')):
            fail(f'Expected literal image reference in {path.name}')
        if one(fields,'Pull','never') != 'never': fail(f'Use pull_policy: never in {path.name}')
        # Ensure the generator never performs an implicit registry pull.
        if 'Pull' not in fields: fail(f'Explicit pull_policy: never required in {path.name}')
    if group == 'Network' and one(fields,'NetworkDeleteOnStop','false').lower() in ('yes','true','1'):
        fail('NetworkDeleteOnStop is unsupported')
    return {'kind':group.lower(),'unit':unitbase+'.service','resource':resource}

def dropin_dirs(root, filename):
    stem, suffix = os.path.splitext(filename)
    return [root / (suffix[1:] + '.d'), root / (filename + '.d'),
            *(root / (stem[:i + 1] + suffix + '.d') for i, c in enumerate(stem) if c == '-')]


def validate_dropin(path, data, *, managed=False, selected_network=False):
    sections = parse(path, data)
    container = sections.get('Container', {})
    service = sections.get('Service', {})
    if (set(container) & {'ContainerName', 'ServiceName', 'Image', 'Pull', 'Volume', 'Mount',
                         'EnvironmentFile', 'GlobalArgs', 'Pod'}
            or set(sections) & {'Network', 'Volume'}
            or set(service) & {'ExecStart', 'ExecStop', 'ExecStopPost', 'ExecStartPre'}
            or 'Alias' in sections.get('Install', {})):
        fail(f'Identity, mount or lifecycle override in drop-in: {path}; move it into Compose')
    if managed and (set(sections) - {'Unit', 'Service', 'Install', 'Container'}
                    or set(container) - {'PodmanArgs'}
                    or any(key == 'Type' or key.startswith('Exec') for key in service)):
        fail(f'Unsupported project drop-in setting: {path}')
    if selected_network and (set(container) & {'Network', 'NetworkAlias', 'IP', 'IP6', 'DNS',
                                               'DNSOption', 'DNSSearch', 'PublishAll', 'PublishPort'}
                             or '' in service.get('ExecStartPost', [])):
        fail(f'Network override in drop-in for a pod or Appnet service: {path}')
    for value in container.get('PodmanArgs', []):
        flags = value.split()
        if not flags or any(not re.fullmatch(r'--memory=[0-9]+[bkmgBKMG]?|'
                                            r'--memory-swap=(?:-1|[0-9]+[bkmgBKMG]?)', flag)
                            for flag in flags):
            fail(f'Only --memory and --memory-swap size flags are supported in PodmanArgs: {path}')


def dropins(path, projected=None):
    # Local global, prefix and exact Quadlet drop-ins. Fingerprints also include
    # local systemd service drop-ins. External admin drop-ins require --force.
    dirs = dropin_dirs(QUAD, path.name)
    unit = metadata(path)['unit']
    dirs += dropin_dirs(CONFIG / 'systemd/user', unit)
    projected = projected or {}
    paths = {p for d in dirs for p in d.glob('*.conf')}
    paths.update(p for p in projected if p.parent in dirs)
    managed_path = appnet_dropin(unit)
    selected_network = ('--pod=' in one(parse(path)['Container'], 'PodmanArgs')
                        or managed_path in paths)
    hashes = {}
    for p in sorted(paths):
        data = projected[p] if p in projected else p.read_bytes()
        if data is not None:
            if p != managed_path:
                validate_dropin(p, data, selected_network=selected_network)
            hashes[str(p)] = hashlib.sha256(data).hexdigest()
    return hashes


def project_dropins(directory, containers):
    wanted = {}
    for filename in sorted(containers):
        folder = directory / (filename + '.d')
        if folder.is_symlink() or (folder.exists() and not folder.is_dir()):
            fail(f'Invalid project drop-in directory: {folder}')
        for source in sorted(folder.glob('*.conf')):
            if Path(filename).stem.endswith('-'):
                fail(f'Project drop-in directory would also match other services: {folder}')
            if source.suffix != '.conf' or source.is_symlink() or not source.is_file():
                fail(f'Invalid project drop-in file: {source}')
            data = source.read_bytes()
            validate_dropin(source, data, managed=True)
            wanted[QUAD / folder.name / source.name] = data
    return wanted


def installed_dropin(path):
    if path.parent.is_symlink() or (path.parent.exists() and not path.parent.is_dir()):
        fail(f'Invalid installed drop-in directory: {path.parent}')
    if path.is_symlink() or (path.exists() and not path.is_file()):
        fail(f'Invalid installed drop-in file: {path}')
    return path.read_bytes() if path.is_file() else None


def appnet_dropin(unit):
    return CONFIG / 'systemd/user' / (unit + '.d') / APPNET_DROPIN


def require_appnet_dropin(unit, info):
    path = appnet_dropin(unit)
    if not path.is_file() or str(path) not in shlex.split(info.get('DropInPaths', '')):
        fail(f'Systemd did not load the Appnet startup drop-in for {unit}; run appctl deploy')


def mount_options(value):
    options = {}
    for token in next(csv.reader([value])):
        key, separator, argument = token.partition('=')
        options[key] = argument if separator else None
    return options


def split_volume(value):
    source, separator, spec = value.strip('"').partition(':')
    if not separator:
        return '', source, ''
    target, _, options = spec.partition(':')
    return source, target, options


def volume_mounts(fields):
    for value in fields.get('Volume', []):
        source, _, _ = split_volume(value)
        if source:
            yield source
    for value in fields.get('Mount', []):
        options = mount_options(value)
        if options.get('type') == 'volume':
            source = options.get('source') or options.get('src')
            if source:
                yield source


def named_volumes(fields):
    return {source for source in volume_mounts(fields)
            if not source.startswith(('/', '.', '~', '%')) and not source.endswith('.volume')}


def file_inputs(path):
    fields = parse(path)['Container']; result = {}
    def track(s, *, bind=False, optional=False):
        if '%' in s or not s.startswith('/'): fail(f'Non-literal config path in {path.name}')
        p = Path(s)
        try:
            info = p.stat()
        except (FileNotFoundError, NotADirectoryError):
            if optional:
                result[s] = 'missing-optional'
                return
            fail(f'Missing config or bind source: {s}')
        if stat.S_ISREG(info.st_mode):
            result[s] = digest(p)
        elif bind and stat.S_ISSOCK(info.st_mode):
            # A file bind mount keeps the old inode if the socket is recreated.
            result[s] = f'socket:{info.st_dev}:{info.st_ino}'
        elif not (bind and stat.S_ISDIR(info.st_mode)):
            fail(f'Invalid config or bind source type: {s}')
    for v in fields.get('Volume', []):
        source, _, _ = split_volume(v)
        if source.startswith('/'): track(source, bind=True)
        elif source.startswith(('.', '~', '%')): fail(f'Unresolved bind path in {path.name}')
    for v in fields.get('EnvironmentFile', []):
        for s in shlex.split(v): track(s.lstrip('-'), optional=s.startswith('-'))
    for v in fields.get('Mount', []):
        opts = mount_options(v)
        if opts.get('type') == 'bind':
            source = opts.get('source') or opts.get('src')
            if not source: fail(f'Missing Mount source in {path.name}')
            track(source, bind=True)
    return result

def fingerprint_inputs(path, image_id, projected=None):
    return {'quadlet':digest(path), 'image_id':image_id, 'files':file_inputs(path),
            'dropins':dropins(path, projected)}

def fingerprint(path, image_id):
    return hash_inputs(fingerprint_inputs(path,image_id))

def hash_inputs(payload):
    return hashlib.sha256(json.dumps(payload, sort_keys=True).encode()).hexdigest()

def changed_paths(old, new):
    return sorted(k for k in set(old)|set(new) if old.get(k)!=new.get(k))

def short_image(image):
    # Keep namespace/repository:tag for readability; full refs in verbose/history.
    return image.split('/',1)[-1] if '/' in image and ('.' in image.split('/')[0] or ':' in image.split('/')[0] or image.startswith('localhost/')) else image


def gc():
    cutoff = time.time()-DAYS*86400
    count = 0
    for project in ROOT.iterdir():
        if not project.is_dir() or project.is_symlink(): continue
        hist = project/'history'
        entries = sorted((p for p in hist.glob('*.json') if p.is_file()),
                         key=lambda p:p.name, reverse=True)
        for i,p in enumerate(entries):
            if i >= MAX_HISTORY or p.stat().st_mtime < cutoff:
                p.unlink(); count += 1
        # Only our own abandoned atomic-write temps, never live project manifests.
        for d in (project, hist):
            for p in d.glob('.appctl-*'):
                if p.is_file() and p.stat().st_mtime < cutoff: p.unlink(); count += 1
    return count

def load_manifest(path):
    manifest = load(path, {'files': {}, 'named_volumes': [], 'reload_pending': False})
    if (not isinstance(manifest, dict) or not isinstance(manifest.get('files'), dict)
            or not isinstance(manifest.get('named_volumes'), list)):
        fail(f'Invalid ownership manifest: {path}')
    if 'managed_pod' in manifest:
        pod = manifest['managed_pod']
        if (not isinstance(pod, dict) or set(pod) - {'auto_ipv4'} != {'name', 'id', 'bridge', 'ipv4'}
                or ('auto_ipv4' in pod and pod['auto_ipv4'] is not True)
                or any(not isinstance(pod[key], str) or not NAME.fullmatch(pod[key])
                       for key in ('name', 'bridge'))
                or (pod['id'] is not None and
                    (not isinstance(pod['id'], str) or not re.fullmatch(r'[a-f0-9]{64}', pod['id'])))
                or (pod['ipv4'] is None and (pod['id'] is not None or not pod.get('auto_ipv4')))):
            fail(f'Invalid managed Pod record: {path}')
        if pod['ipv4'] is not None:
            checked_ipv4(pod['ipv4'], f'Managed Pod record {path}')
    for key in ('network', 'network_pending'):
        if key in manifest:
            network = manifest[key]
            if (not isinstance(network, dict) or set(network) not in (
                    set(), {'bridge'}, {'pod'}, {'pod', 'bridge', 'service'})
                    or any(not isinstance(value, str) or not NAME.fullmatch(value) for value in network.values())):
                fail(f'Invalid project network in {path}')
    return manifest


def owned_project_dropins(manifest):
    names = manifest.get('dropins', [])
    if not isinstance(names, list):
        fail('Invalid project drop-in ownership')
    owned = set()
    for name in names:
        path = Path(name) if isinstance(name, str) else Path()
        meta = manifest['files'].get(path.parent.stem, {})
        if (len(path.parts) != 2 or str(path) != name or path.parent.suffix != '.d'
                or meta.get('kind') != 'container' or not NAME.fullmatch(path.parent.stem)
                or Path(path.parent.stem).stem.endswith('-')
                or path.suffix != '.conf'):
            fail(f'Invalid managed drop-in: {name}')
        owned.add(QUAD / path)
    return owned


def volume_names(files):
    return {meta['resource'] for meta in files.values() if meta['kind'] == 'volume'}


def project_manifests(app=None):
    if not ROOT.exists():
        return
    for project in ROOT.iterdir():
        path = project / 'manifest.json'
        if project.name != app and path.is_file():
            yield project.name, load_manifest(path)


def runtime_quadlet_dir():
    runtime = os.environ.get('XDG_RUNTIME_DIR')
    return Path(runtime) / 'containers/systemd' if runtime else None


def shared_admin_entries():
    if ADMIN_QUAD.is_dir():
        yield from (path for path in ADMIN_QUAD.iterdir() if not path.name.isdecimal())


def check_collisions(app, desired, manifest, requested_volumes):
    owned = manifest['files']
    prior_claims = set(manifest['named_volumes'])
    keys = {}
    for project, other_manifest in project_manifests(app):
        for f,m in other_manifest['files'].items():
            for k in [('file',f),('unit',m['unit']),(m['kind'],m['resource'])]:
                keys[k] = project
        for name in other_manifest['named_volumes']:
            keys['volume', name] = project
    claims = prior_claims | requested_volumes
    seen = set()
    for f,m in desired.items():
        for k in [('file',f),('unit',m['unit']),(m['kind'],m['resource'])]:
            if k in keys: fail(f'Name conflict {k}: owned by project {keys[k]}')
            if k in seen: fail(f'Duplicate name in project: {k}')
            seen.add(k)
        # A renamed service may take over a container name from a removed service.
        for oldf,old in owned.items():
            if oldf == f:
                if old != m: fail(f'Identity changed for {f}; manual migration required')
                continue
            same_resource = (old['kind'], old['resource']) == (m['kind'], m['resource'])
            if old['unit'] == m['unit'] or (same_resource and (m['kind'] != 'container' or oldf in desired)):
                fail(f'Name {f} conflicts with reserved {oldf}; remove it first')
    owned_volumes = volume_names(owned)
    desired_volumes = volume_names(desired)
    reserved_volumes = prior_claims | owned_volumes | desired_volumes
    for name in sorted(claims):
        key = ('volume', literal(name, 'named volume'))
        if key in keys: fail(f'Named volume {name} is owned by project {keys[key]}')
        seen.add(key)
        if name not in reserved_volumes and exists('volume', name):
            fail(f'Existing unmanaged volume: {name}')
    # Include all existing local Quadlets, even if not managed by appctl.
    roots = [QUAD, ADMIN_QUAD / str(os.getuid()), runtime_quadlet_dir()]
    paths = {p for root in roots if root is not None for p in root.rglob('*')}
    for entry in shared_admin_entries():
        paths.add(entry)
        if entry.is_dir(): paths.update(entry.rglob('*'))
    for p in paths:
        if not p.is_file() or p.suffix not in TYPES: continue
        if p.parent == QUAD and p.name in desired: continue
        if p.parent == QUAD and p.name in owned: continue
        # Read effective identities without applying appctl's managed-unit restrictions.
        group, key, suffix = TYPES[p.suffix]
        fields = parse(p).get(group, {})
        unit = fields.get('ServiceName', [p.stem + suffix])[-1]
        default = 'systemd-' + (unit if group == 'Container' else p.stem)
        resource = fields.get(key, [default])[-1]
        if ('unit', unit + '.service') in seen or (group.lower(), resource) in seen:
            fail(f'Existing Quadlet name conflict: {p}')
        # A stopped unmanaged container may reference a volume that does not exist yet.
        if group == 'Container' and named_volumes(fields) & (claims | desired_volumes):
            fail(f'Named volume conflict with existing Quadlet: {p}')

    container_owners = {}
    for f,m in {**owned,**desired}.items():
        dest=QUAD/f; info=unit_info(m['unit'])
        source_ok=same_path(info.get('SourcePath'),dest)
        if info['LoadState'] != 'not-found' and not source_ok:
            fail(f'Systemd unit conflict: {m["unit"]}')
        if dest.is_symlink(): fail(f'Refusing symlink: {dest}')
        if f in owned and dest.exists() and metadata(dest)!=owned[f]:
            fail(f'Managed Quadlet identity differs: {dest}; resolve manually')
        allowed = f in owned
        if dest.exists() and not allowed:
            fail(f'Unmanaged Quadlet: {dest}; refusing to overwrite. Resolve ownership manually.')
        elif not allowed and source_ok and info['LoadState']!='not-found':
            fail(f'Unmanaged generated unit: {m["unit"]}')
        if m['kind'] == 'container':
            owners = container_owners.setdefault(m['resource'], set())
            if allowed:
                owners.add(m['unit'])
        else:
            assert_runtime(m, allowed)
    # A pending handoff can reserve the same name for both the old and new
    # units. Only the units already registered for that name can own it.
    for name, owners in container_owners.items():
        assert_container_owner(name, owners)
    return claims


def generator_command():
    for parent in (Path('/usr/lib/systemd'), Path('/usr/local/lib/systemd'), Path('/lib/systemd')):
        for relative in ('user-generators/podman-user-generator', 'system-generators/podman-system-generator'):
            path = parent / relative
            if path.is_file() and os.access(path, os.X_OK):
                return str(path)
    for name in ('podman-user-generator', 'podman-system-generator', 'quadlet'):
        path = shutil.which(name)
        if path:
            return path
    fail('Podman Quadlet generator not found. Install Podman with systemd integration.')


def preflight_generator(desired, desired_paths, stale, dropin_changes):
    with tempfile.TemporaryDirectory(prefix='appctl-quadlet-') as tmp:
        temp = Path(tmp)
        staged = temp / 'quadlets'
        staged.mkdir()
        changed_dirs = {path.parent for path in dropin_changes}
        for entry in QUAD.iterdir():
            if entry not in changed_dirs and entry.name not in desired and entry.name not in stale:
                (staged / entry.name).symlink_to(entry.absolute())
        for directory in changed_dirs:
            staged_dir = staged / directory.name
            staged_dir.mkdir()
            if directory.is_dir():
                for path in directory.iterdir():
                    if path not in dropin_changes:
                        (staged_dir / path.name).symlink_to(path.absolute())
        for path, data in dropin_changes.items():
            if data is not None:
                (staged / path.relative_to(QUAD)).write_bytes(data)
        for filename, path in desired_paths.items():
            shutil.copyfile(path, staged / filename)
        shared = temp / 'admin'
        shared.mkdir()
        for entry in shared_admin_entries():
            (shared / entry.name).symlink_to(entry)
        roots = (runtime_quadlet_dir(), staged, shared, ADMIN_QUAD / str(os.getuid()))
        env = dict(os.environ, QUADLET_UNIT_DIRS=os.pathsep.join(str(p) for p in roots if p is not None))
        cmd = (generator_command(), '--user', '--dryrun')
        result = run(*cmd, env=env, ok=(0, 1))
        # The generator can report an error in another project's file and still
        # emit all of ours. Verify each requested output and its source.
        sources, starts = {}, {}
        unit = None
        for line in result.stdout.splitlines():
            if line.startswith('---') and line.endswith('.service---'):
                unit = Path(line[3:-3]).name
            elif unit is not None and line.startswith('SourcePath='):
                sources[unit] = line.partition('=')[2]
            elif unit is not None and line.startswith('ExecStart='):
                starts.setdefault(unit, []).append(line.partition('=')[2])
        for filename, meta in desired.items():
            if not same_path(sources.get(meta['unit']), staged / filename):
                if result.returncode:
                    raise CommandError(cmd, result.returncode, '', result.stderr)
                fail(f'Quadlet preflight could not generate {meta["unit"]} from {filename}')
        return starts


def loaded_units(desired):
    units = {}
    for filename, meta in desired.items():
        unit = meta['unit']
        info = unit_info(unit)
        if info['LoadState'] != 'loaded' or not same_path(info.get('SourcePath'), QUAD / filename):
            fail(f'Quadlet generation failed or shadowed: {unit}')
        units[unit] = info
    return units


def reload_units():
    OUT.line('INFO', 'Reloading systemd user manager')
    system('daemon-reload', capture=False)


def install_quadlets(desired, changes, stale, reload_needed, event, bindings, pod_unit=None):
    previous = {}
    try:
        for path, data in changes.items():
            previous[path] = path.read_bytes() if path.is_file() else None
            filename = str(path.relative_to(QUAD if QUAD in path.parents else CONFIG))
            if data is None:
                path.unlink(missing_ok=True)
                event('dropin_removed', file=filename)
            else:
                atomic(path, data)
                event('installed', file=filename)
        if reload_needed: reload_units()
        else: OUT.line('SKIP', 'systemd daemon-reload not required')
        units = loaded_units(desired)
        if pod_unit:
            managed_pod_unit_info(pod_unit, required=True)
        for filename in bindings:
            unit = desired[filename]['unit']
            require_appnet_dropin(unit, units[unit])
        container_units = {meta['unit']: units[meta['unit']] for meta in desired.values()
                           if meta['kind'] == 'container'}
        stale_units = {meta['unit'] for meta in stale.values()}
        for unit, info in container_units.items():
            required = {dep for key in ('Requires', 'Requisite', 'BindsTo') for dep in info.get(key, '').split()}
            if pod_unit and any(pod_unit.name not in info.get(key, '').split() for key in ('Requires', 'After', 'PartOf')):
                fail(f'{unit} is missing its dependency on managed Pod unit {pod_unit.name}')
            removed = required & stale_units
            if removed:
                fail(f'{unit} requires removed unit(s): ' + ', '.join(sorted(removed)))
        return container_units, list(service_order(container_units))
    except (Exception, KeyboardInterrupt):
        if previous:
            try:
                for path, data in previous.items():
                    if data is None: path.unlink(missing_ok=True)
                    else: atomic(path, data)
                reload_units()
                OUT.line('INFO', 'Restored previous Quadlet definitions')
            except (DeployError, OSError) as error:
                OUT.line('WARN', f'Could not restore previous Quadlet definitions: {error}')
        raise


def service_order(units):
    graph = TopologicalSorter({unit: set(info.get('After', '').split()) & units.keys()
                               for unit, info in units.items()})
    try:
        graph.prepare()
    except CycleError as error:
        fail('Circular systemd ordering: ' + ' -> '.join(error.args[1]))
    # Prefer required services first when systemd leaves their order open.
    predecessors = {unit: {dep for key in ('Requires', 'Requisite', 'BindsTo', 'PartOf')
                           for dep in info.get(key, '').split()} & units.keys()
                    for unit, info in units.items()}
    pending = set(units)
    ready = set(graph.get_ready())
    while ready:
        candidates = sorted(ready)
        unit = next((name for name in candidates if not predecessors[name] & pending), candidates[0])
        yield unit
        pending.remove(unit)
        ready.remove(unit)
        graph.done(unit)
        ready.update(graph.get_ready())


def running_image(container, image_id):
    return bool(container and container.get('State', {}).get('Running') and
                container.get('Image', '').removeprefix('sha256:') == image_id.removeprefix('sha256:'))


def resolve_image(image, platform, refresh, event):
    def inspect_image(reference):
        fmt = '{{.Id}} {{.Os}}/{{.Architecture}}' if platform else '{{.Id}}'
        output = run('podman', 'image', 'inspect', '--format', fmt, reference).stdout.strip()
        image_id, _, detected = output.partition(' ')
        return image_id if not platform or detected == platform else ''

    if not refresh and exists('image', image):
        image_id = inspect_image(image)
        if image_id:
            event('image_cached', image=image)
            return image_id
        if not platform:
            fail(f'Empty image ID: {image}')
    OUT.line('PULL', short_image(image))
    # podman pull defaults to always, including versions without --policy.
    options = ('--platform', platform) if platform else ()
    result = run('podman', 'pull', '--quiet', *options, image, capture=False)
    reference = result.stdout.strip() if platform else image
    if not reference:
        fail(f'Podman returned no image ID for {image} ({platform})')
    image_id = inspect_image(reference)
    if not image_id:
        fail(f'Image {image} does not match platform {platform}' if platform else f'Empty image ID: {image}')
    event('image_pulled', image=image)
    return image_id


def verify_services(containers, plans):
    units = loaded_units(containers)
    for filename, meta in containers.items():
        unit = meta['unit']
        if units[unit].get('ActiveState') != 'active':
            fail(f'Service not active: {unit}')
        if units[unit].get('Job') not in (None, '', '0'):
            fail(f'Service still has a pending systemd job: {unit}')
        if not running_image(assert_runtime(meta, True), plans[filename]['image_id']):
            fail(f'Container not running expected image: {meta["resource"]}')


def invalidate_service(state, filename):
    previous = state.pop(filename, {})
    if 'deployed_at' in previous:
        state[filename] = {'deployed_at': previous['deployed_at']}


def stop_stale_containers(stale, registered_replacements, event):
    remaining = Counter(meta['resource'] for meta in stale.values())
    for filename, meta in stale.items():
        unit, resource = meta['unit'], meta['resource']
        event('remove_begin', unit=unit)
        info = unit_info(unit)
        if info['LoadState'] != 'not-found':
            if not same_path(info.get('SourcePath'), QUAD / filename):
                fail(f'Systemd unit conflict: {unit}')
            system('stop', unit, capture=False)
        remaining[resource] -= 1
        if remaining[resource]:
            continue
        replacement = registered_replacements.get(resource)
        if replacement:
            # A previous attempt may have started the replacement already.
            assert_runtime(replacement, True)
        elif exists('container', resource):
            fail(f'Container remains after stop: {resource}')


def apply_services(containers, units, order, plans, updates, state, state_path, event):
    filenames = {meta['unit']: filename for filename, meta in containers.items()}
    actions = {}
    for unit in order:
        filename = filenames[unit]
        meta, plan = containers[filename], plans[filename]
        info = unit_info(unit)
        if info.get('Job') not in (None, '', '0'):
            # Join a queued start/restart from an earlier dependency operation.
            system('start', unit, capture=False)
            info = unit_info(unit)
        running = info.get('ActiveState') == 'active' and running_image(assert_runtime(meta, True), plan['image_id'])
        if filename not in updates and running:
            continue
        action = 'restart' if units[unit].get('ActiveState') == 'active' else 'start'
        actions[filename] = action
        invocation = info.get('InvocationID', '').strip('0')
        if running and invocation and info['InvocationID'] != units[unit].get('InvocationID'):
            continue
        if filename not in updates:
            invalidate_service(state, filename)
            save(state_path, state)
        event(action + '_begin', unit=unit, image=plan['image'], image_id=plan['image_id'])
        system('restart' if info.get('ActiveState') == 'active' else 'start', unit, capture=False)
    return actions


def compose_path(app):
    project = BASE / app
    for name in ('compose.yml', 'compose.yaml'):
        compose = project / name
        if compose.is_file():
            return compose
    fail(f'Compose not found: {project / "compose.yml"} or {project / "compose.yaml"}')


def read_compose_env(path):
    values = {}
    for number, line in enumerate(path.read_text(encoding='utf-8-sig').splitlines(), 1):
        if not line.strip() or line.lstrip().startswith('#'):
            continue
        key, separator, raw = line.lstrip().removeprefix('export ').partition('=')
        key = key.strip()
        if not separator or not re.fullmatch(r'[A-Za-z_][A-Za-z0-9_]*', key):
            fail(f'Expected NAME=VALUE in {path}:{number}')
        value = raw.lstrip()
        if value.startswith(('"', "'")):
            try:
                parts = shlex.split(value, comments=True)
            except ValueError:
                parts = []
            if len(parts) != 1:
                fail(f'Invalid quoted environment value in {path}:{number}')
            value = parts[0]
        else:
            value = re.split(r'[ \t]+#', raw, maxsplit=1)[0].strip()
        values[key] = value
    return values


def render_compose(compose, env_file):
    source = env_file if env_file is not None else compose.with_name('compose.env')
    if env_file is None and not source.exists() and not source.is_symlink():
        return None
    if not source.is_file():
        fail(f'Compose environment file not found or not a regular file: {source}')
    values = read_compose_env(source)
    text = compose.read_text(encoding='utf-8')

    def substitute(match):
        sigil, expression = match.groups()
        if sigil == '$$':
            return match.group()[1:]
        parts = re.fullmatch(r'([A-Za-z_][A-Za-z0-9_]*)(?:(:?[-?])([^{}]*))?', expression)
        if not parts:
            line = text.count('\n', 0, match.start()) + 1
            fail(f'Unsupported Compose substitution in {compose}:{line}; '
                 'use ${NAME}, ${NAME:-default}, or ${NAME:?message}')
        name, operator, operand = parts.groups()
        value = values.get(name)
        empty_is_missing = operator in (':-', ':?')
        if value is not None and (value != '' or not empty_is_missing):
            return value
        if operator in ('-', ':-'):
            return operand
        reason = f'empty in {source}' if value == '' else f'missing from {source}'
        detail = f': {operand}' if operand else ''
        fail(f'Compose variable {name} is {reason}{detail}')

    rendered = re.sub(r'(\$\$?)\{([^}\r\n]*)\}', substitute, text)
    return rendered if rendered != text else None


def strip_compose_extensions(content):
    try:
        import yaml
    except ImportError:
        fail('Top-level Compose extensions require PyYAML for the Python running appctl (python3-yaml on Debian)')
    try:
        # Resolve aliases as YAML nodes before dropping extension keys. Keep scalar
        # text and merge keys in YAML so Podlet still interprets their values.
        document = yaml.compose(content, Loader=yaml.SafeLoader)
        if not isinstance(document, yaml.MappingNode):
            return None
        fields = [(key, value) for key, value in document.value
                  if not (isinstance(key, yaml.ScalarNode) and key.value.startswith('x-')
                          and key.value != 'x-appctl-pod')]
        if len(fields) == len(document.value):
            return None
        document.value = fields
        return yaml.serialize(document, Dumper=yaml.SafeDumper, allow_unicode=True)
    except (yaml.YAMLError, RecursionError):
        fail('Could not prepare Compose extensions. Check the YAML and its anchor references.')


def generate_quadlets(compose, directory, rendered):
    command = ('podlet', '--podman-version', PODMAN_VERSION, '--file', directory,
               '--absolute-host-paths', str(compose.parent), '--install', '--wanted-by', 'default.target',
               '--skip-services-check', 'compose')
    output = Path(directory)
    try:
        run(*command, str(compose) if rendered is None else '-', capture=False, input_text=rendered)
    except CommandError as error:
        if 'compose extensions are not supported' not in error.stderr or any(output.iterdir()):
            raise
        content = rendered if rendered is not None else compose.read_text(encoding='utf-8')
        prepared = strip_compose_extensions(content)
        if prepared is None:
            raise
        run(*command, '-', capture=False, input_text=prepared)
    return {path.name: path for path in output.iterdir()}


def compose_for_podlet(compose, env_file):
    rendered = render_compose(compose, env_file)
    content = rendered if rendered is not None else compose.read_text(encoding='utf-8')
    # Consume appctl's own top-level scalar before conversion.
    entries = list(re.finditer(r"""^(?:x-appctl-pod|'x-appctl-pod'|"x-appctl-pod")[ \t]*:(.*)$""",
                               content, re.MULTILINE))
    if not entries:
        return None, rendered
    if len(entries) != 1:
        fail(f'Duplicate x-appctl-pod in {compose.name}')
    entry = entries[0]
    value = re.fullmatch(r"""[ \t]+(['"]?)([A-Za-z0-9][A-Za-z0-9_.-]*)\1(?:[ \t]+#.*)?[ \t]*""", entry[1])
    if value is None:
        fail(f'x-appctl-pod must be a single-line Podman pod name in {compose.name}')
    return value[2], content[:entry.start()] + content[entry.end():]


def appnet_reply(result, label):
    try:
        report = json.loads(result.stdout)
    except ValueError:
        fail(f'{label} did not return valid JSON')
    if not isinstance(report, dict) or report.get('version') != 1:
        fail(f'{label} must return a version 1 JSON object')
    return report


def read_appnet_status(*args):
    command = (*SUDO_APPNET, 'status', *args)
    result = run(*command, ok=(0, 1))
    if result.returncode and not result.stdout.strip():
        raise CommandError(command, result.returncode, result.stdout, result.stderr)
    report = appnet_reply(result, 'Appnet status')
    if any(not isinstance(report.get(key), list) for key in ('bridges', 'services', 'issues')):
        fail('Appnet status did not return registration and bridge information')
    return result, report


def appnet_status(*args):
    result, report = read_appnet_status(*args)
    if report.get('complete') is not True or result.returncode:
        # Status supplies registration and resolver metadata. The IP and DNAT
        # queries independently check the live resources needed by this deploy.
        required = {'authorization', 'platform', 'registry', 'config'}
        if (result.returncode != 1 or report.get('complete') is not False or not report['issues']
                or any(not isinstance(issue, dict) or issue.get('component') in required
                       for issue in report['issues'])):
            raise CommandError((*SUDO_APPNET, 'status', *args), result.returncode, '', result.stderr)
    return report


def appnet_dnat():
    command = (*SUDO_APPNET, 'dnat', 'list')
    result = run(*command, ok=(0, 1))
    if result.returncode and not result.stdout.strip():
        raise CommandError(command, result.returncode, '', result.stderr)
    report = appnet_reply(result, 'Appnet dnat list')
    if any(issue.get('component') == 'dnat_pending' for issue in report.get('issues', [])):
        fail('Appnet has an unfinished DNAT batch; retry the originating project operation or ask the administrator to recover it')
    if result.returncode or report.get('complete') is not True or not isinstance(report.get('items'), list):
        fail('Appnet dnat list did not return a complete mapping inventory')
    return report['items']


def checked_ipv4(address, source):
    if isinstance(address, str):
        try:
            return str(ipaddress.IPv4Address(address))
        except ValueError:
            pass
    fail(f'{source} did not contain a valid IPv4 address')


def check_appnet_ip(service, kind, workload, workload_id, bridge, *, ipv4=None, member=None):
    command = (*SUDO_APPNET, 'ip', service)
    if member:
        command += ('--member', member[0])
    report = appnet_reply(run(*command), f'Appnet ip {service}')
    if (report.get('service'), report.get('kind'), report.get('name'),
            report.get('id'), report.get('bridge')) != (service, kind, workload, workload_id, bridge):
        fail(f'Appnet IP for {service} does not match {kind} {workload} on {bridge}')
    address = checked_ipv4(report.get('ipv4'), f'Appnet ip {service}')
    members = report.get('members')
    if ipv4 is not None and address != ipv4:
        fail(f'Appnet IPv4 for {service} is {address}, expected {ipv4}')
    if not isinstance(members, list) or any(not isinstance(item, dict) for item in members):
        fail(f'Appnet ip {service} did not return a valid member list')
    if member and (len(members) != 1 or
                   (members[0].get('name'), members[0].get('id'), members[0].get('ipv4')) != (*member, address)):
        fail(f'Appnet did not confirm {member[0]} shares the IPv4 address of {workload}')
    return report


def inspect_pod(name):
    result = json.loads(run('podman', 'pod', 'inspect', '--', name).stdout)
    pod = result[0] if isinstance(result, list) and len(result) == 1 else result
    if not isinstance(pod, dict):
        fail(f'Cannot verify Podman pod identity: {name}')
    if pod.get('Name') != name or not isinstance(pod.get('Id'), str) or not re.fullmatch(r'[a-f0-9]{64}', pod['Id']):
        fail(f'Cannot verify Podman pod identity: {name}')
    return pod


def registered_pod(pod, report):
    name = pod['Name']
    matches = [item for item in report['services']
               if item['owner_uid'] == os.getuid() and item['workload']['kind'] == 'pod'
               and item['workload']['name'] == name]
    if not matches:
        return None
    if len(matches) != 1:
        fail(f'Ambiguous Appnet registration for pod {name}')
    return matches[0]


def check_appnet_pod(pod, service, bridge, *, ipv4=None, member=None):
    if 'net' not in (pod.get('SharedNamespaces') or ()):
        fail(f'Appnet pod {pod["Name"]} must share its network namespace')
    return check_appnet_ip(service, 'pod', pod['Name'], pod['Id'], bridge, ipv4=ipv4, member=member)


def project_pod_unit(app):
    return CONFIG / 'systemd/user' / f'appctl-{app}-pod.service'


def managed_pod_unit_info(path, *, required=False):
    info = unit_info(path.name)
    if info['LoadState'] != 'not-found' and not same_path(info.get('FragmentPath'), path):
        fail(f'Systemd unit conflict: {path.name}')
    if required and info['LoadState'] != 'loaded':
        fail(f'Systemd did not load managed Pod unit {path.name}')
    return info


def managed_pod_unit_contents(spec):
    return ('[Unit]\nDescription=Appnet Pod for appctl project\n\n'
            '[Service]\nType=oneshot\nRemainAfterExit=yes\n'
            f'ExecStart={APPCTL} _appnet-project-pod {spec["name"]} {spec["id"]} '
            f'{spec["bridge"]} {spec["ipv4"]}\n').encode()


def managed_pod_registration(app, spec, report):
    entry = next((item for item in report['services'] if item['service'] == spec['name']), None)
    if entry is not None and (
            (entry['project'], entry['owner_uid'], entry['bridge']) != (app, os.getuid(), spec['bridge'])
            or (spec['ipv4'] is not None and entry['expected_ipv4'] != spec['ipv4'])
            or (entry['workload']['kind'], entry['workload']['name']) != ('pod', spec['name'])):
        fail(f'Appnet registration conflicts with managed Pod {spec["name"]}')
    return entry


def create_project_pod(app, spec):
    name = spec['name']
    command = [*SUDO_APPNET, 'pod', 'create', name, '--bridge', spec['bridge']]
    if spec['ipv4'] is not None:
        command.extend(('--ipv4', spec['ipv4']))
    result = appnet_reply(run(*command, '--project', app, capture=False), f'Appnet pod create {name}')
    identifier = result.get('pod_id', '')
    address = checked_ipv4(result.get('ipv4'), f'Appnet pod create {name}')
    if (result.get('attached') is not True
            or (result.get('service'), result.get('owner_uid'), result.get('project'), result.get('pod_name'),
                result.get('bridge')) != (name, os.getuid(), app, name, spec['bridge'])
            or (spec['ipv4'] is not None and address != spec['ipv4'])
            or not isinstance(identifier, str) or not re.fullmatch(r'[a-f0-9]{64}', identifier)):
        fail(f'Appnet did not confirm creation and attachment of Pod {name}')
    return {**spec, 'id': identifier, 'ipv4': address}


def installed_pod_registration(definition, pod):
    for hook in definition.get('Service', {}).get('ExecStartPre', []):
        parts = hook.split()
        if len(parts) == 5 and parts[:3] == [APPCTL, '_appnet-pod-ready', pod]:
            return {'service': literal(parts[3], 'Appnet registration'), 'bridge': literal(parts[4], 'Appnet bridge')}
    return {}


def remembered_network(manifest, explicit=False):
    for key in ('network_pending', 'network'):
        if key in manifest:
            return manifest[key]
    # Read legacy project-wide selections from the owned, installed definitions.
    if manifest.get('managed_pod'):
        return {}
    bindings = manifest.get('appnet_units', {})
    networks = []
    for filename in container_services(manifest):
        if filename in bindings:
            networks.append({'bridge': bindings[filename]['bridge']})
        else:
            path = QUAD / filename
            if not path.is_file() or path.is_symlink():
                continue
            definition = parse(path)
            pod = installed_pod(definition)
            networks.append({'pod': pod, **installed_pod_registration(definition, pod)} if pod else {})
    if networks and any(value != networks[0] for value in networks):
        if explicit:
            return {}
        fail('Inconsistent installed project networks; complete the previous deployment with its explicit network selection')
    return networks[0] if networks else {}


def network_description(selection, managed=None):
    if managed:
        return f'managed Pod {managed["name"]} on {managed["bridge"]}'
    if 'pod' in selection:
        detail = f' ({selection["service"]} on {selection["bridge"]})' if 'service' in selection else ''
        return f'external Pod {selection["pod"]}{detail}'
    return f'bridge {selection["bridge"]}' if selection else 'Compose/Podman network'


def select_project_pod(args, compose_pod, manifest, previous):
    requested = getattr(args, 'managed_pod', None)
    name = requested or getattr(args, 'pod', None) or compose_pod
    bridge, ipv4 = getattr(args, 'bridge', None), getattr(args, 'ipv4', None)
    owned = manifest.get('managed_pod')
    if getattr(args, 'default_network', False):
        if owned:
            fail(f'Remove the managed Pod for {args.app} before switching to the default network')
        return None, None, None
    if owned:
        owned = dict(owned)
        if ((name and name != owned['name']) or (bridge and bridge != owned['bridge'])
                or (ipv4 and owned['ipv4'] is not None and ipv4 != owned['ipv4'])):
            fail(f'Remove the managed Pod for {args.app} before changing its name, bridge, or IPv4')
        if ipv4 and owned['ipv4'] is None:
            owned['ipv4'] = ipv4
            owned.pop('auto_ipv4', None)
        return owned['name'], owned['bridge'], owned
    if requested:
        if exists('pod', requested):
            return requested, bridge, None
        if not bridge:
            fail(f'Creating managed Pod {requested} requires --bridge')
        if len(requested) > 128 or any(not re.fullmatch(r'[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?', label)
                                       for label in requested.split('.')):
            fail(f'Managed Pod name {requested} must form a valid Appnet .internal hostname')
        for other, state in project_manifests(args.app):
            if state.get('managed_pod', {}).get('name') == requested:
                fail(f'Pod {requested} is reserved by project {other}')
        spec = {'name': requested, 'bridge': bridge, 'ipv4': ipv4, 'id': None}
        if ipv4 is None:
            spec['auto_ipv4'] = True
        return requested, bridge, spec
    if not name and not bridge:
        return previous.get('pod'), previous.get('bridge'), None
    return name, bridge, None


def start_project_pod(name, identifier, bridge, ipv4):
    pod = inspect_pod(name)
    if pod['Id'] != identifier or 'net' not in (pod.get('SharedNamespaces') or ()):
        fail(f'Pod {name} no longer matches the project-owned Pod')
    infra_id = pod.get('InfraContainerID')
    if not isinstance(infra_id, str) or not re.fullmatch(r'[a-f0-9]{64}', infra_id):
        fail(f'Missing infra container for Pod {name}')
    infra = inspect_container(infra_id)
    if (infra is None or infra.get('Id') != infra_id
            or infra.get('HostConfig', {}).get('NetworkMode') != 'none'):
        fail(f'Cannot verify Appnet infra container for Pod {name}')
    state = infra.get('State', {}).get('Status')
    if state != 'running':
        if state not in ('configured', 'created', 'initialized', 'exited', 'stopped'):
            fail(f'Cannot start Appnet Pod {name} with infra state {state}')
        if state != 'initialized':
            run('podman', 'init', '--', infra_id)
        attachment = appnet_reply(run(*SUDO_APPNET, 'attach', name, '--bridge', bridge, capture=False),
                                  f'Appnet attach {name}')
        if (attachment.get('attached') is not True
                or (attachment.get('pod_id'), attachment.get('infra_container_id'),
                    attachment.get('bridge'), attachment.get('ipv4')) != (identifier, infra_id, bridge, ipv4)):
            fail(f'Appnet attach did not confirm the project-owned Pod {name}')
        run('podman', 'start', '--', infra_id)
    check_appnet_pod(pod, name, bridge, ipv4=ipv4)


def check_project_pod_removal(app, spec, owned_members):
    name = spec['name']
    pod = inspect_pod(name) if exists('pod', name) else None
    entry = managed_pod_registration(app, spec, appnet_status('--project', app))
    if entry and not spec['id']:
        fail(f'Finish deploying project {app} to verify ownership of Pod {name} before removing it')
    if pod:
        if pod['Id'] != spec['id'] or not entry:
            fail(f'Pod {name} does not match the managed Pod for project {app}')
        members = pod.get('Containers')
        infra = pod.get('InfraContainerID')
        if (not isinstance(members, list) or not infra
                or any(not isinstance(row, dict) or not row.get('id') for row in members)):
            fail(f'Cannot verify containers in managed Pod {name}')
        if {row['id'] for row in members} - {infra} - owned_members:
            fail(f'Pod {name} has containers outside this removal')
    return entry


def resolver_file(report, bridge):
    selected = next((item for item in report['bridges'] if item['name'] == bridge), None)
    if selected is None or selected['state'] != 'ready':
        fail(f'Appnet bridge {bridge} is not ready; ask the administrator to run appnet init')
    dns = selected['dns']
    path = '/etc/appnet/resolv.conf' if selected['default'] else f'/etc/appnet/resolv.{bridge}.conf'
    if (dns['resolver_file'] != path or not dns['resolver_exists'] or dns['state'] not in ('ready', 'not_configured')
            or not Path(path).is_file() or not os.access(path, os.R_OK)):
        fail(f'Appnet DNS for {bridge} needs a working, readable {path}')
    return path


def edit_quadlet_group(data, group, replace, additions):
    lines = data.splitlines(keepends=True)
    start = next((i for i, line in enumerate(lines) if line.strip() == f'[{group}]'), None)
    extra = [f'{key}={value}\n' for key, value in additions]
    if start is None:
        return data.rstrip('\n') + f'\n\n[{group}]\n' + ''.join(extra)
    end = next((i for i in range(start + 1, len(lines))
                if re.fullmatch(r'\[[^]]+\]', lines[i].strip())), len(lines))
    kept, skipping = [], False
    for line in lines[start + 1:end]:
        if not skipping:
            skipping = line.strip().partition('=')[0].rstrip() in replace
        if skipping:
            skipping = line.rstrip().endswith('\\')
        else:
            kept.append(line if line.endswith('\n') else line + '\n')
    return ''.join([*lines[:start], lines[start].rstrip('\n') + '\n', *extra, *kept, *lines[end:]])


def appnet_port(value):
    match = re.fullmatch(r'(?:0\.0\.0\.0:)?([0-9]{1,5}):([0-9]{1,5})(?:/(tcp|udp))?', value)
    if match is None or any(not 1 <= int(port) <= 65535 for port in match.groups()[:2]):
        fail(f'Appnet requires a fixed IPv4 port mapping HOST:CONTAINER[/tcp|/udp]: {value}')
    protocol = match[3] or 'tcp'
    return f'{protocol}:{int(match[1])}', int(match[2])


def configure_deploy_network(app, pod, bridge, paths, containers, previous, report, managed=None, pod_unit=None):
    pod_entry = ({'service': managed['name'], 'bridge': managed['bridge'], 'expected_ipv4': managed['ipv4']}
                 if managed else registered_pod(pod, report) if pod else None)
    if pod_entry and bridge and pod_entry['bridge'] != bridge:
        fail(f'Appnet pod {pod["Name"]} belongs to {pod_entry["bridge"]}, not {bridge}')
    if pod and bridge and not pod_entry:
        fail(f'Pod {pod["Name"]} has no Appnet registration on {bridge}')
    pod_network = None
    if pod_entry and not managed:
        pod_network = check_appnet_pod(pod, pod_entry['service'], pod_entry['bridge'],
                                       ipv4=pod_entry['expected_ipv4'])
    pod = pod['Name'] if pod else None
    bindings, ports = {}, {}
    for filename, meta in containers.items():
        path = paths[filename]
        parsed = parse(path)
        fields = parsed['Container']
        if '--pod=' in one(fields, 'PodmanArgs'):
            fail(f'Use --pod or x-appctl-pod to select a pod for {filename}')
        entry = pod_entry
        if bridge and not pod:
            matches = [item for item in report['services']
                       if item['owner_uid'] == os.getuid() and item['project'] == app
                       and item['workload']['kind'] == 'container' and item['workload']['name'] == meta['resource']]
            if not matches:
                resource = meta['resource']
                if max(len(resource), len(app)) > 128:
                    fail(f'Appnet registration requires project and container names of at most 128 characters: {app}, {resource}')
                # Podman names may contain characters unsuitable for a service DNS label.
                registration = re.sub(r'[^a-z0-9-]+', '-', resource.lower()).strip('-')[:63].rstrip('-')
                command = ('sudo', 'env', '-u', 'SUDO_UID', APPNET, 'attach', registration,
                           '--project', app, '--owner-uid', str(os.getuid()), '--container-name', resource,
                           '--bridge', bridge)
                fail(f'{resource} has no Appnet registration for project {app}. After the deployment user '
                     f'initializes the container with --network=none, the administrator can run:\n{shlex.join(command)}')
            if len(matches) != 1 or matches[0]['bridge'] != bridge:
                fail(f'Existing Appnet registration for {meta["resource"]} does not uniquely match bridge {bridge}')
            entry = matches[0]
        binding = {'service': entry['service'], 'bridge': bridge} if bridge and not pod else None
        old_binding = previous.get('appnet_units', {}).get(filename)
        if filename in previous['files'] and old_binding != binding:
            before = network_description(old_binding or previous.get('network', {}))
            after = network_description(binding or ({'pod': pod} if pod else {}), managed)
            fail(f'{filename}: {before} -> {after}. Remove the deployed unit with appctl before changing its standalone Appnet attachment')
        if binding:
            bindings[filename] = binding
        if not (pod or entry):
            continue
        if (fields.get('Network', []) not in ([], ['none'])
                or set(fields) & {'DNS', 'DNSOption', 'DNSSearch', 'IP', 'IP6', 'NetworkAlias', 'PublishAll'}):
            fail(f'Conflicting network settings in {filename}; use the selected pod or Appnet bridge')
        data = path.read_text()
        additions = []
        if pod:
            args_value = ' '.join(filter(None, (one(fields, 'PodmanArgs'), f'--pod={pod}')))
            additions.append(('PodmanArgs', args_value))
        else:
            additions.append(('Network', 'none'))
        if entry:
            resolver = resolver_file(report, entry['bridge'])
            resolver_mounts = [mount for mount in container_mounts(fields) if mount[2] == RESOLV]
            if not resolver_mounts:
                additions.append(('Volume', f'{resolver}:{RESOLV}:ro'))
            elif resolver_mounts != [('bind', resolver, RESOLV, 'ro')]:
                fail(f'{filename} needs a single read-only resolver mount from {resolver} to {RESOLV}')
            for value in fields.get('PublishPort', []):
                key, target = appnet_port(value)
                if key in ports:
                    fail(f'Duplicate Appnet host port {key} in {filename}')
                ports[key] = {'file': filename, 'service': entry['service'], 'target': target}
            if pod:
                pod_args = f'{pod} {entry["service"]} {entry["bridge"]}'
                data = edit_quadlet_group(data, 'Service', set(), [
                    ('ExecStartPre', f'{APPCTL} _appnet-pod-ready {pod_args}'),
                    ('ExecStartPost', f'{APPCTL} _appnet-pod-member {pod_args} {meta["resource"]} {meta["unit"]}'),
                ])
                if pod_unit:
                    data = edit_quadlet_group(data, 'Unit', set(), [
                        (key, pod_unit) for key in ('Requires', 'After', 'PartOf')
                    ])
            elif one(fields, 'Notify', 'false').lower() not in ('false', 'no', '0'):
                fail(f'Appnet bridge startup uses systemd readiness after podman start in {filename}')
        elif fields.get('PublishPort'):
            fail(f'Publish ports on ordinary pod {pod} itself, or use a registered Appnet pod')
        replace = {'Network', 'PublishPort'}
        if pod:
            replace.add('PodmanArgs')
        data = edit_quadlet_group(data, 'Container', replace, additions)
        path.write_text(data)
    selection = {}
    if pod and not managed:
        selection = {'pod': pod}
        if pod_entry:
            selection.update(service=pod_entry['service'], bridge=pod_entry['bridge'])
    elif bridge and not managed:
        selection = {'bridge': bridge}
    return bindings, ports, pod_network, selection


def bridge_dropin(meta, binding, starts):
    command = starts.get(meta['unit'], [])
    if len(command) != 1 or not re.match(r'/[^\s]+/podman run ', command[0]):
        fail(f'Unsupported Quadlet ExecStart for Appnet service {meta["unit"]}')
    service = binding['service']
    resource = meta['resource']
    arguments = shlex.split(command[0])
    if len(arguments) > 3 and arguments[3] == 'systemd-%N':
        arguments[3] = 'systemd-' + meta['unit'].removesuffix('.service')
    bridge_create_command(resource, arguments)
    return (f'[Service]\nExecStart=\n'
            f'ExecStart={APPCTL} _appnet-start {service} {resource} {meta["unit"]} '
            f'--bridge {binding["bridge"]} {command[0]}\n'
            f'ExecStopPost={APPCTL} _appnet-detach {service} --bridge {binding["bridge"]}\n').encode()


def bridge_create_command(resource, command):
    if (len(command) < 8 or not re.fullmatch(r'/\S+/podman', command[0])
            or command[1:4] != ['run', '--name', resource]
            or not command[4].startswith(('--cidfile=/', '--cidfile=%t/'))
            or command[5:7] != ['--replace', '--rm']):
        fail('Unexpected Quadlet-generated Podman run arguments')
    options = command[7:]
    detach = next((i for i in range(len(options) - 1)
                   if options[i:i + 2] == ['--sdnotify=conmon', '-d']), None)
    if detach is None or not any(option == '--network=none' or options[i:i + 2] == ['--network', 'none']
                                 for i, option in enumerate(options[:detach])):
        fail('Expected Quadlet network none and conmon notification arguments')
    return [command[0], 'create', *command[2:5], *options[:detach],
            '--sdnotify=ignore', *options[detach + 2:]]


def start_appnet_container(service, resource, unit, command, *, bridge=None):
    create = bridge_create_command(resource, command)
    notify = os.environ.get('NOTIFY_SOCKET', '')
    if not notify.startswith(('/', '@')) or os.environ.get('PODMAN_SYSTEMD_UNIT') != unit:
        fail(f'Appnet container must be started by systemd unit {unit}')
    podman = command[0]
    result = run(*create)
    container_id = result.stdout.strip()
    if not re.fullmatch(r'[a-f0-9]{64}', container_id):
        fail(f'Podman did not return a container ID for {resource}')
    run(podman, 'init', '--', container_id)
    bridge_args = ('--bridge', bridge) if bridge else ()
    attached = appnet_reply(run(*SUDO_APPNET, 'attach', service, *bridge_args, capture=False),
                            f'Appnet attach {service}')
    attached_bridge = attached.get('bridge')
    if (attached.get('attached') is not True
            or (attached.get('service'), attached.get('owner_uid'), attached.get('container_name'),
                attached.get('container_id')) != (service, os.getuid(), resource, container_id)
            or not isinstance(attached_bridge, str) or not NAME.fullmatch(attached_bridge)
            or not isinstance(attached.get('ipv4'), str)):
        fail(f'Appnet attach did not confirm the new container {resource}')
    if bridge and attached_bridge != bridge:
        fail(f'Appnet container {resource} is attached to {attached_bridge}, expected {bridge}')
    run(podman, 'start', '--', container_id)
    check_appnet_ip(service, 'container', resource, container_id, attached_bridge, ipv4=attached['ipv4'])
    with socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM) as client:
        client.sendto(b'READY=1', '\0' + notify[1:] if notify.startswith('@') else notify)
    exit_code = run(podman, 'wait', '--condition=exited', '--', container_id).stdout.strip()
    if not exit_code.isdigit() or int(exit_code) > 255:
        fail(f'Unexpected Podman exit code for {resource}: {exit_code}')
    return int(exit_code)


def appnet_unit_hook(argv):
    action, *params = argv
    if action == '_appnet-start' and len(params) > 3:
        service, resource, unit, *command = params
        # Accept the older generated ExecStart command during an appctl upgrade.
        bridge = None
        if command[:1] == ['--bridge'] and len(command) > 2:
            bridge = literal(command[1], 'Appnet bridge')
            command = command[2:]
        return start_appnet_container(literal(service, 'Appnet service'), literal(resource, 'container'),
                                      literal(unit, 'systemd unit'), command, bridge=bridge)
    if action == '_appnet-detach' and (len(params) == 1 or (len(params) == 3 and params[1] == '--bridge')):
        bridge_args = ('--bridge', literal(params[2], 'Appnet bridge')) if len(params) == 3 else ()
        run(*SUDO_APPNET, 'detach', literal(params[0], 'Appnet service'), *bridge_args, capture=False)
        return 0
    if action == '_appnet-pod-ready' and len(params) == 3:
        pod, service, bridge = (literal(arg, 'Appnet pod or registration') for arg in params)
        check_appnet_pod(inspect_pod(pod), service, bridge)
        return 0
    if action == '_appnet-pod-member' and len(params) == 5:
        pod, service, bridge, resource, unit = (literal(arg, 'Appnet pod or member') for arg in params)
        container = assert_container_owner(resource, (unit,))
        if container is None:
            fail(f'Container missing for Appnet pod member {resource}')
        member = resource, require_container_id(container, resource)
        check_appnet_pod(inspect_pod(pod), service, bridge, member=member)
        return 0
    if action == '_appnet-project-pod' and len(params) == 4:
        name, identifier, bridge, ipv4 = params
        if not re.fullmatch(r'[a-f0-9]{64}', identifier):
            fail(f'Invalid project Pod ID for {name}')
        start_project_pod(literal(name, 'Appnet Pod'), identifier, literal(bridge, 'Appnet bridge'),
                          str(ipaddress.IPv4Address(ipv4)))
        return 0
    fail(f'Invalid Appnet systemd hook: {action}')


def plan_dnat(manifest, desired, forwards):
    owned = manifest.get('appnet_ports', {})
    actual = {f'{row["protocol"]}:{row["host_port"]}': row for row in forwards}
    for key, forward in actual.items():
        old = owned.get(key)
        if key not in desired and old is None:
            continue
        if (old is None or (forward['service'], forward['container_port']) != (old['service'], old['target'])
                or forward.get('exclude_interfaces')):
            fail(f'Appnet host port {key} belongs to another mapping; appctl will preserve it')
    remove = [key for key, old in owned.items() if desired.get(key) != old]
    add = [key for key, target in desired.items()
           if owned.get(key) != target or key not in actual or actual[key]['state'] != 'installed']
    for key in add:
        if int(key.split(':')[1]) < 1024:
            current = actual.get(key, {})
            target = desired[key]
            if (current.get('service'), current.get('container_port')) != (target['service'], target['target']):
                fail(f'Publishing or replacing Appnet host port {key} requires a port in 1024–65535 for a deployment account')
    return [(key, key in actual) for key in sorted(remove)], sorted(add)


def resume_dnat(manifest, manifest_path, *, replay=True):
    batch = manifest.get('dnat_pending')
    if batch is None:
        return False
    command = [*SUDO_APPNET, 'dnat', 'apply']
    for operation in ('remove', 'add'):
        for key, forward in sorted(batch[operation].items()):
            command.extend(('--' + operation, f'{forward["service"]}:{key}:{forward["target"]}'))
    # Persist the journal's directory entry before Appnet can change the host.
    directory = os.open(manifest_path.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)
    try:
        response = run(*command, capture=False)
    except CommandError as error:
        try:
            receipt = json.loads(error.stdout)
        except (TypeError, ValueError):
            receipt = None
        if not isinstance(receipt, dict) or receipt.get('version') != 1 or receipt.get('rejected') is not True:
            raise
        if replay:
            # The rejection describes this invocation. An earlier attempt may
            # have committed before losing its reply. Preserve any such claim.
            live = {f'{row["protocol"]}:{row["host_port"]}': row for row in appnet_dnat()}
            for key, target in batch['add'].items():
                old = manifest.get('appnet_ports', {}).get(key, {})
                row = live.get(key, {})
                if ((row.get('service'), row.get('container_port')) == (target['service'], target['target'])
                        and not row.get('exclude_interfaces')
                        and (old.get('service'), old.get('target')) != (target['service'], target['target'])):
                    fail(f'DNAT replay rejected, but {key} already points to {target["service"]}:{target["target"]}. '
                         f'The batch was retained. Check appnet dnat list before retrying. {error.details}')
        del manifest['dnat_pending']
        save(manifest_path, manifest)
        if not replay:
            raise
        OUT.line('WARN', 'Appnet rejected the previous DNAT batch; replanning from the current port inventory')
        return False
    result = appnet_reply(response, 'Appnet dnat apply')
    if any(type(result.get(key)) is not int or result[key] < 0 for key in ('added', 'updated', 'removed')):
        fail('Appnet did not confirm the DNAT batch; retry this operation')
    manifest['appnet_ports'] = batch['ports']
    del manifest['dnat_pending']
    save(manifest_path, manifest)
    OUT.line('OK', f'Appnet DNAT: {result["added"]} added, {result["updated"]} updated, {result["removed"]} removed')
    return True


def apply_dnat(manifest, manifest_path, desired, changes):
    remove, add = changes
    if not (remove or add):
        return
    owned = manifest.get('appnet_ports', {})
    # Container updates can take time. Check ownership again before journaling
    # an initial batch; replay uses exactly the already journaled arguments.
    keys = {key for key, _ in remove} | set(add)
    affected = {key: owned[key] for key in keys if key in owned}
    targets = {key: desired[key] for key in add}
    remove, add = plan_dnat({'appnet_ports': affected}, targets, appnet_dnat())
    withdrawals = {key: owned[key] for key, present in remove if present}
    additions = {key: desired[key] for key in add}
    ports = dict(owned)
    for key, _ in remove:
        del ports[key]
    ports.update(additions)
    if not withdrawals and not additions:
        manifest['appnet_ports'] = ports
        save(manifest_path, manifest)
        return
    manifest['dnat_pending'] = {'remove': withdrawals, 'add': additions, 'ports': ports}
    save(manifest_path, manifest)
    resume_dnat(manifest, manifest_path, replay=False)


def deploy(args, project, event):
    app = args.app
    mp=project/'manifest.json'; sp=project/'state.json'
    manifest = load_manifest(mp)
    if manifest.get('remove_pending'):
        fail(removal_retry(args.app, manifest['remove_pending']))
    recovered_dnat = resume_dnat(manifest, mp)
    compose = compose_path(app)
    owned = manifest['files']
    state=load(sp,{})
    OUT.phase('[1/4] Generate & validate Quadlet')
    # Preflight all generated files and config sources before changing services.
    with tempfile.TemporaryDirectory(prefix='appctl-') as tmp:
        compose_pod, rendered = compose_for_podlet(compose, args.env_file)
        explicit = compose_pod or any(getattr(args, flag, None) for flag in ('pod', 'managed_pod', 'bridge', 'default_network'))
        previous = remembered_network(manifest, explicit)
        pod_name, bridge, managed = select_project_pod(args, compose_pod, manifest, previous)
        desired_paths = generate_quadlets(compose, tmp, rendered)
        if not desired_paths or any(not p.is_file() or p.suffix not in TYPES for p in desired_paths.values()):
            fail('Unexpected Podlet output or no units')
        desired={f:metadata(p) for f,p in desired_paths.items()}
        containers={f:m for f,m in desired.items() if m['kind']=='container'}
        if not containers: fail('No container units generated; empty project not supported')
        stale = {f: m for f, m in owned.items() if f not in desired and m['kind'] == 'container'}
        pod = inspect_pod(pod_name) if pod_name and (not managed or exists('pod', pod_name)) else None
        if pod and managed and not manifest.get('managed_pod'):
            managed = None
        if (pod_name or bridge) and any(meta['kind'] == 'network' for meta in desired.values()):
            fail('Remove Compose network definitions when deploying into a pod or Appnet bridge')
        infra = None
        if pod and pod.get('InfraContainerID') and Path(APPNET).is_file():
            infra = inspect_container(pod['InfraContainerID'])
            if infra is None:
                fail(f'Cannot verify the infra container for pod {pod_name}')
        appnet_pod = infra and infra.get('HostConfig', {}).get('NetworkMode') == 'none'
        pod_unit = None
        managed_ready = False
        pod_info = {}
        if managed:
            report = appnet_status('--project', app)
            entry = managed_pod_registration(app, managed, report)
            if pod:
                if not entry or (managed['id'] and pod['Id'] != managed['id']):
                    fail(f'Existing Pod {pod_name} does not match the Appnet registration for project {app}')
                if not managed['id']:
                    address = checked_ipv4(entry.get('expected_ipv4'), f'Appnet registration {pod_name}')
                    check_appnet_pod(pod, pod_name, bridge, ipv4=address)
                    managed['ipv4'] = address
                managed['id'] = pod['Id']
                managed_ready = bool(infra and infra.get('State', {}).get('Running'))
                if managed_ready and entry['attachment']['state'] != 'attached':
                    fail(f'Running Pod {pod_name} has Appnet attachment state {entry["attachment"]["state"]}. '
                         f'Check sudo -n {APPNET} ip {pod_name}. If repair requires a restart, stop all '
                         f'member units during maintenance, stop infra with podman stop {pod["InfraContainerID"]}, '
                         f'then run appctl deploy {app}')
            else:
                if entry:
                    fail(f'Pod {pod_name} is missing but still registered in Appnet; clear that registration before redeploying')
                managed['id'] = None
                if managed.get('auto_ipv4'):
                    managed['ipv4'] = getattr(args, 'ipv4', None)
                    if managed['ipv4'] is not None:
                        del managed['auto_ipv4']
            pod_unit = project_pod_unit(app)
            if (pod_unit.name in {meta['unit'] for meta in (*owned.values(), *desired.values())}
                    or pod_name in {meta['resource'] for meta in containers.values()}):
                fail(f'Managed Pod {pod_name} conflicts with a project unit or container')
            current_pod_unit = installed_dropin(pod_unit)
            pod_info = managed_pod_unit_info(pod_unit)
            if current_pod_unit is not None and not manifest.get('managed_pod'):
                fail(f'Unmanaged Pod unit: {pod_unit}')
        elif pod and previous.get('pod') == pod_name and previous.get('service'):
            if not appnet_pod:
                fail(f'Cannot verify the saved Appnet network for external Pod {pod_name}')
            report = appnet_status(previous['service'])
            entry = registered_pod(pod, report)
            if not entry or (entry['service'], entry['bridge']) != (previous['service'], previous['bridge']):
                fail(f'External Pod {pod_name} no longer matches its saved Appnet registration')
        elif appnet_pod:
            # A shared pod registration may have a different name and project.
            report = appnet_status()
        elif bridge and not pod:
            report = appnet_status('--project', app)
        else:
            report = {'bridges': [], 'services': []}
        bindings, ports, pod_network, selection = configure_deploy_network(
            app, pod or ({'Name': pod_name} if managed else None), bridge, desired_paths,
            containers, manifest, report, managed=managed, pod_unit=pod_unit.name if pod_unit else None)
        requested_ip = getattr(args, 'ipv4', None)
        if pod and not managed and requested_ip and (not pod_network or pod_network['ipv4'] != requested_ip):
            fail(f'Existing Pod {pod_name} does not have the requested Appnet IPv4 {requested_ip}')
        if selection != previous or (managed and not manifest.get('managed_pod')):
            OUT.line('PLAN', f'Project network: {network_description(previous)} -> {network_description(selection, managed)}')
        if managed_ready:
            pod_network = check_appnet_pod(pod, pod_name, bridge, ipv4=managed['ipv4'])
        registrations = {row['service']: row for row in report['services']}
        addresses = {filename: checked_ipv4(registrations[binding['service']].get('expected_ipv4'), binding['service'])
                     for filename, binding in bindings.items()}
        pod_members = {row.get('name'): row.get('id') for row in pod_network['members']} if pod_network else {}
        if ports:
            for other_app, other in project_manifests(app):
                reserved = other.get('appnet_ports', {}).keys() | other.get('dnat_pending', {}).get('add', {}).keys()
                shared = ports.keys() & reserved
                if shared:
                    fail(f'Appnet host ports reserved by {other_app}: ' + ', '.join(sorted(shared)))
        forwards = appnet_dnat() if ports or manifest.get('appnet_ports') else []
        dnat_changes = plan_dnat(manifest, ports, forwards)
        requested_volumes = {name for f in containers
                             for name in named_volumes(parse(desired_paths[f])['Container'])}
        claims = check_collisions(app, desired, manifest, requested_volumes)
        wanted_dropins = project_dropins(compose.parent, containers)
        owned_dropins = owned_project_dropins(manifest)
        stale_dropins = {path for path in owned_dropins if path.parent.stem in stale}
        dropin_changes = {}
        for path in sorted(owned_dropins | wanted_dropins.keys()):
            current = installed_dropin(path)
            if current is not None and path not in owned_dropins:
                fail(f'Unmanaged drop-in: {path}; move it aside before deploying')
            data = wanted_dropins.get(path)
            if path not in stale_dropins and data != current:
                dropin_changes[path] = data
        dropin_updates = {path.parent.stem for path in dropin_changes}
        wanted_names = sorted(str(path.relative_to(QUAD)) for path in wanted_dropins)
        if bindings:
            starts = preflight_generator(desired, desired_paths, stale, dropin_changes)
        for filename, meta in containers.items():
            path = appnet_dropin(meta['unit'])
            current = installed_dropin(path)
            if current is not None and filename not in manifest.get('appnet_units', {}):
                fail(f'Unmanaged Appnet systemd drop-in: {path}')
            if filename in bindings:
                data = bridge_dropin(meta, bindings[filename], starts)
                if data != current:
                    dropin_changes[path] = data
                    dropin_updates.add(filename)
        # Retain resource definitions and ownership even if removed from Compose.
        for f,m in desired.items():
            dest=QUAD/f
            if m['kind']!='container' and dest.exists() and dest.read_bytes()!=desired_paths[f].read_bytes():
                fail(f'Network/volume changed: {f}; manual migration required')
        # All new config paths must be valid before any pull or stop.
        for f in containers: file_inputs(desired_paths[f])
        OUT.line('OK', f'{len(containers)} service(s), {len(desired)-len(containers)} resource definition(s) validated')
        OUT.phase('[2/4] Resolve images & build deployment plan')
        plans={}; images={}; reload_needed=False
        for f,m in sorted(containers.items()):
            p = desired_paths[f]
            fields = parse(p)['Container']
            image = one(fields, 'Image')
            platform = container_platform(fields, f)
            key = image, platform
            if key not in images:
                images[key] = resolve_image(image, platform, args.pull, event)
            image_id=images[key]; inputs=fingerprint_inputs(p,image_id,dropin_changes); fp=hash_inputs(inputs)
            obj=inspect_container(m['resource']); info=unit_info(m['unit'])
            running = info.get('ActiveState') == 'active' and running_image(obj, image_id)
            prev=state.get(f,{})
            same= (QUAD/f).is_file() and (QUAD/f).read_bytes()==p.read_bytes()
            reasons=[]
            details=[]
            if args.force: reasons.append('forced')
            if not prev.get('fingerprint'):
                reasons.append('new service' if f not in owned and not same else 'incomplete deployment state')
                if inputs['dropins']: reload_needed=True
            elif prev.get('fingerprint')!=fp:
                old=prev.get('inputs',{})
                if prev.get('image_id')!=image_id or prev.get('image')!=image: reasons.append('image changed')
                if old.get('quadlet')!=inputs['quadlet']: reasons.append('Quadlet changed')
                for key, title in [('files','config'),('dropins','drop-in')]:
                    paths=changed_paths(old.get(key,{}),inputs[key])
                    if paths:
                        reasons.append(title+' changed')
                        details.extend(paths)
                        if key=='dropins': reload_needed=True
                if not reasons: reasons.append('deployment fingerprint changed')
            if prev and not same and 'Quadlet changed' not in reasons: reasons.append('Quadlet differs')
            if f in dropin_updates and 'drop-in changed' not in reasons:
                reasons.append('drop-in differs')
            if (prev or same) and not running: reasons.append('not running expected image')
            if running and f in bindings:
                binding = bindings[f]
                registration = registrations[binding['service']]
                if registration['attachment']['state'] in ('detached', 'stale', 'link_down'):
                    reasons.append('Appnet attachment is not ready')
                elif not reasons:
                    check_appnet_ip(binding['service'], 'container', m['resource'],
                                    require_container_id(obj, m['resource']), binding['bridge'],
                                    ipv4=registration['expected_ipv4'])
            if (running and pod_network
                    and pod_members.get(m['resource']) != require_container_id(obj, m['resource'])):
                reasons.append('Container is not using the selected Appnet pod network')
            if info.get('NeedDaemonReload')=='yes':
                reasons.append('systemd reload pending'); reload_needed=True
            update=bool(reasons)
            plans[f]={'fingerprint':fp,'inputs':inputs,'image':image,'image_id':image_id,'update':update}
            event('plan_update' if update else 'skip',unit=m['unit'],image=image,image_id=image_id,
                  reason=', '.join(reasons) if update else 'unchanged',paths=details)
        changes = dict(dropin_changes)
        if managed and managed['id']:
            contents = managed_pod_unit_contents(managed)
            if contents != current_pod_unit:
                changes[pod_unit] = contents
        for filename, source in desired_paths.items():
            dest = QUAD / filename
            data = source.read_bytes()
            if not dest.is_file() or dest.read_bytes() != data:
                changes[dest] = data
        pending=manifest.get('reload_pending',False)
        create_pod = bool(managed and not managed['id'])
        if managed and pod_info.get('NeedDaemonReload') == 'yes':
            reload_needed = True
        reload_needed=bool(reload_needed or changes or pending or create_pod)
        start_pod = bool(managed and (not managed_ready or pod_info.get('ActiveState') != 'active'))
        updates={f for f in plans if plans[f]['update']}
        for f,m in stale.items(): OUT.line('PLAN',m['unit'],'removed from Compose')
        OUT.line('INFO',f'{len(updates)} to update, {len(plans)-len(updates)} unchanged, {len(stale)} to remove')
        if not (reload_needed or stale or updates or start_pod):
            if (owned_dropins != wanted_dropins.keys() or manifest.get('network') != selection
                    or 'network_pending' in manifest or addresses != manifest.get('appnet_ipv4', {})):
                manifest['dropins'] = wanted_names
                manifest['network'] = selection
                manifest['appnet_ipv4'] = addresses
                manifest.pop('network_pending', None)
                save(mp, manifest)
            if any(dnat_changes):
                apply_dnat(manifest, mp, ports, dnat_changes)
                return 'success'
            return 'success' if recovered_dnat else 'noop'
        if not bindings and (reload_needed or stale):
            preflight_generator(desired, desired_paths, stale, dropin_changes)
        if create_pod and exists('pod', pod_name):
            fail(f'Pod {pod_name} appeared during deployment planning; retry the deployment')
        OUT.phase('[3/4] Apply changes')
        # Reserve names and persist a reload marker BEFORE modifying anything.
        manifest = {**manifest, 'files': {**owned, **desired}, 'named_volumes': sorted(claims),
                    'dropins': sorted(str(path.relative_to(QUAD)) for path in owned_dropins | wanted_dropins.keys()),
                    'reload_pending': bool(reload_needed or stale)}
        if bindings:
            manifest['appnet_units'] = {**manifest.get('appnet_units', {}), **bindings}
        if managed:
            manifest['managed_pod'] = managed
        manifest['network_pending'] = selection
        save(mp,manifest)
        if create_pod:
            managed = create_project_pod(app, managed)
            manifest['managed_pod'] = managed
            save(mp, manifest)
            changes[pod_unit] = managed_pod_unit_contents(managed)
            event('pod_created', unit=pod_unit.name, pod=pod_name)
        container_units, order = install_quadlets(desired, changes, stale, reload_needed, event, bindings, pod_unit)
        # The replacement units are loaded. Old definitions stay available until
        # the replacement is running, even when it needs to reuse a released port.
        for f in updates: invalidate_service(state, f)
        save(sp,state)
        registered_replacements = {m['resource']: m for f, m in containers.items() if f in owned}
        stop_stale_containers(stale, registered_replacements, event)
        OUT.phase('[4/4] Start / restart & verify')
        if start_pod:
            info = managed_pod_unit_info(pod_unit, required=True)
            action = 'restart' if info.get('ActiveState') == 'active' else 'start'
            system(action, pod_unit.name, capture=False)
            actual_pod = inspect_pod(pod_name)
            if actual_pod['Id'] != managed['id']:
                fail(f'Pod {pod_name} changed while starting the project')
            check_appnet_pod(actual_pod, pod_name, bridge, ipv4=managed['ipv4'])
        actions = apply_services(containers, container_units, order, plans, updates, state, sp, event)
        if not actions: OUT.line('SKIP','No service restart required')
        verify_services(containers, plans)
        apply_dnat(manifest, mp, ports, dnat_changes)
        if stale:
            for f in stale: (QUAD/f).unlink(missing_ok=True)
            for f in stale.keys() & manifest.get('appnet_units', {}).keys():
                path = appnet_dropin(stale[f]['unit'])
                installed_dropin(path)
                path.unlink(missing_ok=True)
                del manifest['appnet_units'][f]
            for path in sorted(stale_dropins):
                path.unlink(missing_ok=True)
                event('dropin_removed', file=str(path.relative_to(QUAD)))
            reload_units()
            loaded_units(desired)
            for f, m in stale.items():
                if unit_info(m['unit'])['LoadState'] != 'not-found':
                    fail(f'Removed unit still loaded: {m["unit"]}')
                manifest['files'].pop(f, None)
                event('removed', unit=m['unit'])
            verify_services(containers, plans)
        for f, action in actions.items():
            m=containers[f]; plan=plans[f]
            # Detect config mutation during deployment. No stale fingerprint recorded.
            if fingerprint(desired_paths[f],plan['image_id'])!=plan['fingerprint']:
                fail(f'Config changed during deployment: {m["unit"]}; retry')
            state[f]={k:v for k,v in plan.items() if k!='update'}
            state[f]['deployed_at']=now()
            event('restarted' if action=='restart' else 'started',unit=m['unit'],image=plan['image'],image_id=plan['image_id'])
        # State contains only desired, successfully deployed services.
        state={f:v for f,v in state.items() if f in containers}; save(sp,state)
        manifest['dropins'] = wanted_names
        manifest['reload_pending'] = False
        manifest['network'] = manifest.pop('network_pending')
        manifest['appnet_ipv4'] = addresses
        manifest['deployed_at'] = now()
        save(mp, manifest)
        return 'success'


def container_services(manifest):
    return {filename: meta for filename, meta in manifest.get('files', {}).items()
            if meta['kind'] == 'container'}


def select_container_service(services, app, service):
    if not service:
        return services
    filename = service + '.container'
    if filename not in services:
        fail(f'Unknown service {service} in {app}; available: ' +
             (', '.join(Path(f).stem for f in sorted(services)) or '(none)'))
    return {filename: services[filename]}


def managed_services(args, project):
    mp = project/'manifest.json'
    if not mp.is_file():
        fail(f'Project not managed: {args.app}; run appctl deploy first')
    manifest = load_manifest(mp)
    if manifest.get('remove_pending') and args.command in ('start', 'restart'):
        fail(removal_retry(args.app, manifest['remove_pending']))
    if manifest.get('reload_pending') and args.command in ('start','restart'):
        fail('Previous deployment incomplete; run appctl deploy first')
    selected = select_container_service(container_services(manifest), args.app, args.service)
    if not selected:
        fail(f'No managed container services in {args.app}')
    return manifest, dict(sorted(selected.items()))


def selected_units(args, project, runtime=None):
    manifest, selected = managed_services(args, project)
    files = manifest['files']
    # Verify every selected identity before any mutating systemctl call.
    other_manifests = dict(project_manifests(args.app))
    for other, other_manifest in other_manifests.items():
        for f,m in other_manifest['files'].items():
            for sel,sm in selected.items():
                if f == sel or m['unit'] == sm['unit'] or (m['kind'],m['resource']) == (sm['kind'],sm['resource']):
                    fail(f'Ownership conflict: {sel} / {other}')
    mounts = set()
    for f,m in selected.items():
        dest = QUAD/f
        if dest.is_symlink(): fail(f'Refusing symlink: {dest}')
        info = unit_info(m['unit'])
        if info['LoadState'] != 'not-found' and not same_path(info.get('SourcePath'),dest):
            fail(f'Systemd unit conflict: {m["unit"]}')
        # Status can report incomplete/missing units. Mutations require valid units.
        if args.command != 'status':
            if not dest.is_file() or metadata(dest) != m or info['LoadState'] != 'loaded':
                fail(f'Missing or changed managed unit {m["unit"]}; run appctl deploy first')
            if args.command in ('start','restart'):
                if info.get('NeedDaemonReload')=='yes':
                    fail(f'Unit needs daemon-reload: {m["unit"]}; run appctl deploy first')
                if f in manifest.get('appnet_units', {}):
                    require_appnet_dropin(m['unit'], info)
                # Prevent local identity/mount/lifecycle overrides; no file hashing here.
                dropins(dest)
                mounts.update(named_volumes(parse(dest)['Container']))
        container = assert_runtime(m, True)
        if runtime is not None:
            runtime[f] = (info, container)
    if mounts:
        unowned = mounts - (set(manifest['named_volumes']) | volume_names(files))
        if unowned:
            fail('Unregistered named volume(s); run appctl deploy first: ' + ', '.join(sorted(unowned)))
        for other, other_manifest in other_manifests.items():
            other_volumes = set(other_manifest['named_volumes']) | volume_names(other_manifest['files'])
            conflicts = mounts & other_volumes
            if conflicts:
                fail(f'Named volume owned by project {other}: ' + ', '.join(sorted(conflicts)))
    return selected


def runtime_status(meta):
    info = unit_info(meta['unit'])
    obj = assert_runtime(meta, True)
    return info, obj


def parse_timestamp(value):
    if not isinstance(value, str) or not value:
        return None
    # Podman emits RFC 3339 with up to nanosecond precision. Python 3.9
    # needs an explicit UTC offset and a supported fractional width.
    value = re.sub(r'\.(\d+)', lambda match: '.' + match[1][:6].ljust(6, '0'), value)
    if value.endswith('Z'):
        value = value[:-1] + '+00:00'
    try:
        timestamp = dt.datetime.fromisoformat(value)
    except ValueError:
        return None
    return timestamp if timestamp.tzinfo is not None and timestamp.year > 1 else None


def format_deployed(timestamp):
    return timestamp.astimezone(dt.timezone.utc).strftime('%Y-%m-%d %H:%M:%S') if timestamp else '-'


def format_uptime(seconds):
    if seconds is None:
        return '-'
    minutes, seconds = divmod(seconds, 60)
    hours, minutes = divmod(minutes, 60)
    days, hours = divmod(hours, 24)
    return ' '.join(f'{value}{unit}' for value, unit in zip((days, hours, minutes, seconds), 'dhms') if value) or '0s'


def latest_deployment(project, manifest, service_dates):
    timestamp = parse_timestamp(manifest.get('deployed_at'))
    if timestamp:
        return timestamp
    # Existing deployments already have these records even if their manifest
    # predates the project timestamp. History may have been pruned.
    for path in sorted((project / 'history').glob('*.json'), reverse=True):
        try:
            record = load(path, {})
        except (OSError, ValueError):
            continue
        if isinstance(record, dict) and record.get('command') == 'deploy' and record.get('result') == 'success':
            timestamp = parse_timestamp(record.get('finished_at'))
            if timestamp:
                return timestamp
    return max((date for date in service_dates.values() if date is not None), default=None)


def deployment_times(project, manifest=None, containers=None):
    if manifest is None:
        try:
            manifest = load_manifest(project / 'manifest.json')
        except (DeployError, OSError, ValueError):
            manifest = {}
    try:
        state = load(project / 'state.json', {})
    except (OSError, ValueError):
        state = {}
    services = container_services(manifest)
    containers = dict(containers or {})
    missing = services.keys() - containers.keys()
    if missing and shutil.which('podman'):
        for filename in sorted(missing):
            try:
                containers[filename] = assert_runtime(services[filename], True)
            except (DeployError, OSError, ValueError, IndexError):
                continue
    observed = time.time()
    deployed = {}
    uptimes = {}
    for filename in services:
        deployed[filename] = parse_timestamp(state.get(filename, {}).get('deployed_at'))
        runtime = (containers.get(filename) or {}).get('State') or {}
        started = parse_timestamp(runtime.get('StartedAt')) if runtime.get('Running') else None
        uptimes[filename] = max(0, int(observed - started.timestamp())) if started else None
    project_deployed = latest_deployment(project, manifest, deployed)
    project_uptime = min(uptimes.values()) if uptimes and None not in uptimes.values() else None
    project_times = format_deployed(project_deployed), format_uptime(project_uptime)
    service_times = {filename: (format_deployed(deployed[filename]), format_uptime(uptimes[filename]))
                     for filename in services}
    return state, project_times, service_times


def show_deployment_times(app, project_times, service_times, filenames=(), *, stream=None):
    deployed, uptime = project_times
    print(f'  Project {app}  |  Deployed (UTC) {deployed}  |  Uptime {uptime}', file=stream, flush=True)
    rows = [(Path(filename).stem, *service_times.get(filename, ('-', '-'))) for filename in filenames]
    if rows:
        OUT.table(('SERVICE', 'DEPLOYED (UTC)', 'UPTIME'), rows, stream=stream)


def systemd_state(info):
    load_state = info.get('LoadState', 'unknown')
    state = (info.get('ActiveState', 'unknown') + '/' + info.get('SubState', 'unknown')
             if load_state == 'loaded' else load_state)
    return state + ('*' if info.get('NeedDaemonReload') == 'yes' else '')


def list_service_name(app, service):
    return service if app in service else f'{app}/{service}'


def list_service_state(info, container_state):
    load = info['LoadState']
    if load != 'loaded':
        return {'not-found': 'missing', 'bad-setting': 'invalid'}.get(load, load)
    active = info.get('ActiveState', 'unknown')
    if active == 'failed':
        return 'failed'
    if info.get('SubState') in ('auto-restart', 'auto-restart-queued'):
        return 'restart'
    if active in ('activating', 'deactivating', 'reloading', 'refreshing'):
        return {'activating': 'start', 'deactivating': 'stop',
                'reloading': 'reload', 'refreshing': 'reload'}[active]
    if container_state == 'running':
        return 'up' if active == 'active' else 'run-only'
    if container_state == 'paused':
        return 'paused'
    if active == 'active':
        return 'no-ctr' if container_state == 'absent' else container_state
    return 'down' if active == 'inactive' else active


def normalize_ip(value):
    addr = ipaddress.ip_address(value.strip('[]').split('%', 1)[0])
    return getattr(addr, 'ipv4_mapped', None) or addr


def host_interfaces():
    if not shutil.which('ip'):
        return {}
    try:
        interfaces = json.loads(run('ip', '-j', 'address', 'show').stdout)
        return {normalize_ip(addr['local']): interface['ifname']
                for interface in interfaces for addr in interface.get('addr_info', ())
                if addr.get('family') in ('inet', 'inet6') and addr.get('local')}
    except (DeployError, OSError, ValueError):
        return {}


def published_ports(ports, interfaces):
    mappings = []
    for port in ports:
        host_port = port.get('host_port')
        if not host_port:
            continue
        host = port.get('host_ip') or '0.0.0.0'
        try:
            address = normalize_ip(host)
        except ValueError:
            binding = 'bound'
        else:
            if address.is_unspecified:
                binding = 'all'
            elif address.is_loopback:
                binding = 'local'
            else:
                binding = interfaces.get(address, 'bound')
        width = port.get('range') or 1
        target = port.get('container_port')
        mapping = f'{binding}:{host_port}'
        if width > 1:
            mapping += f'-{host_port + width - 1}'
        if target and target != host_port:
            mapping += f'->{target}'
            if width > 1:
                mapping += f'-{target + width - 1}'
        for protocol in (port.get('protocol') or 'tcp').split(','):
            mappings.append(mapping if protocol == 'tcp' else f'{mapping}/{protocol}')
    return ', '.join(dict.fromkeys(mappings)) or '-'


def show_service_list(args):
    if args.app:
        manifest = ROOT / args.app / 'manifest.json'
        if not manifest.is_file():
            fail(f'Project not managed: {args.app}; run appctl deploy first')
        projects = [(args.app, load_manifest(manifest))]
    else:
        projects = sorted(project_manifests())
    selected = []
    for app, manifest in projects:
        services = select_container_service(container_services(manifest), app, args.service)
        claimed = {}
        for key, forward in sorted(manifest.get('appnet_ports', {}).items()):
            protocol, port = key.split(':')
            claimed.setdefault(forward['file'], []).append(f'{port}->{forward["target"]}/{protocol} (Appnet)')
        selected.extend((app, filename, services[filename], claimed.get(filename, []))
                        for filename in sorted(services, key=lambda name: Path(name).stem))

    target = list_service_name(args.app, args.service) if args.service else args.app
    OUT.header('list', target)
    if not selected:
        OUT.line('INFO', 'No deployed services')
        return 0

    # Take one Podman snapshot and match names and ownership labels from the manifest.
    snapshot = json.loads(run('podman', 'ps', '--all', '--format', 'json').stdout)
    containers = {item['Names'][0]: item for item in snapshot if item.get('Names')}
    observed = int(time.time())
    interfaces = None
    rows = []
    for app, filename, meta, declared_ports in selected:
        unit = meta['unit']
        info = unit_info(unit)
        path = QUAD / filename
        unit_conflict = path.is_symlink() or (
            info['LoadState'] == 'loaded' and not same_path(info.get('SourcePath'), path))
        container = containers.get(meta['resource'])
        labels = (container or {}).get('Labels') or {}
        conflict = unit_conflict or (container is not None and labels.get('PODMAN_SYSTEMD_UNIT') != unit)
        state = (container.get('State') or 'unknown') if container is not None else 'absent'
        status = 'conflict' if conflict else list_service_state(info, state)
        uptime, ports = '-', '-'
        if not conflict and state in ('running', 'paused'):
            started = container.get('StartedAt') or 0
            if started > 0:
                uptime = format_uptime(max(0, observed - started)).replace(' ', '')
            if container.get('Ports'):
                if interfaces is None:
                    interfaces = host_interfaces()
                ports = published_ports(container['Ports'], interfaces)
        if declared_ports and not conflict:
            ports = ', '.join(([ports] if ports != '-' else []) + declared_ports)
        if info.get('NeedDaemonReload') == 'yes':
            status += '*'
        rows.append((list_service_name(app, Path(filename).stem), status, uptime, ports))
    OUT.table(('SERVICE', 'STATUS', 'UPTIME', 'PORTS'), rows,
              {'up': '32', 'down': '2', 'failed': '31', 'conflict': '31',
               'missing': '33', 'no-ctr': '33', 'restart': '33', 'paused': '33'})
    if any(status.endswith('*') for _, status, _, _ in rows):
        OUT.line('WARN', '* systemd reports daemon-reload needed')
    return 0


def installed_pod(definition):
    arguments = one(definition.get('Container', {}), 'PodmanArgs').split()
    return next((arg[6:] for arg in arguments if arg.startswith('--pod=')), None)


def installed_project_pods(files):
    return {name for filename in files if (QUAD / filename).is_file()
            if (name := installed_pod(parse(QUAD / filename)))}


def container_state(container):
    if not container:
        return 'absent'
    state = container.get('State') or {}
    return 'running' if state.get('Running') and not state.get('Paused') else state.get('Status', 'stopped')


def podman_network_row(container, fields):
    settings = (container or {}).get('NetworkSettings') or {}
    networks = settings.get('Networks') or {}
    mode = ((container or {}).get('HostConfig') or {}).get('NetworkMode')
    network = ', '.join(sorted(networks)) or mode or ', '.join(fields.get('Network', [])) or '-'
    addresses = [details['IPAddress'] for _, details in sorted(networks.items()) if details and details.get('IPAddress')]
    ipv4 = ', '.join(dict.fromkeys(addresses)) or settings.get('IPAddress') or '-'
    ports = []
    for target, bindings in sorted((settings.get('Ports') or {}).items()):
        for binding in bindings or ():
            host = binding.get('HostIp') or '0.0.0.0'
            if ':' in host:
                host = f'[{host}]'
            ports.append(f'{host}:{binding["HostPort"]}->{target}')
    state = (container or {}).get('State') or {}
    return network, container_state(container), ipv4 if state.get('Running') else '-', ', '.join(ports) or '-'


def network_status_report(selector):
    try:
        result, report = read_appnet_status(*selector)
        if not isinstance(report.get('dnat'), list):
            fail('Appnet status did not return its DNAT inventory')
    except (OSError, DeployError) as error:
        OUT.error(error)
        return {}
    if result.returncode or report.get('complete') is not True:
        issues = ', '.join(' '.join(filter(None, (issue['component'], issue.get('resource'))))
                           for issue in report['issues'])
        OUT.line('WARN', f'Incomplete Appnet status {" ".join(selector)}', issues)
        return {**report, 'complete': False}
    return report


def show_network_status(args, manifest, selected, runtime):
    OUT.header('status / network', args.app, args.service)
    if manifest.get('dnat_pending'):
        OUT.line('WARN', 'The project has an unconfirmed DNAT batch. Retry the interrupted operation.')
    managed = manifest.get('managed_pod') or {}
    saved = manifest.get('network_pending', manifest.get('network', {}))
    incomplete = False
    reports, pod_endpoints, bridges, rows, mappings = {}, {}, {}, [], []
    for filename in selected or [None]:  # A retained project Pod can have no member units.
        missing = filename is not None and not (QUAD / filename).is_file()
        if missing:
            incomplete = True
        definition = parse(QUAD / filename) if filename and not missing else {}
        pod = installed_pod(definition) or managed.get('name') or (saved.get('pod') if missing else None)
        workload = pod or selected[filename]['resource']
        kind = 'pod' if pod else 'container'
        label = Path(filename).stem if filename else '-'
        if missing:
            label += ' (missing Quadlet)'
        member = (runtime[filename][1] or {}) if filename else {}
        member_state = container_state(member) if filename else '-'
        owned_pod = bool(pod and pod == managed.get('name'))
        binding = managed if owned_pod else manifest.get('appnet_units', {}).get(filename, {})
        registration = managed['name'] if owned_pod else binding.get('service')
        bridge = binding.get('bridge', '-')
        if pod and not registration:
            binding = saved if missing and saved.get('pod') == pod else installed_pod_registration(definition, pod)
            registration, bridge = binding.get('service'), binding.get('bridge', '-')
        if not registration:
            container = member
            if pod:
                if pod not in pod_endpoints:
                    info = inspect_pod(pod) if exists('pod', pod) else {}
                    pod_endpoints[pod] = (inspect_container(info['InfraContainerID'])
                                          if info.get('InfraContainerID') and 'net' in (info.get('SharedNamespaces') or [])
                                          else None)
                container = pod_endpoints[pod] or container
            network, state, ipv4, ports = podman_network_row(container, definition.get('Container', {}))
            rows.append((label, f'{kind}/{workload}', '-', network, state, ipv4, '-', ports, member_state))
            continue

        # External Pods may be registered in another project under a different name.
        literal(registration, 'Appnet registration name')
        selector = (registration,) if args.service or (pod and not owned_pod) else ('--project', args.app)
        if selector not in reports:
            reports[selector] = network_status_report(selector)
        report = reports[selector]
        for item in report.get('bridges', []):
            if item['name'] == bridge:
                bridges[bridge] = item
        entry = next((item for item in report.get('services', []) if item['service'] == registration), {})
        attachment = entry.get('attachment', {})
        no_match = any(issue.get('component') == 'filter' for issue in report.get('issues', []))
        state = attachment.get('state', 'unregistered' if no_match or report.get('complete') else 'unknown')
        workload_info = entry.get('workload', {})
        expected_id = managed.get('id') if pod else member.get('Id')
        if entry and (entry['owner_uid'] != os.getuid() or entry.get('bridge') != bridge
                      or (workload_info.get('kind'), workload_info.get('name')) != (kind, workload)
                      or ((owned_pod or not pod) and entry['project'] != args.app)
                      or (expected_id and workload_info.get('id') and expected_id != workload_info['id'])):
            state, attachment, entry = 'conflict', {}, {}
        elif pod and 'Pod' in member and workload_info.get('id') and member['Pod'] != workload_info['id']:
            member_state = 'wrong-pod'
        actual = ', '.join(attachment.get('ipv4') or []) or '-'
        expected = entry.get('expected_ipv4') or (managed.get('ipv4') if owned_pod else None) or '-'
        rows.append((label, f'{kind}/{workload}', registration, bridge, state, actual, expected, '-', member_state))
        actual_ports = {f'{item["protocol"]}:{item["host_port"]}': item for item in report.get('dnat', [])
                        if entry and item['service'] == registration}
        for key, claim in sorted(manifest.get('appnet_ports', {}).items()):
            if claim['file'] != filename or claim['service'] != registration:
                continue
            item = actual_ports.get(key, {})
            rule = item.get('state', 'missing' if entry and report.get('complete') else 'unknown')
            if item and (item['container_port'] != claim['target'] or item.get('exclude_interfaces')):
                rule = 'conflict'
            mappings.append((label, key, claim['target'], item.get('container_port', '-'), rule,
                             item.get('target_listener', '-')))
    OUT.table(('SERVICE', 'WORKLOAD', 'APPNET REG.', 'NETWORK', 'STATE', 'LIVE IPv4', 'FIXED IPv4',
               'PODMAN PORTS', 'CONTAINER'), rows)
    if bridges:
        OUT.phase('Appnet bridges')
        bridge_rows = [(name, item.get('state', '-'), item.get('gateway', '-'), item.get('snat', '-'),
                        item.get('dns', {}).get('state', '-'), item.get('dns', {}).get('resolver_file', '-'))
                       for name, item in sorted(bridges.items())]
        OUT.table(('BRIDGE', 'STATE', 'GATEWAY', 'SNAT', 'DNS', 'RESOLVER FILE'), bridge_rows)
    if mappings:
        OUT.phase('Appnet DNAT')
        OUT.table(('SERVICE', 'HOST PORT', 'EXPECTED PORT', 'TARGET PORT', 'RULE', 'LISTENER'), mappings)
    return int(incomplete or any(not report.get('complete') for report in reports.values()))


def show_status(args, project):
    runtime = {}
    manifest = load_manifest(project / 'manifest.json')
    managed = manifest.get('managed_pod')
    selected = ({} if managed and not args.service and not container_services(manifest)
                else selected_units(args, project, runtime))
    if getattr(args, 'view', 'runtime') == 'network':
        return show_network_status(args, manifest, selected, runtime)
    deployed, project_times, service_times = deployment_times(
        project, containers={filename: obj for filename, (_, obj) in runtime.items()})
    OUT.header('status',args.app,args.service)
    show_deployment_times(args.app, project_times, service_times)
    pods = installed_project_pods(selected)
    if managed:
        pods.add(managed['name'])
    for name in sorted(pods):
        pod = inspect_pod(name) if exists('pod', name) else None
        state = pod.get('State', 'unknown') if pod else 'missing'
        if managed and name == managed['name']:
            if pod and pod['Id'] != managed['id']:
                state = 'conflict'
            OUT.line('POD', name, f'project-managed | {state} | {managed["bridge"]} | {managed["ipv4"] or "pending IPv4"}')
        else:
            OUT.line('POD', name, f'existing | {state}')
    if not selected:
        return 0
    rows = []
    for f in selected:
        info, obj = runtime[f]
        sd = systemd_state(info)
        cs = container_state(obj)
        iid = (obj or {}).get('Image','').removeprefix('sha256:')[:12] or '-'
        image=(obj or {}).get('ImageName') or deployed.get(f,{}).get('image','-')
        rows.append((Path(f).stem, sd, cs, short_image(image), iid, *service_times.get(f, ('-', '-'))))
    OUT.table(('SERVICE', 'SYSTEMD', 'CONTAINER', 'IMAGE', 'IMAGE ID', 'DEPLOYED (UTC)', 'UPTIME'), rows,
              {'active/running':'32','running':'32','inactive/dead':'2','absent':'2','failed/failed':'31','not-found':'33'})
    if any('*' in r[1] for r in rows): OUT.line('WARN','* systemd reports daemon-reload needed')
    running=sum(r[1].rstrip('*')=='active/running' and r[2]=='running' for r in rows)
    OUT.line('INFO',f'{running}/{len(rows)} services running; image tag for absent containers is last deployed')
    return 0


def require_container_id(container, service):
    container_id = container.get('Id')
    if not container_id:
        fail(f'Podman did not report a container ID for {service}')
    return container_id


def show_stats(args, project):
    _, selected = managed_services(args, project)
    targets = {}
    for filename, meta in selected.items():
        service = Path(filename).stem
        container = assert_runtime(meta, True)
        if container is None:
            OUT.diagnostic(f'Skipping {service}: no container named {meta["resource"]}')
            continue
        state = container.get('State') or {}
        if not state.get('Running'):
            OUT.diagnostic(f'Skipping {service}: container is {state.get("Status") or "not running"}')
            continue
        targets[service] = require_container_id(container, service)
    if not targets:
        fail(f'No running containers in {args.app}')

    if args.processes:
        result = 0
        for service, container_id in targets.items():
            OUT.phase(service)
            status = stream_command(['podman', 'top', '--', container_id,
                                     'user', 'pid', 'ppid', 'state', 'pcpu', 'etime', 'args'])
            if status == 130:
                return status
            result = max(result, status)
        return result

    command = ['podman', 'stats']
    if args.no_stream:
        command.append('--no-stream')
    if args.no_stream or not OUT.color:
        command.append('--no-reset')
    if args.interval is not None:
        command.append(f'--interval={args.interval}')
    command.extend(('--', *targets.values()))
    return stream_command(command)


def journal_log_matches(selected):
    # Match each unit and container name as a pair, scoped to the deployment UID.
    matches = []
    uid = os.getuid()
    for meta in selected.values():
        if matches:
            matches.append('+')
        matches.extend((f'_UID={uid}', f'_SYSTEMD_USER_UNIT={meta["unit"]}',
                        f'CONTAINER_NAME={meta["resource"]}'))
    return matches


def podman_log_ids(selected, containers):
    container_ids = []
    skipped = []
    for filename, meta in selected.items():
        service = Path(filename).stem
        container = assert_runtime(meta, True)
        containers[filename] = container
        if container is None:
            skipped.append(f'{service}: container {meta["resource"]} no longer exists')
            continue
        log_config = (container.get('HostConfig') or {}).get('LogConfig') or {}
        if log_config.get('Type') == 'none':
            skipped.append(f'{service}: the none log driver stores no output')
            continue
        container_ids.append(require_container_id(container, service))
    if not container_ids:
        fail('No Podman container logs available. ' + '. '.join(skipped))
    for reason in skipped:
        OUT.diagnostic(f'Skipping {reason}')
    return container_ids


def show_logs(args, project):
    manifest, selected = managed_services(args, project)
    containers = {}
    if args.source == 'podman':
        command = ['podman', 'logs', '--names', '--timestamps', f'--tail={args.lines}']
        targets = podman_log_ids(selected, containers)
    else:
        command = ['journalctl', '--no-pager', '--output=with-unit', f'--lines={args.lines}']
        targets = journal_log_matches(selected)
    if args.follow:
        command.append('--follow')
    if args.since is not None:
        command.append(f'--since={args.since}')
    command.extend(('--', *targets))
    _, project_times, service_times = deployment_times(project, manifest, containers)
    show_deployment_times(args.app, project_times, service_times, selected, stream=sys.stderr)
    env = dict(os.environ, SYSTEMD_COLORS='0') if args.source == 'journald' and not OUT.color else None
    return stream_command(command, env)


def display_port_mapping(value):
    parts = value.rsplit(':', 2)
    if len(parts) == 3:
        host, published, target = parts
        # Podlet can print an IPv6 address without the Compose brackets.
        if ':' in host and not host.startswith('['):
            return f'[{host}]:{published}:{target}'
    return value


def format_mount_options(options):
    return ','.join(key if value is None else f'{key}={value}' for key, value in options.items())


def container_mounts(fields):
    for value in fields.get('Volume', []):
        source, target, options = split_volume(value)
        kind = 'bind' if source.startswith(('/', '.', '~', '%')) else 'volume'
        yield kind, source or '(anonymous)', target, options
    for value in fields.get('Mount', []):
        options = mount_options(value)
        kind = options.pop('type', None) or 'mount'
        source = options.get('source') or options.get('src')
        target = options.get('target') or options.get('destination') or options.get('dst')
        coordinates = {'source', 'src', 'target', 'destination', 'dst'}
        extra = format_mount_options({key: value for key, value in options.items() if key not in coordinates})
        yield kind, source or ('(anonymous)' if kind == 'volume' else '-'), target, extra
    for value in fields.get('Tmpfs', []):
        target, _, options = value.partition(':')
        yield 'tmpfs', '-', target, options
    for value in fields.get('Secret', []):
        name, _, spec = value.partition(',')
        options = mount_options(spec)
        if options.pop('type', 'mount') == 'mount':
            target = options.pop('target', None) or name
            target = target if target.startswith('/') else f'/run/secrets/{target}'
            yield 'secret', name, target, format_mount_options(options)


def show_compose_resources(args):
    compose = compose_path(args.app)
    with tempfile.TemporaryDirectory(prefix='appctl-inspect-') as tmp:
        _, rendered = compose_for_podlet(compose, args.env_file)
        generated = generate_quadlets(compose, tmp, rendered)
        services = {path.stem: path for path in generated.values()
                    if path.suffix == '.container' and path.is_file()}
        if not services:
            fail(f'No container services generated from {compose}')
        if args.service:
            if args.service not in services:
                fail(f'Unknown service {args.service} in {args.app}. Available: ' + ', '.join(sorted(services)))
            services = {args.service: services[args.service]}
        volumes = {
            path.name: one(parse(path).get('Volume', {}), 'VolumeName', 'systemd-' + path.stem)
            for path in generated.values() if path.suffix == '.volume' and path.is_file()
        }
        ports = []
        mounts = []
        for service, path in sorted(services.items()):
            fields = parse(path).get('Container')
            if fields is None:
                fail(f'Missing [Container] in {path.name}')
            service_ports = [(service, 'published', display_port_mapping(value))
                             for value in fields.get('PublishPort', [])]
            service_ports.extend((service, 'exposed', value) for value in fields.get('ExposeHostPort', []))
            if 'host' in fields.get('Network', []):
                service_ports.append((service, 'host network', 'Uses host network'))
            ports.extend(service_ports or [(service, 'none', '-')])
            service_mounts = []
            for kind, source, target, options in container_mounts(fields):
                if kind == 'volume' and source in volumes:
                    source = f'{source} ({volumes[source]})'
                service_mounts.append((service, kind, source, target or '-', options or '-'))
            mounts.extend(service_mounts or [(service, 'none', '-', '-', '-')])

    _, project_times, service_times = deployment_times(ROOT / args.app)
    OUT.header('inspect', args.app, args.service)
    show_deployment_times(args.app, project_times, service_times, sorted(path.name for path in services.values()))
    OUT.phase('Ports')
    OUT.table(('SERVICE', 'KIND', 'PORT / MAPPING'), ports)
    OUT.phase('Mounts')
    OUT.table(('SERVICE', 'KIND', 'SOURCE', 'CONTAINER PATH', 'OPTIONS'), mounts)
    return 0


def check_running_service_network(filename, meta, container, manifest):
    binding = manifest.get('appnet_units', {}).get(filename)
    resource = meta['resource']
    if binding:
        check_appnet_ip(binding['service'], 'container', resource, require_container_id(container, resource),
                        binding['bridge'], ipv4=manifest.get('appnet_ipv4', {}).get(filename))
        return
    definition = parse(QUAD / filename)
    pod = installed_pod(definition)
    managed = manifest.get('managed_pod', {})
    saved = manifest.get('network', {})
    expected_pod = managed.get('name') or saved.get('pod')
    if expected_pod and expected_pod != pod:
        fail(f'Installed Pod selection for {resource} differs from project Pod {expected_pod}')
    if not pod:
        return
    if managed.get('name') == pod:
        binding = {'service': pod, 'bridge': managed['bridge'], 'ipv4': managed['ipv4']}
    elif saved.get('pod') == pod and saved.get('service'):
        binding = saved
    else:
        binding = installed_pod_registration(definition, pod)
    if binding:
        actual = inspect_pod(pod)
        if managed.get('name') == pod and actual['Id'] != managed['id']:
            fail(f'Managed Pod {pod} has a different Pod ID')
        check_appnet_pod(actual, binding['service'], binding['bridge'], ipv4=binding.get('ipv4'),
                         member=(resource, require_container_id(container, resource)))


def control(args, project, event):
    action = args.command
    runtime = {}
    selected = selected_units(args, project, runtime)
    manifest = load_manifest(project / 'manifest.json') if action == 'start' else {}
    OUT.phase('Resolve managed services')
    targets = []
    failed_checks = []
    for f,m in selected.items():
        info,obj = runtime[f]
        running = bool(obj and obj.get('State',{}).get('Running'))
        if action == 'start' and info.get('ActiveState')=='active' and running:
            try:
                check_running_service_network(f, m, obj, manifest)
            except (DeployError, OSError, ValueError) as error:
                OUT.error(error)
                failed_checks.append(f'{m["unit"]}: {error}')
                continue
            event('skip',unit=m['unit'],reason='already running')
        elif action == 'stop' and info.get('ActiveState')=='inactive' and not running:
            event('skip',unit=m['unit'],reason='already stopped')
        else:
            targets.append(m)
    if failed_checks:
        fail('Running service network check failed: ' + ', '.join(failed_checks))
    if not targets: return 'noop'
    OUT.phase('Apply & verify')
    for m in targets: event(action+'_begin',unit=m['unit'])
    # Submit the selected units in one systemd transaction; honor dependencies.
    system(action,*(m['unit'] for m in targets),capture=False)
    # Verify all selected units, including ones initially skipped (dependencies).
    for m in selected.values():
        info,obj = runtime_status(m)
        running = bool(obj and obj.get('State',{}).get('Running'))
        if action == 'stop':
            if info.get('ActiveState') not in ('inactive','failed') or running:
                fail(f'Service did not stop: {m["unit"]}')
        elif info.get('ActiveState')!='active' or not running:
            fail(f'Service not active or container not running: {m["unit"]}')
        if m in targets:
            event({'start':'started','stop':'stopped','restart':'restarted'}[action],unit=m['unit'])
    # Operational actions do not claim a new successful Compose deployment.
    return 'success'


def removal_retry(app, plan):
    request = plan['request']
    command = ['appctl', 'remove', app]
    if request['service']:
        command.append(request['service'])
    command.extend(f'--{flag}' for flag in ('volumes', 'networks', 'pod') if request.get(flag))
    return 'Previous removal incomplete. Retry with ' + shlex.join(command)


def removal_unit(filename, meta):
    path = QUAD / filename
    if path.name != filename or path.suffix != f'.{meta["kind"]}':
        fail(f'Invalid managed filename: {filename}')
    literal(path.stem, 'Quadlet name')
    literal(meta['unit'], 'unit name')
    if path.is_symlink() or (path.exists() and (not path.is_file() or metadata(path) != meta)):
        fail(f'Managed Quadlet identity differs: {path}')
    info = unit_info(meta['unit'])
    if info['LoadState'] != 'not-found' and not same_path(info.get('SourcePath'), path):
        fail(f'Systemd unit conflict: {meta["unit"]}')
    return info


def service_resource_refs(filename, files):
    fields = parse(QUAD / filename)['Container']
    mounts = {('volume', name) for name in volume_mounts(fields)}
    networks = list(fields.get('Network', []))
    # Network can also be set in a local Quadlet drop-in.
    for directory in dropin_dirs(QUAD, filename):
        for dropin in directory.glob('*.conf'):
            networks.extend(parse(dropin).get('Container', {}).get('Network', []))
    mounts.update(('network', spec.strip('"').split(':', 1)[0]) for spec in networks)
    refs = set()
    for kind, name in mounts:
        meta = files.get(name)
        refs.add((kind, meta['resource'] if meta and meta['kind'] == kind else name))
    return refs


def removal_resources(args, manifest, selected, kept, resource_files, event):
    kinds = {kind for kind, enabled in (('volume', args.volumes), ('network', args.networks)) if enabled}
    candidates = set(resource_files) | {('volume', name) for name in manifest['named_volumes']}
    candidates = {key for key in candidates if key[0] in kinds}
    if not args.service or not candidates:
        return candidates

    filename = next(iter(selected))
    if not (QUAD / filename).is_file():
        fail(f'Cannot determine resources for {filename}. Its installed Quadlet is missing.')
    candidates &= service_resource_refs(filename, manifest['files'])
    for name, info in kept.items():
        if not candidates:
            break
        if not (QUAD / name).is_file():
            fail(f'Cannot verify shared resources. Installed Quadlet {name} is missing.')
        refs = service_resource_refs(name, manifest['files'])
        dependencies = {unit for key in ('Requires', 'Requisite', 'BindsTo', 'PartOf')
                        for unit in info.get(key, '').split()}
        refs.update(key for key, resource_file in resource_files.items()
                    if manifest['files'][resource_file]['unit'] in dependencies)
        for kind, resource in sorted(candidates & refs):
            event('resource_kept', kind=kind, resource=resource, reason=f'used by {Path(name).stem}')
        candidates -= refs
    return candidates


def check_removal_ownership(app, targets, resources):
    names = {('file', name) for name in targets}
    names.update(('unit', meta['unit']) for meta in targets.values())
    names.update((meta['kind'], meta['resource']) for meta in targets.values())
    names.update(resources)
    for other, manifest in project_manifests(app):
        for name, meta in manifest['files'].items():
            if names.intersection((('file', name), ('unit', meta['unit']), (meta['kind'], meta['resource']))):
                fail(f'Removal conflicts with resources owned by project {other}')
        if any(('volume', name) in names for name in manifest['named_volumes']):
            fail(f'Removal conflicts with a volume owned by project {other}')


def remove_deployment(args, project, event):
    mp = project / 'manifest.json'
    if not mp.is_file():
        fail(f'Project not managed: {args.app}. Run appctl deploy first.')
    manifest = load_manifest(mp)
    files = manifest['files']
    services = container_services(manifest)
    resource_files = {(meta['kind'], meta['resource']): name for name, meta in files.items()
                      if meta['kind'] in ('network', 'volume')}
    request = {key: getattr(args, key) for key in ('service', 'volumes', 'networks')}
    remove_pod = getattr(args, 'remove_pod', False)
    managed = manifest.get('managed_pod') if remove_pod else None
    if remove_pod:
        if args.service or not managed:
            fail('Removing a Pod requires a whole project with an appctl-created Pod')
        request['pod'] = True
    pending = manifest.get('remove_pending')
    if pending:
        if pending['request'] != request:
            fail(removal_retry(args.app, pending))
        selected = {filename: services[filename] for filename in pending['services']}
    elif args.service:
        _, selected = managed_services(args, project)
    else:
        selected = services

    resume_dnat(manifest, mp)
    # Removing a unit can propagate a stop to dependent services.
    kept = {name: unit_info(meta['unit']) for name, meta in services.items() if name not in selected}
    removed_units = {meta['unit'] for meta in selected.values()}
    for filename, info in kept.items():
        dependencies = {unit for key in ('Requires', 'Requisite', 'BindsTo', 'PartOf')
                        for unit in info.get(key, '').split()}
        blocked = dependencies & removed_units
        if blocked:
            fail(f'{Path(filename).stem} depends on ' + ', '.join(sorted(blocked)))

    if pending:
        resources = {tuple(key) for key in pending['resources']}
    else:
        resources = removal_resources(args, manifest, selected, kept, resource_files, event)
    if not selected and not resources and not managed:
        return 'noop'
    removed_ports = {key: forward for key, forward in manifest.get('appnet_ports', {}).items()
                     if forward['file'] in selected}
    withdrawals, _ = (plan_dnat({'appnet_ports': removed_ports}, {}, appnet_dnat())
                      if removed_ports else ([], []))
    targets = {**selected, **{resource_files[key]: files[resource_files[key]]
                              for key in resources if key in resource_files}}
    check_removal_ownership(args.app, targets, resources)
    owned_dropins = owned_project_dropins(manifest)
    removed_dropins = {path for path in owned_dropins if path.parent.stem in selected}
    appnet_units = manifest.get('appnet_units', {})
    removed_appnet = {appnet_dropin(meta['unit']) for filename, meta in selected.items() if filename in appnet_units}
    for path in removed_dropins | removed_appnet:
        installed_dropin(path)
    for filename, meta in targets.items():
        removal_unit(filename, meta)
    owners = {}
    for meta in selected.values():
        owners.setdefault(meta['resource'], set()).add(meta['unit'])
    owned_members = set()
    for name, units in owners.items():
        container = assert_container_owner(name, units)
        if managed and container:
            owned_members.add(require_container_id(container, name))
    if managed:
        for other, state in project_manifests(args.app):
            referenced = {state.get(key, {}).get('pod') for key in ('network', 'network_pending')}
            if managed['name'] in referenced or managed['name'] in installed_project_pods(container_services(state)):
                fail(f'Pod {managed["name"]} is still used by project {other}')
        pod_unit = project_pod_unit(args.app)
        installed_dropin(pod_unit)
        managed_pod_unit_info(pod_unit)
        check_project_pod_removal(args.app, managed, owned_members)
    for kind, resource in resources:
        literal(resource, f'{kind} name')

    manifest['remove_pending'] = {'request': request, 'services': sorted(selected), 'resources': sorted(resources)}
    save(mp, manifest)

    for filename, meta in selected.items():
        event('remove_begin', unit=meta['unit'])
        if removal_unit(filename, meta)['LoadState'] != 'not-found':
            system('stop', meta['unit'], capture=False)
    apply_dnat(manifest, mp, {}, (withdrawals, []))
    for name, units in owners.items():
        container = assert_container_owner(name, units)
        if container:
            run('podman', 'container', 'rm', '--', require_container_id(container, name), capture=False)
    if managed:
        if managed_pod_unit_info(pod_unit)['LoadState'] != 'not-found':
            system('stop', pod_unit.name, capture=False)
        if check_project_pod_removal(args.app, managed, set()):
            name = managed['name']
            result = appnet_reply(run(*SUDO_APPNET, 'pod', 'remove', name, capture=False), f'Appnet pod remove {name}')
            if result.get('service') != name or result.get('registration_absent') is not True:
                fail(f'Appnet did not confirm removal of Pod {name}')
        pod_unit.unlink(missing_ok=True)
        removed_units.add(pod_unit.name)
    for filename in selected:
        (QUAD / filename).unlink(missing_ok=True)
    for path in sorted(removed_dropins | removed_appnet):
        path.unlink(missing_ok=True)
        event('dropin_removed', file=str(path.relative_to(QUAD if path in removed_dropins else CONFIG)))
    if selected or managed:
        reload_units()
        for unit in removed_units:
            if unit_info(unit)['LoadState'] != 'not-found':
                fail(f'Removed unit still loaded: {unit}')

    # Podman rm accepts partial names for some resource types. Only pass names
    # that exist exactly, and let Podman protect resources attached to containers.
    present = {kind: set(run('podman', kind, 'ls', '--format', '{{.Name}}').stdout.splitlines())
               for kind in sorted({kind for kind, _ in resources})}
    removed_resources = set()
    removed_files = dict(selected)
    for kind, resource in sorted(resources):
        if resource in present[kind]:
            result = run('podman', kind, 'rm', '--', resource, ok=(0, 1, 2))
            if result.returncode == 2:
                event('resource_kept', kind=kind, resource=resource, reason='in use by Podman')
                continue
        filename = resource_files.get((kind, resource))
        if filename:
            meta = files[filename]
            if removal_unit(filename, meta)['LoadState'] != 'not-found':
                system('stop', meta['unit'], capture=False)
            (QUAD / filename).unlink(missing_ok=True)
            removed_files[filename] = meta
        removed_resources.add((kind, resource))
    if removed_files.keys() != selected.keys():
        reload_units()
        for filename in removed_files.keys() - selected.keys():
            unit = removed_files[filename]['unit']
            if unit_info(unit)['LoadState'] != 'not-found':
                fail(f'Removed unit still loaded: {unit}')

    state_path = project / 'state.json'
    state = load(state_path, {})
    if selected:
        save(state_path, {filename: data for filename, data in state.items() if filename not in selected})
    for filename in removed_files:
        files.pop(filename)
        appnet_units.pop(filename, None)
        manifest.get('appnet_ipv4', {}).pop(filename, None)
    manifest['dropins'] = sorted(str(path.relative_to(QUAD)) for path in owned_dropins - removed_dropins)
    manifest['named_volumes'] = [name for name in manifest['named_volumes']
                                 if ('volume', name) not in removed_resources]
    manifest.pop('remove_pending')
    if managed:
        manifest.pop('managed_pod')
        event('pod_removed', unit=pod_unit.name, pod=managed['name'])
    if not kept:
        manifest['reload_pending'] = False
        manifest.pop('network', None)
        manifest.pop('network_pending', None)
    save(mp, manifest)
    for meta in selected.values():
        event('removed', unit=meta['unit'])
    for kind, resource in sorted(removed_resources):
        event('resource_removed', kind=kind, resource=resource)
    return 'success' if selected or removed_resources or managed else 'noop'


def parse_args(argv=None):
    argv = list(sys.argv[1:] if argv is None else argv)
    parser = argparse.ArgumentParser(
        prog='appctl', description='Compose / Podlet / Quadlet application management',
        epilog=('Environment: APPCTL_USER (default: current non-root account), '
                f'APPCTL_BASE_DIR (default: {DEFAULT_BASE_DIR}), '
                f'APPCTL_PODMAN_VERSION (default: {DEFAULT_PODMAN_VERSION}).'))
    parser.add_argument('--version',action='version',version='appctl '+VERSION)
    def output_flags(p, default):
        p.add_argument('--verbose','-v',action='store_true',default=default,help='Show child commands and detailed operation output')
        p.add_argument('--no-color',action='store_true',default=default,help='Disable ANSI colors')
    output_flags(parser, False)
    env_help = 'Compose substitution file (default: compose.env next to the Compose file)'
    parser.add_argument('--env-file', type=Path, metavar='FILE', help=env_help)
    subs=parser.add_subparsers(dest='command',required=True)
    p=subs.add_parser('deploy',help='Incrementally deploy a project from compose.yml or compose.yaml')
    p.add_argument('app',help=f'Project directory under APPCTL_BASE_DIR (default: {DEFAULT_BASE_DIR})')
    p.add_argument('--pull',action='store_true',help='Check registry even for cached images')
    p.add_argument('--force',action='store_true',help='Restart all desired services')
    pod_options = p.add_mutually_exclusive_group()
    pod_options.add_argument('--pod', metavar='NAME', help='Join an existing Podman pod (overrides x-appctl-pod)')
    pod_options.add_argument('--managed-pod', metavar='NAME', help='Join an existing pod or create a project-owned Appnet pod if absent')
    pod_options.add_argument('--default-network', action='store_true', help='Use the Compose/Podman network instead of the saved external pod or bridge')
    p.add_argument('--bridge', metavar='NAME', help='Use a registered Appnet bridge or verify the selected pod bridge')
    p.add_argument('--ipv4', metavar='ADDRESS', type=ipaddress.IPv4Address, help='Request a specific managed Pod IPv4 (default: Appnet allocates one)')
    p.add_argument('--env-file', type=Path, metavar='FILE', default=argparse.SUPPRESS, help=env_help)
    p = subs.add_parser('list', aliases=['ps'], help='List deployed services and their runtime states')
    p.set_defaults(command='list')
    p.add_argument('app', nargs='?', help='Project name (default: all deployed projects)')
    p.add_argument('service', nargs='?', help='Compose service name (default: all deployed services in the project)')
    for action, helptext in [
        ('start', 'Start deployed services'),
        ('stop', 'Temporarily stop deployed services'),
        ('restart', 'Restart deployed services'),
        ('remove', 'Remove deployed services and optionally their resources'),
        ('status', 'Show runtime or network state for deployed services'),
        ('stats', 'Show resource usage or processes for deployed containers'),
        ('inspect', 'Show ports and mounts declared in the Compose file'),
        ('logs', 'Show logs from deployed containers'),
    ]:
        p=subs.add_parser(action,help=helptext)
        p.add_argument('app',help=f'Project directory under APPCTL_BASE_DIR (default: {DEFAULT_BASE_DIR})')
        scope = 'all services in the Compose file' if action == 'inspect' else 'all owned container services'
        p.add_argument('service', nargs='?', help=f'Compose service name (default: {scope})')
        if action == 'status':
            view = p.add_mutually_exclusive_group()
            view.add_argument('--view', choices=('runtime', 'network'), default='runtime')
            view.add_argument('--network', action='store_const', dest='view', const='network', help='Show the network view')
        if action == 'inspect':
            p.add_argument('--env-file', type=Path, metavar='FILE', default=argparse.SUPPRESS, help=env_help)
        if action == 'remove':
            p.add_argument('--volumes', action='store_true', help='Delete unused managed named volumes and their data')
            p.add_argument('--networks', action='store_true', help='Delete unused managed Podman networks')
            p.add_argument('--pod', action='store_true', dest='remove_pod', help='Also remove the project-created Pod and Appnet registration')
        if action == 'stats':
            p.add_argument('--no-stream', action='store_true', help='Show one resource usage sample')
            mode = p.add_mutually_exclusive_group()
            mode.add_argument('-i', '--interval', type=int, metavar='SECONDS',
                              help='Seconds between resource usage samples (Podman defaults to 5)')
            mode.add_argument('--processes', action='store_true', help='List individual processes in a snapshot')
        if action == 'logs':
            p.add_argument('-n', '--lines', type=int, default=100, help='Number of recent entries (default: 100)')
            p.add_argument('-f', '--follow', action='store_true', help='Follow new entries')
            p.add_argument('--since', metavar='TIME', help='Show entries since this time in the selected source format')
            p.add_argument('--source', choices=('journald', 'podman'), default='journald',
                           help='Read the journal or use Podman to read the configured driver (default: journald)')
    p=subs.add_parser('history',help='List retained deployment and operation history')
    p.add_argument('app')
    p.add_argument('--limit',type=int,default=20,help='Maximum entries to list (default: 20)')
    p = subs.add_parser('appnet-status', help='Show Appnet status JSON through sudo')
    p.add_argument('service', nargs='?', help='Appnet registration name')
    p.add_argument('--project', help='Filter Appnet service registrations by project')
    subs.add_parser('gc',help='Prune expired/excess history across all projects')
    for sub in dict.fromkeys(subs.choices.values()): output_flags(sub,argparse.SUPPRESS)
    args=parser.parse_args(argv)
    if args.env_file is not None and args.command not in ('deploy', 'inspect'):
        parser.error('--env-file is supported by deploy and inspect')
    if getattr(args,'limit',1)<1: parser.error('--limit must be positive')
    if args.command == 'logs' and args.lines < 0:
        parser.error('--lines must be non-negative')
    if args.command == 'stats' and args.interval is not None and args.interval < 1:
        parser.error('--interval must be positive')
    if args.command == 'appnet-status' and args.service and args.project:
        parser.error('Select one Appnet service or --project')
    if args.command == 'deploy' and args.ipv4 is not None:
        if args.managed_pod is None:
            parser.error('--ipv4 requires --managed-pod')
        args.ipv4 = str(args.ipv4)
    if args.command == 'deploy' and args.default_network and args.bridge:
        parser.error('--default-network and --bridge are mutually exclusive')
    if args.command == 'remove' and args.remove_pod and args.service:
        parser.error('--pod requires removing the whole project')
    for field in ('app', 'service', 'project', 'pod', 'managed_pod', 'bridge'):
        val=getattr(args,field,None)
        if val is not None and not NAME.fullmatch(val): parser.error(f'Invalid {field} name')
    return args


def main(argv=None):
    argv = list(sys.argv[1:] if argv is None else argv)
    if argv and argv[0] in ('_appnet-start', '_appnet-detach', '_appnet-pod-ready', '_appnet-pod-member',
                           '_appnet-project-pod'):
        if os.getuid() == 0 or os.geteuid() == 0:
            fail('Appnet unit hooks must run as the rootless Podman account')
        return appnet_unit_hook(argv)
    args=parse_args(argv)
    OUT.verbose=args.verbose
    if args.no_color: OUT.color=False
    deploy_user = configure()
    if args.command == 'appnet-status':
        filters = ('--project', args.project) if args.project else ((args.service,) if args.service else ())
        result = subprocess.run((*SUDO_APPNET, 'status', *filters))
        return result.returncode if result.returncode >= 0 else 128 - result.returncode
    if OUT.verbose:
        OUT.line('INFO', f'User: {deploy_user} | Base: {BASE} | Podman target: {PODMAN_VERSION}')
    required = ['podman', 'systemctl'] if args.command in ('deploy', 'start', 'stop', 'restart', 'remove', 'status', 'list') else []
    if args.command in ('deploy', 'inspect'):
        required.append('podlet')
    if args.command == 'logs':
        required.append('podman' if args.source == 'podman' else 'journalctl')
    if args.command == 'stats':
        required.append('podman')
    for cmd in required:
        if not shutil.which(cmd): fail(f'Required command not found: {cmd}')
    if args.command == 'inspect':
        return show_compose_resources(args)
    if args.command == 'logs':
        return show_logs(args, ROOT / args.app)
    if args.command == 'stats':
        return show_stats(args, ROOT / args.app)
    if args.command == 'list':
        return show_service_list(args)
    os.umask(0o077); ROOT.mkdir(parents=True,exist_ok=True)
    os.environ.setdefault('REGISTRY_AUTH_FILE',str(HOME/'.config/containers/auth.json'))
    if args.command not in ('status','history'):
        OUT.header(args.command,getattr(args,'app',None),getattr(args,'service',None))
    started=time.monotonic()
    with (ROOT/'deploy.lock').open('a') as lock:
        try: fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        except BlockingIOError:
            OUT.line('INFO','Waiting for another appctl operation to finish')
            fcntl.flock(lock,fcntl.LOCK_EX)
        if args.command=='gc':
            count=gc(); OUT.line('GC',f'{count} expired/excess history or temporary file(s) removed')
            OUT.summary('success' if count else 'noop',time.monotonic()-started,[]); return 0
        project=ROOT/args.app
        if args.command=='history':
            OUT.header('history',args.app)
            _, project_times, service_times = deployment_times(project)
            show_deployment_times(args.app, project_times, service_times, sorted(service_times))
            OUT.phase('Operation history')
            rows=[]
            for p in sorted((project/'history').glob('*.json'),reverse=True)[:args.limit]:
                h=load(p,{})
                rows.append((h.get('started_at','-'),h.get('command','-'),h.get('service') or '*',h.get('result','-'),f'{h["elapsed_seconds"]:.2f}s' if 'elapsed_seconds' in h else '-',p.stem))
            if rows:
                OUT.table(('STARTED (UTC)','COMMAND','SERVICE','RESULT','TIME','RECORD'),rows,{'success':'32','failed':'31','noop':'2','running':'33'})
                OUT.line('INFO',f'{len(rows)} record(s); details: {project / "history"}')
            else: OUT.line('INFO','No retained history')
            return 0
        if args.command=='status': return show_status(args,project)
        gc()
        if args.command=='deploy': QUAD.mkdir(parents=True,exist_ok=True)
        project.mkdir(parents=True,exist_ok=True)
        hist=project/'history'/(dt.datetime.now(dt.timezone.utc).strftime('%Y%m%dT%H%M%S%fZ')+'-'+uuid.uuid4().hex[:8]+'.json')
        option_names = ('volumes', 'networks') if args.command == 'remove' else ('pull', 'force')
        record={'version':VERSION,'app':args.app,'command':args.command,'service':getattr(args,'service',None),
                'started_at':now(),'result':'running',
                'options':{k:getattr(args,k,False) for k in option_names},'events':[]}
        save(hist,record)
        def event(action,**fields):
            record['events'].append({'at':now(),'action':action,**fields}); save(hist,record)
            unit=fields.get('unit',''); image=fields.get('image',''); reason=fields.get('reason')
            if action=='image_cached': OUT.line('CACHE',short_image(image))
            elif action=='image_pulled': OUT.line('OK','Image ready: '+short_image(image))
            elif action in ('plan_update','skip'):
                detail=reason
                if fields.get('paths'): detail=(detail or '')+' | '+', '.join(fields['paths'])
                OUT.line('PLAN' if action=='plan_update' else 'SKIP',unit,detail)
            elif action=='installed': OUT.line('INSTALL',fields['file'])
            elif action=='dropin_removed': OUT.line('REMOVE',fields['file'])
            elif action.endswith('_begin'): OUT.line(action.split('_')[0].upper(),unit)
            elif action in ('resource_kept', 'resource_removed'):
                label = 'KEEP' if action == 'resource_kept' else 'OK'
                OUT.line(label, f'{fields["kind"]} {fields["resource"]} {action.split("_")[1]}', reason)
            elif action in ('restarted','started','stopped','removed'):
                detail=short_image(image)+' @ '+fields['image_id'].removeprefix('sha256:')[:12] if image and fields.get('image_id') else None
                OUT.line('OK',f'{unit} {action}',detail)
            else: OUT.line('INFO',action+' '+unit)
        rc=0
        try:
            operation = {'deploy': deploy, 'remove': remove_deployment}.get(args.command, control)
            record['result'] = operation(args, project, event)
        except (Exception, KeyboardInterrupt) as e:
            record['result']='failed'; rc=130 if isinstance(e,KeyboardInterrupt) else 1
            record['error']=str(e) if isinstance(e,DeployError) else type(e).__name__
            OUT.error(e if not isinstance(e,KeyboardInterrupt) else 'Interrupted by operator')
            if record['events']:
                last=next((x['unit'] for x in reversed(record['events']) if x['action'] in ('restart_begin','start_begin','stop_begin','remove_begin') and 'unit' in x),None)
                if last: OUT.line('INFO',f'Inspect: journalctl --user -u {last} -n 80 --no-pager')
            if OUT.verbose and not isinstance(e,(DeployError,KeyboardInterrupt)):
                import traceback
                traceback.print_exc()
        finally:
            record['finished_at']=now(); record['elapsed_seconds']=round(time.monotonic()-started,3)
            save(hist,record)
            cleaned=gc()
            if cleaned: OUT.line('GC',f'{cleaned} expired/excess file(s) removed')
        OUT.summary(record['result'],record['elapsed_seconds'],record['events'])
        if rc or OUT.verbose: OUT.line('INFO',f'History: {hist}')
        return rc

if __name__=='__main__':
    try: sys.exit(main())
    except KeyboardInterrupt:
        OUT.error('Interrupted by operator'); sys.exit(130)
    except (DeployError,OSError,ValueError) as e:
        OUT.error(e); sys.exit(1)
