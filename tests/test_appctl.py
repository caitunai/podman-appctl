import json
import os
import signal
import socket
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from datetime import datetime, timezone
from io import StringIO
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import appctl


def quadlet(container='', unit=''):
    dependencies = '[Unit]\n' + unit if unit else ''
    return dependencies + '[Container]\nImage=docker.io/library/nginx:test\nPull=never\n' + container


class AccountTests(unittest.TestCase):
    def test_configure_uses_invoking_uid_and_honors_optional_account_check(self):
        with patch.object(appctl.os, 'getuid', return_value=1001), \
                patch.object(appctl.os, 'geteuid', return_value=1001), \
                patch.object(appctl.pwd, 'getpwuid', return_value=SimpleNamespace(pw_name='deploy')) as lookup, \
                patch.dict(os.environ, {'USER': 'www', 'LOGNAME': 'www'}, clear=True), \
                patch.multiple(appctl, BASE=appctl.BASE, PODMAN_VERSION=appctl.PODMAN_VERSION):
            self.assertEqual(appctl.configure(), 'deploy')
            lookup.assert_called_once_with(1001)
            self.assertEqual(appctl.BASE, Path('/var/www'))
            os.environ.update(APPCTL_USER='deploy', APPCTL_BASE_DIR='/srv/apps')
            self.assertEqual(appctl.configure(), 'deploy')
            self.assertEqual(appctl.BASE, Path('/srv/apps'))
            os.environ['APPCTL_USER'] = 'www'
            with self.assertRaisesRegex(appctl.DeployError, 'current user is deploy'):
                appctl.configure()

    def test_explicit_user_cannot_enable_rootful_execution(self):
        for uid, euid in ((0, 0), (1001, 0), (0, 1001)):
            with self.subTest(uid=uid, euid=euid), patch.object(appctl.os, 'getuid', return_value=uid), \
                    patch.object(appctl.os, 'geteuid', return_value=euid), patch.dict(os.environ, APPCTL_USER='root'), \
                    self.assertRaisesRegex(appctl.DeployError, 'non-root'):
                appctl.configure()


class DeployTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.base = Path(temporary.name)
        self.config = self.base / 'config'
        self.quad = self.config / 'containers/systemd'
        self.state = self.base / 'state'
        self.apps = self.base / 'apps'
        for directory in (self.quad, self.state, self.apps):
            directory.mkdir(parents=True)
        self.desired = {}
        self.loaded = {}
        self.running = {}
        self.native_active = set()
        self.started_at = {}
        self.invocations = {}
        self.jobs = set()
        self.volumes = set()
        self.networks = set()
        self.resources_in_use = set()
        self.fail_resource_removal = set()
        self.image_cached = True
        self.pulls = []
        self.calls = []
        self.preflight_sources = set()
        self.preflight_dropins = {}
        self.preflight_invalid = set()
        self.live_invalid = set()
        self.cannot_start = set()
        self.stops_on_start = {}
        stack = patch.multiple(
            appctl, BASE=self.apps, ROOT=self.state, CONFIG=self.config, QUAD=self.quad,
            ADMIN_QUAD=self.base / 'admin', run=self.run_command, system=self.system,
            inspect_container=self.inspect_container, exists=self.exists, unit_info=self.unit_info,
            generator_command=lambda: 'quadlet-generator', runtime_quadlet_dir=lambda: None,
        )
        stack.start()
        self.addCleanup(stack.stop)

    def run_command(self, *args, env=None, **kwargs):
        if args[0] == 'podlet':
            output = Path(args[args.index('--file') + 1])
            for name, content in self.desired.items():
                (output / name).write_text(content)
            return SimpleNamespace(stdout='', stderr='', returncode=0)
        if args == ('quadlet-generator', '--user', '--dryrun'):
            self.calls.append(('preflight',))
            staged = Path(env['QUADLET_UNIT_DIRS'].split(os.pathsep)[0])
            self.preflight_sources = {path.name for path in staged.iterdir()}
            self.preflight_dropins = {str(path.relative_to(staged)): path.read_text()
                                       for path in staged.glob('*.container.d/*.conf')}
            generated = []
            for path in staged.iterdir():
                if path.name not in self.desired or path.name in self.preflight_invalid:
                    continue
                unit = appctl.metadata(path)['unit']
                generated.append(f'---{unit}---\n[Unit]\nSourcePath={path}\n')
                fields = appctl.parse(path).get('Container', {})
                if fields.get('Network') == ['none']:
                    name = appctl.one(fields, 'ContainerName', 'systemd-%N')
                    generated.append(f'[Service]\nExecStart=/usr/bin/podman run --name {name} '
                                     '--cidfile=%t/%N.cid --replace --rm --network none '
                                     '--sdnotify=conmon -d localhost/web:1\n')
            code = int(bool(self.preflight_invalid))
            return SimpleNamespace(stdout='\n'.join(generated), stderr='bad generator input', returncode=code)
        if args[:4] == ('podman', 'image', 'inspect', '--format'):
            return SimpleNamespace(stdout='sha256:test-image\n')
        if args[:2] == ('podman', 'pull'):
            if '--policy' in args:
                raise appctl.CommandError(args, 125, '', 'Error: unknown flag: --policy')
            self.pulls.append(args)
            self.image_cached = True
            return SimpleNamespace(stdout='sha256:test-image\n')
        if args[:2] in (('podman', 'volume'), ('podman', 'network')):
            self.calls.append(args)
            kind = args[1]
            resources = self.volumes if kind == 'volume' else self.networks
            if args[2:] == ('ls', '--format', '{{.Name}}'):
                return SimpleNamespace(stdout='\n'.join(sorted(resources)))
            if len(args) == 5 and args[2:4] == ('rm', '--'):
                name = args[4]
                self.assertIn(name, resources)
                if (kind, name) in self.fail_resource_removal:
                    raise appctl.CommandError(args, 125, '', 'resource removal failed')
                if (kind, name) in self.resources_in_use:
                    return SimpleNamespace(returncode=2)
                resources.remove(name)
                return SimpleNamespace(returncode=0)
        self.fail(f'Unexpected command {args}')

    def exists(self, kind, name):
        if kind == 'volume':
            return name in self.volumes
        if kind == 'container':
            return name in self.running.values()
        return kind == 'image' and self.image_cached

    def inspect_container(self, name):
        for unit, container in self.running.items():
            if container == name:
                return {'Id': 'c' * 64, 'Image': 'sha256:test-image',
                        'State': {'Running': True, 'StartedAt': self.started_at.get(unit)},
                        'Config': {'Labels': {'PODMAN_SYSTEMD_UNIT': unit}}}
        return None

    def unit_info(self, unit):
        loaded = self.loaded.get(unit, {})
        return {**loaded, 'LoadState': 'loaded' if loaded else 'not-found',
                'ActiveState': 'active' if unit in self.running or unit in self.native_active else 'inactive',
                'SubState': 'running' if unit in self.running else 'dead',
                'NeedDaemonReload': 'no', 'InvocationID': self.invocations.get(unit, ''),
                'Job': '1' if unit in self.jobs else ''}

    def start(self, unit):
        if unit in self.cannot_start:
            appctl.fail(f'Start failed: {unit}')
        self.jobs.discard(unit)
        definition = self.loaded[unit]
        self.running[unit] = definition['Resource']
        self.invocations[unit] = str(int(self.invocations.get(unit, '0')) + 1)
        self.volumes.update(definition['Mounts'])
        for stopped in self.stops_on_start.get(unit, ()):
            self.running.pop(stopped, None)

    def system(self, action, *units, **kwargs):
        self.calls.append((action, *units))
        if action == 'daemon-reload':
            self.loaded = {}
            managed = self.desired.keys() | self.old_files
            for path in self.quad.iterdir():
                if path.name in managed and path.name not in self.live_invalid:
                    meta = appctl.metadata(path)
                    sections = appctl.parse(path)
                    dependencies = {key: ' '.join(values) for key, values in sections.get('Unit', {}).items()}
                    self.loaded[meta['unit']] = {
                        **dependencies, 'SourcePath': str(path), 'Resource': meta['resource'],
                        'DropInPaths': str(appctl.appnet_dropin(meta['unit']))
                        if appctl.appnet_dropin(meta['unit']).is_file() else '',
                        'Mounts': appctl.named_volumes(sections.get('Container', {})),
                    }
            for path in (self.config / 'systemd/user').glob('*.service'):
                self.loaded[path.name] = {'FragmentPath': str(path)}
            return
        for unit in units:
            if self.loaded.get(unit, {}).get('FragmentPath'):
                if action == 'stop':
                    self.native_active.discard(unit)
                else:
                    self.native_active.add(unit)
                continue
            if action == 'stop':
                self.running.pop(unit, None)
            elif action == 'restart':
                self.start(unit)
                for dependent in self.running.keys() - {unit}:
                    if unit in self.loaded[dependent].get('Requires', '').split():
                        self.jobs.add(dependent)
            elif action == 'start' and (unit not in self.running or unit in self.jobs):
                self.start(unit)

    def deploy(self, app='demo', force=False, pull=False, env_file=None, *, compose_filename='compose.yml', **options):
        appdir = self.apps / app
        appdir.mkdir(exist_ok=True)
        (appdir / compose_filename).touch()
        project = self.state / app
        project.mkdir(exist_ok=True)
        self.old_files = {name for previous in self.state.iterdir()
                          for name in self.manifest(previous.name).get('files', {})}
        with redirect_stdout(StringIO()):
            args = SimpleNamespace(app=app, force=force, pull=pull, env_file=env_file, **options)
            return appctl.deploy(args, project,
                                 lambda action, **fields: None)

    def manifest(self, app='demo'):
        return appctl.load(self.state / app / 'manifest.json', {})

    def remove(self, *args, expected=0):
        output = StringIO()
        with patch.object(appctl, 'OUT', appctl.Output()), patch.object(appctl, 'configure'), \
                patch.object(appctl.shutil, 'which', side_effect=lambda cmd: cmd if cmd != 'podlet' else None), \
                patch.object(appctl.os, 'umask'), patch.dict(os.environ), \
                redirect_stdout(output), redirect_stderr(output):
            result = appctl.main(['remove', 'demo', *args, '--no-color'])
        self.assertEqual(result, expected, output.getvalue())
        history = self.state / 'demo' / 'history'
        return output.getvalue(), appctl.load(max(history.glob('*.json')), {})

    def test_deploy_joins_existing_pod_from_compose_and_cli_overrides_it(self):
        self.desired = {'web.container': quadlet('PodmanArgs=--platform linux/amd64\n')}
        app = self.apps / 'demo'
        app.mkdir()
        (app / 'compose.yml').write_text("x-appctl-pod: 'backend' # Existing pod\nservices: {}\n")
        original_run = self.run_command

        def podman(*args, **kwargs):
            if args[0] == 'podlet':
                self.assertEqual(args[-1], '-')
                self.assertEqual(kwargs['input_text'], '\nservices: {}\n')
            if args[:4] == ('podman', 'pod', 'inspect', '--'):
                return SimpleNamespace(stdout=json.dumps([{'Id': 'a' * 64, 'Name': args[-1]}]))
            if args[:4] == ('podman', 'image', 'inspect', '--format'):
                return SimpleNamespace(stdout='sha256:test-image linux/amd64\n')
            return original_run(*args, **kwargs)

        with patch.object(appctl, 'run', side_effect=podman):
            self.assertEqual(self.deploy(), 'success')
            path = self.quad / 'web.container'
            self.assertIn('PodmanArgs=--platform linux/amd64 --pod=backend', path.read_text())
            self.assertEqual(self.deploy(pod='other'), 'success')
            self.assertIn('--pod=other', path.read_text())

    def test_managed_pod_option_joins_an_existing_pod_without_claiming_it(self):
        self.desired = {'web.container': quadlet()}
        pod = {'Name': 'backend', 'Id': 'a' * 64, 'State': 'Running'}
        with patch.object(appctl, 'exists', side_effect=lambda kind, name: (
                name == pod['Name'] if kind == 'pod' else self.exists(kind, name))), \
                patch.object(appctl, 'inspect_pod', return_value=pod):
            self.assertEqual(self.deploy(managed_pod='backend'), 'success')
            self.assertNotIn('managed_pod', self.manifest())
            self.assertEqual(self.manifest()['network'], {'pod': 'backend'})
            # Recover the selection from pre-upgrade Quadlets on the next deploy.
            legacy = self.manifest()
            del legacy['network']
            appctl.save(self.state / 'demo/manifest.json', legacy)
            self.assertEqual(self.deploy(), 'noop')
            self.assertEqual(self.manifest()['network'], {'pod': 'backend'})
            self.assertFalse(appctl.project_pod_unit('demo').exists())
            self.assertIn('--pod=backend', (self.quad / 'web.container').read_text())
            output = StringIO()
            with redirect_stdout(output):
                appctl.show_status(SimpleNamespace(app='demo', service=None, command='status'), self.state / 'demo')
            self.assertIn('existing | Running', output.getvalue())
            self.remove('--pod', expected=1)
            self.assertIn('web.service', self.running)
            self.assertEqual(self.deploy(default_network=True), 'success')
            self.assertNotIn('--pod=', (self.quad / 'web.container').read_text())

    def test_project_creates_managed_pod_once_starts_it_before_members_and_can_remove_it(self):
        self.check_managed_pod_deployment('10.201.55.30')

    def test_managed_pod_keeps_appnet_allocated_address(self):
        self.check_managed_pod_deployment(None)

    def test_managed_pod_recovers_allocated_address_after_incomplete_create_reply(self):
        self.check_managed_pod_deployment(None, incomplete_reply=True)

    def check_managed_pod_deployment(self, requested, *, incomplete_reply=False):
        self.desired = {'web.container': quadlet()}
        identifier, infra_id = 'a' * 64, 'b' * 64
        address, bridge, name = '10.201.55.30', 'br-app', 'demo-pod'
        unit = appctl.project_pod_unit('demo')
        resolver = self.base / 'resolv.conf'
        resolver.write_text('nameserver 10.201.55.1\n')
        appnet = self.base / 'appnet'
        appnet.touch()
        created = False
        attachment_state = 'attached'
        address_args = ('--ipv4', requested) if requested else ()
        create_command = (*appctl.SUDO_APPNET, 'pod', 'create', name,
                          '--bridge', bridge, *address_args, '--project', 'demo')
        remove_command = (*appctl.SUDO_APPNET, 'pod', 'remove', name)

        def pod():
            self.assertTrue(created)
            return {'Name': name, 'Id': identifier, 'InfraContainerID': infra_id,
                    'State': 'Running', 'SharedNamespaces': ['net'],
                    'Containers': [{'id': infra_id}, *({'id': 'c' * 64} for _ in self.running)]}

        def status(*selector):
            self.assertEqual(selector, ('--project', 'demo'))
            services = [{'service': name, 'owner_uid': os.getuid(), 'project': 'demo', 'bridge': bridge,
                         'expected_ipv4': address, 'workload': {'kind': 'pod', 'name': name},
                         'attachment': {'state': attachment_state}}] if created else []
            return {'services': services}

        def run(*args, **kwargs):
            nonlocal created
            if args == create_command:
                self.assertFalse(created)
                self.assertIsNone(self.manifest()['managed_pod']['id'])
                self.assertEqual(self.manifest()['managed_pod']['ipv4'], requested)
                self.calls.append(args)
                created = True
                return SimpleNamespace(stdout=json.dumps({
                    'version': 1, 'service': name, 'project': 'demo', 'owner_uid': os.getuid(),
                    'pod_name': name, 'pod_id': identifier, 'bridge': bridge,
                    'ipv4': None if incomplete_reply else address, 'attached': True,
                }))
            if args == remove_command:
                self.assertTrue(created)
                self.assertFalse(self.running)
                created = False
                self.calls.append(args)
                return SimpleNamespace(stdout=json.dumps({'version': 1, 'service': name, 'registration_absent': True}))
            return self.run_command(*args, **kwargs)

        with patch.object(appctl, 'exists', side_effect=lambda kind, resource: (
                created if kind == 'pod' else self.exists(kind, resource))), \
                patch.object(appctl, 'inspect_pod', side_effect=lambda _: pod()), \
                patch.object(appctl, 'APPNET', str(appnet)), \
                patch.object(appctl, 'appnet_status', side_effect=status), \
                patch.object(appctl, 'check_appnet_pod', side_effect=lambda *a, **kw: {
                    'members': [{'name': value, 'id': 'c' * 64} for value in self.running.values()]}), \
                patch.object(appctl, 'inspect_container', side_effect=lambda resource: (
                    {'HostConfig': {'NetworkMode': 'none'}, 'State': {'Running': unit.name in self.native_active}}
                    if resource == infra_id else self.inspect_container(resource))), \
                patch.object(appctl, 'resolver_file', return_value=str(resolver)), \
                patch.object(appctl, 'run', side_effect=run):
            options = {'ipv4': requested} if requested else {}
            if incomplete_reply:
                with self.assertRaisesRegex(appctl.DeployError, 'valid IPv4 address'):
                    self.deploy(managed_pod=name, bridge=bridge, **options)
                self.assertFalse(unit.exists())
                self.assertEqual(self.deploy(), 'success')
            else:
                self.assertEqual(self.deploy(managed_pod=name, bridge=bridge, **options), 'success')
            self.assertEqual(self.manifest()['managed_pod']['ipv4'], address)
            self.assertIn(f'ExecStart={appctl.APPCTL} _appnet-project-pod {name} {identifier} {bridge} {address}\n',
                          unit.read_text())
            fields = appctl.parse(self.quad / 'web.container')['Unit']
            self.assertEqual({key: fields[key] for key in ('Requires', 'After', 'PartOf')},
                             {key: [unit.name] for key in ('Requires', 'After', 'PartOf')})
            self.assertLess(self.calls.index(('preflight',)), self.calls.index(create_command))
            self.assertLess(self.calls.index(('start', unit.name)), self.calls.index(('start', 'web.service')))
            self.assertEqual(self.deploy(), 'noop')
            self.assertEqual(self.calls.count(create_command), 1)
            self.assertEqual(self.manifest()['managed_pod']['id'], identifier)
            attachment_state = 'link_down'
            self.calls.clear()
            with self.assertRaisesRegex(appctl.DeployError, 'link_down'):
                self.deploy()
            self.assertFalse(any(call[0] in ('start', 'stop', 'restart') for call in self.calls))
            self.assertIn('web.service', self.running)
            attachment_state = 'attached'
            self.remove('--pod')
            self.assertIn(remove_command, self.calls)
            self.assertNotIn('managed_pod', self.manifest())
            self.assertFalse(unit.exists())

    def test_appnet_pod_publishes_and_withdraws_only_appctl_ports(self):
        self.desired = {'web.container': quadlet('PublishPort=18080:80\n'),
                        'dns.container': quadlet('PublishPort=15353:53/udp\n')}
        pod = {'Id': 'a' * 64, 'Name': 'backend', 'InfraContainerID': 'b' * 64,
               'SharedNamespaces': ['net']}
        report = {'services': [{'owner_uid': os.getuid(), 'bridge': 'br-backend', 'service': 'shared-pod',
                                'expected_ipv4': '10.201.56.30',
                                'workload': {'kind': 'pod', 'name': 'backend', 'id': pod['Id'],
                                             'infra_id': pod['InfraContainerID']},
                                'attachment': {'state': 'attached'}}],
                  'dnat': [{'service': 'shared-pod', 'protocol': 'tcp', 'host_port': 18081,
                            'container_port': 81, 'state': 'installed'}]}
        resolver = self.base / 'resolv.br-backend.conf'
        resolver.write_text('nameserver 10.201.56.1\n')
        executable = self.base / 'appnet'
        executable.touch()
        batches, selectors = [], []
        lost_withdrawal_reply = False

        def run(*args, **kwargs):
            nonlocal lost_withdrawal_reply
            if args in ((*appctl.SUDO_APPNET, 'status'), (*appctl.SUDO_APPNET, 'status', 'shared-pod')):
                selectors.append(args[4:])
                return SimpleNamespace(stdout=json.dumps({
                    'version': 1, 'complete': False, 'bridges': [], 'services': report['services'],
                    'issues': [{'component': 'podman', 'resource': 'unrelated-service'}],
                }), stderr='unrelated service lookup failed', returncode=1)
            if args == (*appctl.SUDO_APPNET, 'dnat', 'list'):
                self.assertFalse(self.manifest().get('dnat_pending'), 'pending batch must be replayed before inventory')
                return SimpleNamespace(stdout=json.dumps({'version': 1, 'complete': True, 'items': report['dnat']}), returncode=0)
            if args == (*appctl.SUDO_APPNET, 'ip', 'shared-pod'):
                return SimpleNamespace(stdout=json.dumps({
                    'version': 1, 'service': 'shared-pod', 'kind': 'pod', 'name': 'backend',
                    'id': pod['Id'], 'bridge': 'br-backend', 'ipv4': '10.201.56.30',
                    'members': [{'name': name, 'id': 'c' * 64, 'ipv4': '10.201.56.30'}
                                for name in self.running.values()],
                }))
            if args[:5] == (*appctl.SUDO_APPNET, 'dnat', 'apply'):
                batches.append(args[5:])
                for flag, value in zip(args[5::2], args[6::2]):
                    service, protocol, port, target = value.split(':')
                    if flag == '--remove':
                        report['dnat'][:] = [row for row in report['dnat'] if row['host_port'] != int(port)]
                    else:
                        report['dnat'].append({'service': service, 'protocol': protocol, 'host_port': int(port),
                                               'container_port': int(target), 'state': 'installed'})
                if '--remove' in args and not lost_withdrawal_reply:
                    lost_withdrawal_reply = True
                    return SimpleNamespace(stdout='')
                return SimpleNamespace(stdout=json.dumps({'version': 1, 'added': args.count('--add'),
                                                          'updated': 0, 'removed': args.count('--remove')}))
            return self.run_command(*args, **kwargs)

        with patch.object(appctl, 'APPNET', str(executable)), \
                patch.object(appctl, 'inspect_pod', return_value=pod), \
                patch.object(appctl, 'inspect_container', side_effect=lambda name: (
                    {'HostConfig': {'NetworkMode': 'none'}} if name == pod['InfraContainerID']
                    else self.inspect_container(name))), \
                patch.object(appctl, 'resolver_file', return_value=str(resolver)), \
                patch.object(appctl, 'run', side_effect=run):
            self.assertEqual(self.deploy(pod='backend'), 'success')
            content = (self.quad / 'web.container').read_text()
            self.assertIn(f'Volume={resolver}:/etc/resolv.conf:ro', content)
            self.assertIn('_appnet-pod-ready backend shared-pod br-backend', content)
            self.assertIn('_appnet-pod-member backend shared-pod br-backend systemd-web web.service', content)
            self.assertNotIn('PublishPort=', content)
            self.assertEqual(self.deploy(), 'noop')
            self.assertEqual(selectors, [(), ('shared-pod',)])
            with patch.object(appctl, 'exists', side_effect=lambda kind, name: (
                    name == 'backend' if kind == 'pod' else self.exists(kind, name))):
                with self.assertRaisesRegex(appctl.DeployError, 'belongs to br-backend'):
                    self.deploy(managed_pod='backend', bridge='br-other')
                with self.assertRaisesRegex(appctl.DeployError, 'requested Appnet IPv4'):
                    self.deploy(managed_pod='backend', bridge='br-backend', ipv4='10.201.56.31')
                self.assertEqual(self.deploy(managed_pod='backend', bridge='br-backend', ipv4='10.201.56.30'), 'noop')
            self.assertEqual(self.manifest()['network'], {'pod': 'backend', 'service': 'shared-pod', 'bridge': 'br-backend'})
            args = SimpleNamespace(command='start', app='demo', service='web')
            with patch.object(appctl, 'check_appnet_pod') as check:
                self.assertEqual(appctl.control(args, self.state / 'demo', lambda *a, **kw: None), 'noop')
                check.assert_called_once_with(pod, 'shared-pod', 'br-backend', ipv4=None, member=('systemd-web', 'c' * 64))
            self.remove('web', expected=1)
            self.assertIn('tcp:18080', self.manifest()['appnet_ports'])
            self.remove('web')
        self.assertEqual(batches, [('--add', 'shared-pod:tcp:18080:80', '--add', 'shared-pod:udp:15353:53'),
                                   ('--remove', 'shared-pod:tcp:18080:80'),
                                   ('--remove', 'shared-pod:tcp:18080:80')])
        self.assertEqual({row['host_port'] for row in report['dnat']}, {18081, 15353})
        self.assertEqual(set(self.manifest()['appnet_ports']), {'udp:15353'})

    def test_appnet_bridge_installs_and_removes_the_systemd_lifecycle(self):
        self.desired = {'web.container': quadlet()}
        resolver = self.base / 'resolv.conf'
        resolver.write_text('nameserver 10.201.55.1\n')
        status = {'services': [{'service': 'demo-web', 'project': 'demo', 'owner_uid': os.getuid(),
                                'bridge': 'br-app', 'expected_ipv4': '10.20.0.30',
                                'workload': {'kind': 'container', 'name': 'systemd-web'},
                                'attachment': {'state': 'detached'}}],
                  'dnat': []}
        with patch.object(appctl, 'appnet_status', return_value=status) as read_status, \
                patch.object(appctl, 'resolver_file', return_value=str(resolver)):
            self.assertEqual(self.deploy(bridge='br-app'), 'success')
            read_status.assert_called_once_with('--project', 'demo')
            path = appctl.appnet_dropin('web.service')
            self.assertIn('_appnet-start demo-web systemd-web web.service', path.read_text())
            self.assertIn('_appnet-detach demo-web', path.read_text())
            self.assertIn('Network=none', (self.quad / 'web.container').read_text())
            status['services'][0]['attachment']['state'] = 'attached'
            with patch.object(appctl, 'check_appnet_ip') as check:
                self.assertEqual(self.deploy(), 'noop')
                check.assert_called_once_with('demo-web', 'container', 'systemd-web', 'c' * 64, 'br-app', ipv4='10.20.0.30')
                check.side_effect = appctl.DeployError('veth missing')
                self.calls.clear()
                with self.assertRaisesRegex(appctl.DeployError, 'web.service: veth missing'), redirect_stderr(StringIO()):
                    appctl.control(SimpleNamespace(command='start', app='demo', service=None),
                                   self.state / 'demo', lambda *a, **kw: None)
                self.assertFalse(self.calls)
            self.remove('web')
            self.assertFalse(path.exists())

    def test_missing_registration_reports_admin_attach_command(self):
        self.desired = {'web.container': quadlet('ContainerName=demo-web\n')}
        with patch.object(appctl, 'appnet_status', return_value={'services': []}), \
                self.assertRaises(appctl.DeployError) as failure:
            self.deploy(bridge='br-app')
        self.assertIn(f'sudo env -u SUDO_UID {appctl.APPNET} attach demo-web --project demo '
                      f'--owner-uid {os.getuid()} --container-name demo-web --bridge br-app', str(failure.exception))
        self.assertNotIn('--ipv4', str(failure.exception))
        self.assertFalse(self.running)

    def test_redeploy_replays_exact_dnat_batch_before_reading_inventory(self):
        self.desired = {'web.container': quadlet()}
        self.deploy()
        path = self.state / 'demo/manifest.json'
        manifest = self.manifest()
        old = {'service': 'shared', 'file': 'web.container', 'target': 80}
        new = {**old, 'target': 8080}
        key = 'tcp:18080'
        manifest['appnet_ports'] = {key: old}
        args = (*appctl.SUDO_APPNET, 'dnat', 'apply', '--remove', 'shared:tcp:18080:80',
                '--add', 'shared:tcp:18080:8080')
        forwards = [{'service': 'shared', 'protocol': 'tcp', 'host_port': 18080, 'container_port': 80, 'state': 'installed'}]
        changes = appctl.plan_dnat(manifest, {key: new}, forwards)
        with patch.object(appctl, 'appnet_dnat', return_value=forwards), \
                patch.object(appctl, 'run', return_value=SimpleNamespace(stdout='')) as apply, \
                self.assertRaisesRegex(appctl.DeployError, 'valid JSON'):
            appctl.apply_dnat(manifest, path, {key: new}, changes)
        apply.assert_called_once_with(*args, capture=False)
        self.assertEqual(self.manifest()['appnet_ports'], {key: old})
        self.assertIn('dnat_pending', self.manifest())

        def retry(*command, **kwargs):
            if command == args:
                return SimpleNamespace(stdout='{"version":1,"added":0,"updated":0,"removed":0}')
            return self.run_command(*command, **kwargs)

        def inventory():
            self.assertEqual(self.manifest()['appnet_ports'], {key: new})
            self.assertNotIn('dnat_pending', self.manifest())
            raise appctl.DeployError('inventory checked after replay')

        with patch.object(appctl, 'run', side_effect=retry), patch.object(appctl, 'appnet_dnat', side_effect=inventory), \
                self.assertRaisesRegex(appctl.DeployError, 'after replay'):
            self.deploy()

    def test_appnet_refuses_to_adopt_an_existing_manual_dnat(self):
        forward = {'file': 'web.container', 'service': 'shared-pod', 'target': 80}
        forwards = [{'service': 'shared-pod', 'protocol': 'tcp',
                     'host_port': 18080, 'container_port': 80, 'state': 'installed'}]
        with self.assertRaisesRegex(appctl.DeployError, 'belongs to another mapping'):
            appctl.plan_dnat({}, {'tcp:18080': forward}, forwards)

    def test_privileged_port_is_rejected_during_planning_but_can_be_withdrawn(self):
        port = {'service': 'web', 'file': 'web.container', 'target': 8080}
        ports = {'tcp:80': port}
        with self.assertRaisesRegex(appctl.DeployError, '1024'):
            appctl.plan_dnat({}, ports, [])
        actual = [{'service': 'web', 'protocol': 'tcp', 'host_port': 80, 'container_port': 8080,
                   'state': 'installed'}]
        self.assertEqual(appctl.plan_dnat({'appnet_ports': ports}, {}, actual), ([('tcp:80', True)], []))

    def test_rejected_dnat_allows_replan_but_uncertain_reply_preserves_journal(self):
        path = self.state / 'demo/manifest.json'
        port = {'service': 'web', 'file': 'web.container', 'target': 80}
        ports = {'tcp:18080': port}
        rejected = appctl.CommandError(('appnet',), 1, '{"version":1,"rejected":true}', 'port in use')
        manifest = {'files': {}, 'named_volumes': [], 'appnet_ports': {}}
        with patch.object(appctl, 'appnet_dnat', return_value=[]), patch.object(appctl, 'run', side_effect=rejected):
            with self.assertRaises(appctl.CommandError):
                appctl.apply_dnat(manifest, path, ports, ([], list(ports)))
            self.assertNotIn('dnat_pending', self.manifest())
            manifest['dnat_pending'] = {'ports': ports, 'add': ports, 'remove': {}}
            appctl.save(path, manifest)
            with patch.object(appctl, 'run', side_effect=appctl.CommandError(('appnet',), 1, '', 'interrupted')):
                with self.assertRaises(appctl.CommandError):
                    appctl.resume_dnat(manifest, path)
            self.assertIn('dnat_pending', self.manifest())
            live = [{'protocol': 'tcp', 'host_port': 18080, 'container_port': 80, 'service': 'web'}]
            with patch.object(appctl, 'appnet_dnat', return_value=live), self.assertRaisesRegex(appctl.DeployError, 'retained'):
                appctl.resume_dnat(manifest, path)
            self.assertIn('dnat_pending', self.manifest())
            self.assertFalse(appctl.resume_dnat(manifest, path))
            self.assertNotIn('dnat_pending', self.manifest())
            self.assertEqual(self.manifest()['appnet_ports'], {})

    def test_bridge_unit_attaches_after_init_and_before_start(self):
        name = 'systemd-web'
        unit = 'web.service'
        container_id = 'c' * 64
        command = ['/usr/bin/podman', 'run', '--name', name, '--cidfile=/run/user/1000/web.cid',
                   '--replace', '--rm', '--network', 'none', '--sdnotify=conmon', '-d',
                   'localhost/web:1', '--', '-d']
        attachment = {'version': 1, 'attached': True, 'service': 'demo-web', 'owner_uid': os.getuid(),
                      'container_name': name, 'container_id': container_id,
                      'bridge': 'br-app', 'ipv4': '10.201.55.30'}
        network = {'version': 1, 'service': 'demo-web', 'kind': 'container', 'name': name,
                   'id': container_id, 'bridge': 'br-app', 'ipv4': '10.201.55.30', 'members': []}
        with patch.dict(os.environ, {'PODMAN_SYSTEMD_UNIT': unit, 'NOTIFY_SOCKET': '@test'}), \
                patch.object(appctl.socket, 'socket') as notify, \
                patch.object(appctl, 'run', side_effect=[
                    SimpleNamespace(stdout=container_id), SimpleNamespace(),
                    SimpleNamespace(stdout=json.dumps(attachment)), SimpleNamespace(),
                    SimpleNamespace(stdout=json.dumps(network)), SimpleNamespace(stdout='7\n')]) as run:
            self.assertEqual(appctl.start_appnet_container('demo-web', name, unit, command, bridge='br-app'), 7)
        calls = [item.args for item in run.call_args_list]
        self.assertEqual(calls[0], ('/usr/bin/podman', 'create', '--name', name,
                                    '--cidfile=/run/user/1000/web.cid', '--network', 'none',
                                    '--sdnotify=ignore', 'localhost/web:1', '--', '-d'))
        self.assertEqual(calls[1:5], [
            ('/usr/bin/podman', 'init', '--', container_id),
            (*appctl.SUDO_APPNET, 'attach', 'demo-web', '--bridge', 'br-app'),
            ('/usr/bin/podman', 'start', '--', container_id),
            (*appctl.SUDO_APPNET, 'ip', 'demo-web')])
        notify.return_value.__enter__.return_value.sendto.assert_called_once_with(b'READY=1', '\0test')

    def test_project_pod_attach_verifies_bridge_before_start(self):
        name, bridge, address = 'backend', 'br-app', '10.20.0.3'
        pod_id, infra_id = 'a' * 64, 'b' * 64
        pod = {'Id': pod_id, 'InfraContainerID': infra_id, 'SharedNamespaces': ['net']}
        infra = {'Id': infra_id, 'HostConfig': {'NetworkMode': 'none'}, 'State': {'Status': 'initialized'}}
        with patch.object(appctl, 'inspect_pod', return_value=pod), \
                patch.object(appctl, 'inspect_container', return_value=infra), \
                patch.object(appctl, 'run', side_effect=appctl.DeployError('bridge mismatch')) as run, \
                self.assertRaisesRegex(appctl.DeployError, 'bridge mismatch'):
            appctl.start_project_pod(name, pod_id, bridge, address)
        run.assert_called_once_with(*appctl.SUDO_APPNET, 'attach', name, '--bridge', bridge, capture=False)

    def test_detach_hook_accepts_current_and_legacy_units(self):
        for flags in ([], ['--bridge', 'br-app']):
            with self.subTest(flags=flags), patch.object(appctl, 'run') as run:
                self.assertEqual(appctl.appnet_unit_hook(['_appnet-detach', 'web', *flags]), 0)
                run.assert_called_once_with(*appctl.SUDO_APPNET, 'detach', 'web', *flags, capture=False)

    def test_pod_unit_checks_registered_pod_and_exact_member(self):
        pod = {'Name': 'backend', 'Id': 'a' * 64, 'SharedNamespaces': ['net']}
        member = {'name': 'systemd-web', 'id': 'c' * 64, 'ipv4': '10.201.56.30'}
        reply = {'version': 1, 'service': 'shared-pod', 'kind': 'pod', 'name': 'backend',
                 'id': pod['Id'], 'bridge': 'br-backend', 'ipv4': member['ipv4'], 'members': []}
        args = ['backend', 'shared-pod', 'br-backend']
        with patch.object(appctl, 'inspect_pod', return_value=pod), \
                patch.object(appctl, 'assert_container_owner', return_value={'Id': member['id']}) as owner, \
                patch.object(appctl, 'run', side_effect=lambda *cmd: SimpleNamespace(stdout=json.dumps(reply))) as run:
            self.assertEqual(appctl.appnet_unit_hook(['_appnet-pod-ready', *args]), 0)
            run.assert_called_once_with(*appctl.SUDO_APPNET, 'ip', 'shared-pod')
            reply['members'] = [member]
            member_args = ['_appnet-pod-member', *args, member['name'], 'web.service']
            self.assertEqual(appctl.appnet_unit_hook(member_args), 0)
            owner.assert_called_once_with(member['name'], ('web.service',))
            run.assert_called_with(*appctl.SUDO_APPNET, 'ip', 'shared-pod', '--member', member['name'])
            reply['members'] = [{**member, 'id': 'd' * 64}]
            with self.assertRaisesRegex(appctl.DeployError, 'did not confirm'):
                appctl.appnet_unit_hook(member_args)

    def test_appnet_status_passes_through_partial_json_and_exit_status(self):
        output = StringIO()
        payload = '{"version":1,"complete":false}\n'

        def child(args):
            self.assertEqual(args, (*appctl.SUDO_APPNET, 'status', '--project', 'demo'))
            print(payload, end='')
            return SimpleNamespace(returncode=1)

        with patch.object(appctl, 'OUT', appctl.Output()), patch.object(appctl, 'configure'), \
                patch.object(appctl.subprocess, 'run', side_effect=child), redirect_stdout(output):
            self.assertEqual(appctl.main(['appnet-status', '--project', 'demo', '--verbose']), 1)
        self.assertEqual(output.getvalue(), payload)

    def test_remove_one_service_preserves_resources_and_compose_by_default(self):
        self.desired = {
            'api.container': quadlet('Volume=api-data:/data\nNetwork=app.network\n'),
            'web.container': quadlet(),
            'app.network': '[Network]\nNetworkName=app-net\n',
        }
        self.deploy()
        self.networks.add('app-net')
        self.calls.clear()

        report, record = self.remove('api')

        self.assertIn('api.service removed', report)
        self.assertEqual(record['result'], 'success')
        self.assertEqual(record['options'], {'volumes': False, 'networks': False})
        self.assertEqual(self.calls, [('stop', 'api.service'), ('daemon-reload',)])
        self.assertEqual(set(self.running), {'web.service'})
        self.assertFalse((self.quad / 'api.container').exists())
        self.assertTrue((self.quad / 'app.network').is_file())
        self.assertEqual(self.volumes, {'api-data'})
        self.assertEqual(self.networks, {'app-net'})
        self.assertEqual(self.manifest()['named_volumes'], ['api-data'])
        state = appctl.load(self.state / 'demo/state.json', {})
        self.assertEqual(set(state), {'web.container'})
        self.assertTrue((self.apps / 'demo/compose.yml').is_file())
        self.assertEqual(self.deploy(), 'success')
        self.assertIn('api.service', self.running)

    def test_remove_with_flags_preserves_resources_for_other_stopped_services(self):
        bind = self.base / 'config.json'
        bind.write_text('{}')
        self.desired = {
            'api.container': quadlet(
                f'Volume={bind}:/config:ro\nVolume=shared.volume:/shared\n'
                'Mount=type=volume,source=api-data,target=/data\n'
                'Network=shared.network:alias=api\nNetwork=api.network\n'
            ),
            'web.container': quadlet('Volume=shared-data:/shared\nNetwork=shared-net\n'),
            'shared.volume': '[Volume]\nVolumeName=shared-data\n',
            'shared.network': '[Network]\nNetworkName=shared-net\n',
            'api.network': '[Network]\nNetworkName=api-net\n',
        }
        self.deploy()
        self.system('stop', 'web.service')
        self.networks.update(('api-net', 'shared-net'))
        self.calls.clear()

        report, record = self.remove('api', '--volumes', '--networks')

        self.assertEqual(record['options'], {'volumes': True, 'networks': True})
        self.assertIn('used by web', report)
        self.assertEqual(self.volumes, {'shared-data'})
        self.assertEqual(self.networks, {'shared-net'})
        self.assertFalse((self.quad / 'api.network').exists())
        self.assertTrue((self.quad / 'shared.network').is_file())
        self.assertTrue((self.quad / 'shared.volume').is_file())
        self.assertTrue((self.quad / 'web.container').is_file())
        self.assertEqual(bind.read_text(), '{}')
        self.assertIn(('podman', 'network', 'rm', '--', 'api-net'), self.calls)
        self.assertIn(('podman', 'volume', 'rm', '--', 'api-data'), self.calls)

    def test_project_remove_can_delete_retained_resources_and_skip_in_use_resources(self):
        self.desired = {
            'web.container': quadlet('Volume=data.volume:/data\nVolume=old.volume:/old\nNetwork=app.network\n'),
            'data.volume': '[Volume]\nVolumeName=app-data\n',
            'old.volume': '[Volume]\nVolumeName=old-data\n',
            'app.network': '[Network]\nNetworkName=app-net\n',
        }
        self.deploy()
        self.volumes.update(('app-data', 'old-data-unrelated'))
        self.networks.add('app-net')
        self.remove()
        self.assertEqual(set(self.manifest()['files']), {'data.volume', 'old.volume', 'app.network'})
        self.resources_in_use.add(('network', 'app-net'))

        report, record = self.remove('--volumes', '--networks')

        self.assertEqual(record['result'], 'success')
        self.assertIn('in use by Podman', report)
        self.assertEqual(self.volumes, {'old-data-unrelated'})
        self.assertEqual(self.networks, {'app-net'})
        self.assertEqual(set(self.manifest()['files']), {'app.network'})
        self.resources_in_use.clear()
        self.remove('--networks')
        self.assertFalse(self.networks)
        self.assertEqual(self.manifest()['files'], {})
        self.assertEqual(self.remove()[1]['result'], 'noop')

    def test_remove_rejects_removing_a_dependency_of_a_remaining_service(self):
        self.desired = {
            'db.container': quadlet(),
            'api.container': quadlet(unit='Requires=db.service\n'),
        }
        self.deploy()
        self.calls.clear()

        report, _ = self.remove('db', expected=1)

        self.assertIn('api depends on db.service', report)
        self.assertEqual(self.calls, [])
        self.assertEqual(set(self.running), {'api.service', 'db.service'})

    def test_remove_rejects_a_runtime_container_owned_by_another_unit(self):
        self.desired = {'web.container': quadlet()}
        self.deploy()
        self.calls.clear()
        foreign = {'Config': {'Labels': {'PODMAN_SYSTEMD_UNIT': 'other.service'}}}

        with patch.object(appctl, 'inspect_container', return_value=foreign):
            report, _ = self.remove('web', '--volumes', expected=1)

        self.assertIn('unverified owner', report)
        self.assertEqual(self.calls, [])
        self.assertTrue((self.quad / 'web.container').is_file())

    def test_remove_retries_the_original_resource_selection_after_interruption(self):
        self.desired = {'web.container': quadlet('Volume=app-data:/data\n')}
        self.deploy()
        self.fail_resource_removal.add(('volume', 'app-data'))

        self.remove('web', '--volumes', expected=1)
        self.assertFalse((self.quad / 'web.container').exists())
        self.assertEqual(self.volumes, {'app-data'})
        self.assertEqual(self.manifest()['remove_pending']['services'], ['web.container'])
        self.assertIn('Retry with appctl remove demo web --volumes', self.remove('web', expected=1)[0])
        self.fail_resource_removal.clear()

        self.remove('web', '--volumes')

        self.assertFalse(self.volumes)
        self.assertNotIn('remove_pending', self.manifest())
        self.assertEqual(self.manifest()['files'], {})

    def test_deploy_pulls_missing_and_explicitly_refreshed_images(self):
        self.desired = {'web.container': quadlet()}
        self.image_cached = False
        pull = ('podman', 'pull', '--quiet', 'docker.io/library/nginx:test')
        self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.pulls, [pull])

        self.calls.clear()
        self.assertEqual(self.deploy(), 'noop')
        self.assertEqual(self.pulls, [pull])
        self.assertEqual(self.deploy(pull=True), 'noop')
        self.assertEqual(self.pulls, [pull, pull])
        self.assertEqual(self.calls, [])

    def test_deploy_honors_platform_for_pulls_and_image_cache(self):
        self.desired = {
            'web.container': quadlet('PodmanArgs=--platform linux/amd64\n'),
            'worker.container': quadlet('PodmanArgs=--platform=linux/amd64\n'),
        }
        image = 'docker.io/library/nginx:test'
        platform = 'linux/arm64'
        inspect_refs = []

        def resolve(*cmd, **kwargs):
            nonlocal platform
            if cmd[:4] == ('podman', 'image', 'inspect', '--format'):
                self.assertEqual(cmd[4], '{{.Id}} {{.Os}}/{{.Architecture}}')
                inspect_refs.append(cmd[5])
                return SimpleNamespace(stdout=f'sha256:test-image {platform}\n')
            if cmd[:2] == ('podman', 'pull'):
                platform = cmd[cmd.index('--platform') + 1]
            return self.run_command(*cmd, **kwargs)

        with patch.object(appctl, 'run', side_effect=resolve):
            self.assertEqual(self.deploy(), 'success')
            pull = ('podman', 'pull', '--quiet', '--platform', 'linux/amd64', image)
            self.assertEqual(self.pulls, [pull])
            self.assertEqual(inspect_refs, [image, 'sha256:test-image'])
            self.assertEqual(self.deploy(), 'noop')
            self.assertEqual(self.pulls, [pull])
            self.assertEqual(self.deploy(pull=True), 'noop')
            self.assertEqual(self.pulls, [pull, pull])

    def test_deploy_rejects_unknown_flags_appended_to_platform(self):
        self.desired = {'web.container': quadlet('PodmanArgs=--platform linux/amd64 --pull always\n')}
        self.image_cached = False

        with self.assertRaisesRegex(appctl.DeployError, 'Unsupported PodmanArgs in web.container'):
            self.deploy()

        self.assertEqual(self.pulls, [])
        self.assertEqual(self.calls, [])
        self.assertFalse(self.manifest())

    def test_deploy_reads_compose_env_and_restarts_when_rendered_values_change(self):
        project = self.apps / 'demo'
        project.mkdir()
        compose = project / 'compose.yml'
        template = json.dumps({'services': {'web': {
            'image': 'docker.io/library/nginx:${IMAGE_TAG}',
            'pull_policy': 'never',
            'ports': ['${BIND_IP}:8080:80'],
            'command': ['echo', '$${AT_RUNTIME}'],
        }}})
        compose.write_text(template)
        env_file = project / 'compose.env'
        env_file.write_text('# deployment variables\nBIND_IP=127.0.0.1 # loopback\nIMAGE_TAG="1.0.0"\n')

        def convert(*cmd, **kwargs):
            if cmd[0] == 'podlet':
                self.assertEqual(cmd[-1], '-')
                self.assertEqual(cmd[cmd.index('--absolute-host-paths') + 1], str(project))
                service = json.loads(kwargs['input_text'])['services']['web']
                self.assertEqual(service['command'], ['echo', '${AT_RUNTIME}'])
                self.desired = {'web.container': '[Container]\n'
                                f'Image={service["image"]}\nPull=never\n'
                                f'PublishPort={service["ports"][0]}\n'}
            return self.run_command(*cmd, **kwargs)

        with patch.object(appctl, 'run', side_effect=convert), patch.dict(os.environ, {'IMAGE_TAG': 'unrelated'}):
            self.assertEqual(self.deploy(), 'success')
            live = self.quad / 'web.container'
            self.assertIn('Image=docker.io/library/nginx:1.0.0', live.read_text())
            self.assertIn('PublishPort=127.0.0.1:8080:80', live.read_text())

            env_file.write_text("BIND_IP='0.0.0.0'\nIMAGE_TAG=2.0.0\n")
            self.calls.clear()
            self.assertEqual(self.deploy(), 'success')
            self.assertIn(('restart', 'web.service'), self.calls)
            self.assertIn('Image=docker.io/library/nginx:2.0.0', live.read_text())
            self.assertIn('PublishPort=0.0.0.0:8080:80', live.read_text())

            with env_file.open('a') as stream:
                stream.write('UNUSED=value\n')
            self.assertEqual(self.deploy(), 'noop')
        self.assertEqual(compose.read_text(), template)

    def test_compose_env_selection_errors_before_podlet(self):
        project = self.apps / 'demo'
        project.mkdir()
        compose = project / 'compose.yml'
        compose.write_text('image: repo:${IMAGE_TAG}\n')
        default = project / 'compose.env'
        default.write_text('IMAGE_TAG=stable\n')
        override = self.base / 'production.env'
        with patch.object(appctl, 'run') as run:
            with self.assertRaisesRegex(appctl.DeployError, 'environment file not found'):
                self.deploy(env_file=override)
            override.write_text('OTHER=stable\n')
            with self.assertRaisesRegex(appctl.DeployError, 'IMAGE_TAG is missing from'):
                self.deploy(env_file=override)
            override.write_text('IMAGE_TAG="unterminated\n')
            with self.assertRaisesRegex(appctl.DeployError, 'Invalid quoted environment value'):
                self.deploy(env_file=override)
        run.assert_not_called()
        self.assertFalse(self.manifest())
        self.assertEqual(self.calls, [])

    def test_compose_env_expands_required_values_and_defaults(self):
        compose = self.base / 'compose.yml'
        source = self.base / 'compose.env'
        compose.write_text(
            'image: "${PHP81_IMAGE:?Set PHP81_IMAGE in compose.env}"\n'
            'ports: ["${HOST_PRIVATE_IP:-127.0.0.1}:${FPM_PORT:-9000}:9000"]\n'
            'environment: {OPTIONAL: "${EMPTY-default}", REQUIRED: "${EMPTY?Set EMPTY}"}\n'
        )
        source.write_text('PHP81_IMAGE=registry.example.com/octane:1.0\nFPM_PORT=\nEMPTY=\n')
        self.assertEqual(
            appctl.render_compose(compose, None),
            'image: "registry.example.com/octane:1.0"\nports: ["127.0.0.1:9000:9000"]\n'
            'environment: {OPTIONAL: "", REQUIRED: ""}\n',
        )
        source.write_text('FPM_PORT=9001\nEMPTY=\n')
        with self.assertRaisesRegex(appctl.DeployError, r'PHP81_IMAGE is missing.*Set PHP81_IMAGE'):
            appctl.render_compose(compose, None)
        source.write_text('PHP81_IMAGE=\nFPM_PORT=9001\nEMPTY=\n')
        with self.assertRaisesRegex(appctl.DeployError, r'PHP81_IMAGE is empty.*Set PHP81_IMAGE'):
            appctl.render_compose(compose, None)

    def inspect(self, *selectors, compose_filename='compose.yml'):
        compose = self.apps / 'demo' / compose_filename
        compose.parent.mkdir(exist_ok=True)
        compose.touch()
        unused_state = self.base / 'unused-state'
        report = StringIO()
        with patch.object(appctl, 'ROOT', unused_state), patch.object(appctl, 'OUT', appctl.Output()), \
                patch.object(appctl, 'configure'), patch.object(appctl.shutil, 'which', return_value='/test/podlet') as which, \
                redirect_stdout(report):
            self.assertEqual(appctl.main(['inspect', 'demo', *selectors, '--no-color']), 0)
        which.assert_called_once_with('podlet')
        self.assertFalse(unused_state.exists())
        self.assertEqual(self.calls, [])
        return report.getvalue()

    def test_inspect_can_override_the_default_compose_env(self):
        project = self.apps / 'demo'
        project.mkdir()
        compose = project / 'compose.yml'
        compose.write_text('ports: ["${BIND_IP}:8080:80"]\n')
        (project / 'compose.env').write_text('BIND_IP=127.0.0.1\n')
        override = self.base / 'production.env'
        override.write_text('BIND_IP=0.0.0.0\n')
        self.desired = {'web.container': quadlet('PublishPort=0.0.0.0:8080:80\n')}

        with patch.object(appctl, 'run', side_effect=self.run_command) as run:
            report = self.inspect('web', '--env-file', str(override))
        self.assertEqual(run.call_args.args[-1], '-')
        self.assertEqual(run.call_args.kwargs['input_text'], 'ports: ["0.0.0.0:8080:80"]\n')
        self.assertIn('0.0.0.0:8080:80', report)
        self.assertEqual(appctl.parse_args(['--env-file', 'production.env', 'deploy', 'demo']).env_file,
                         Path('production.env'))

    def test_compose_path_prefers_yml_when_both_files_exist(self):
        project = self.apps / 'demo'
        project.mkdir()
        with self.assertRaisesRegex(appctl.DeployError, r'compose\.yml or .*compose\.yaml'):
            appctl.compose_path('demo')
        yaml = project / 'compose.yaml'
        yaml.touch()
        self.assertEqual(appctl.compose_path('demo'), yaml)
        yml = project / 'compose.yml'
        yml.touch()
        self.assertEqual(appctl.compose_path('demo'), yml)

    def test_deploy_and_inspect_read_compose_yaml_and_its_env_file(self):
        project = self.apps / 'demo'
        project.mkdir()
        (project / 'compose.yaml').write_text(
            'services:\n'
            '  web:\n'
            '    image: docker.io/library/nginx:test\n'
            '    pull_policy: never\n'
            '    ports: ["${PORT}:80"]\n'
        )
        (project / 'compose.env').write_text('PORT=18080\n')
        self.desired = {'web.container': quadlet('PublishPort=18080:80\n')}

        def convert(*command, **kwargs):
            if command[0] == 'podlet':
                self.assertEqual(command[-1], '-')
                self.assertEqual(command[command.index('--absolute-host-paths') + 1], str(project))
                self.assertIn('ports: ["18080:80"]', kwargs['input_text'])
            return self.run_command(*command, **kwargs)

        with patch.object(appctl, 'run', side_effect=convert):
            self.assertEqual(self.deploy(compose_filename='compose.yaml'), 'success')
            self.calls.clear()
            self.assertIn('18080:80', self.inspect('web', compose_filename='compose.yaml'))

    def test_deploy_and_inspect_retry_podlet_with_expanded_extensions(self):
        try:
            import yaml
        except ImportError:
            self.skipTest('PyYAML required for Compose extensions')
        project = self.apps / 'demo'
        project.mkdir()
        compose = project / 'compose.yml'
        content = (
            'x-appctl-pod: backend\n'
            '"x-environment": &env {MODE: "on", BUILD: "006"}\n'
            'x-runtime: &runtime\n'
            '  image: "nginx:${TAG}"\n'
            '  pull_policy: never\n'
            '  environment: *env\n'
            '  read_only: true\n'
            '  volumes: ["./config:/etc/app:ro"]\n'
            'services:\n'
            '  web:\n'
            '    <<: *runtime\n'
            '    environment: {<<: *env, MODE: "off"}\n'
            '  worker: *runtime\n'
        )
        compose.write_text(content)
        (project / 'compose.env').write_text('TAG=1.28\n')
        self.desired = {'web.container': quadlet(), 'worker.container': quadlet()}
        conversions = []

        def convert(*command, **kwargs):
            if command[0] == 'podlet':
                self.assertEqual(command[-1], '-')
                self.assertEqual(command[command.index('--absolute-host-paths') + 1], str(project))
                spec = yaml.safe_load(kwargs['input_text'])
                self.assertNotIn('x-appctl-pod', spec)
                if 'x-runtime' in spec:
                    conversions.append('original')
                    raise appctl.CommandError(command, 1, '', 'compose extensions are not supported')
                conversions.append('prepared')
                self.assertEqual(set(spec), {'services'})
                for name, mode in (('web', 'off'), ('worker', 'on')):
                    self.assertEqual(spec['services'][name], {
                        'image': 'nginx:1.28', 'pull_policy': 'never', 'read_only': True,
                        'environment': {'MODE': mode, 'BUILD': '006'},
                        'volumes': ['./config:/etc/app:ro'],
                    })
            return self.run_command(*command, **kwargs)

        pod = {'Id': 'a' * 64, 'Name': 'backend'}
        with patch.object(appctl, 'run', side_effect=convert), patch.object(appctl, 'inspect_pod', return_value=pod):
            self.assertEqual(self.deploy(), 'success')
            self.assertIn('PodmanArgs=--pod=backend', (self.quad / 'web.container').read_text())
            self.assertEqual(self.manifest()['network'], {'pod': 'backend'})
            self.calls.clear()
            self.assertIn('web', self.inspect())
        self.assertEqual(conversions, ['original', 'prepared', 'original', 'prepared'])
        self.assertEqual(compose.read_text(), content)

    def test_only_podlet_extension_failure_requests_yaml_dependency(self):
        compose = self.base / 'compose.yml'
        compose.write_text('x-unused: value\nservices: {}\n')
        for diagnostic in ('compose extensions are not supported', 'cannot convert services'):
            with self.subTest(diagnostic=diagnostic), patch.dict('sys.modules', {'yaml': None}), \
                    patch.object(appctl, 'run', side_effect=appctl.CommandError(('podlet',), 1, '', diagnostic)) as run:
                if diagnostic.startswith('compose extensions'):
                    with self.assertRaisesRegex(appctl.DeployError, 'require PyYAML'):
                        appctl.generate_quadlets(compose, self.quad, None)
                else:
                    with self.assertRaises(appctl.CommandError) as failure:
                        appctl.generate_quadlets(compose, self.quad, None)
                    self.assertEqual(failure.exception.stderr, diagnostic)
                self.assertEqual(run.call_count, 1)
                self.assertEqual(run.call_args.args[-1], str(compose))

    def test_inspect_reports_declared_ports_and_mounts_for_all_services(self):
        self.desired = {
            'api.container': (
                '[Container]\nImage=docker.io/library/nginx:test\n'
                'PublishPort=::1:8053:53/udp\n'
                'PublishPort=[::]:8443:443\n'
                'PublishPort=127.0.0.1:8000-8002:80-82\n'
                'PublishPort=443\nExposeHostPort=8080/tcp\n'
                'Volume=db.volume:/data:rw\nVolume=/scratch\n'
                'Mount=type=bind,"source=/srv/config,prod.yaml",dst=/etc/api.yaml,ro\n'
                'Tmpfs=/tmp:rw,size=64m\n'
                'Secret=cert,target=tls.pem,mode=0440\nSecret=env-only,type=env\n'
            ),
            'db.volume': '[Volume]\nVolumeName=app-db\n',
            'idle.container': quadlet(),
            'worker.container': quadlet('Network=host\nVolume=/srv/worker:/work:ro,Z\n'),
        }
        report = self.inspect()
        self.assertRegex(report, r'api\s+published\s+\[::1\]:8053:53/udp')
        self.assertRegex(report, r'api\s+published\s+\[::\]:8443:443')
        self.assertRegex(report, r'api\s+published\s+127\.0\.0\.1:8000-8002:80-82')
        self.assertRegex(report, r'api\s+published\s+443')
        self.assertRegex(report, r'api\s+exposed\s+8080/tcp')
        self.assertRegex(report, r'api\s+volume\s+db\.volume \(app-db\)\s+/data\s+rw')
        self.assertRegex(report, r'api\s+volume\s+\(anonymous\)\s+/scratch')
        self.assertRegex(report, r'api\s+bind\s+/srv/config,prod.yaml\s+/etc/api.yaml\s+ro')
        self.assertRegex(report, r'api\s+tmpfs\s+-\s+/tmp\s+rw,size=64m')
        self.assertRegex(report, r'api\s+secret\s+cert\s+/run/secrets/tls.pem\s+mode=0440')
        self.assertNotIn('env-only', report)
        self.assertRegex(report, r'worker\s+host network\s+Uses host network')
        self.assertRegex(report, r'worker\s+bind\s+/srv/worker\s+/work\s+ro,Z')
        self.assertRegex(report, r'idle\s+none')

    def test_inspect_selects_one_service_and_lists_available_names_on_error(self):
        self.desired = {
            'api.container': quadlet('PublishPort=8080:80\n'),
            'worker.container': quadlet('Volume=jobs:/jobs\n'),
        }
        report = self.inspect('worker')
        self.assertRegex(report, r'worker\s+volume\s+jobs\s+/jobs')
        self.assertNotIn('8080:80', report)
        with self.assertRaisesRegex(appctl.DeployError, 'Unknown service missing in demo. Available: api, worker'):
            self.inspect('missing')

    def test_direct_named_volume_blocks_other_projects_and_survives_removal(self):
        self.desired = {'web.container': quadlet('Volume=app_data:/data\n')}
        self.assertEqual(self.deploy(), 'success')
        self.desired = {'web.container': quadlet()}
        self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.manifest()['named_volumes'], ['app_data'])
        self.desired = {'other.container': quadlet('Mount=type=volume,src=app_data,dst=/data\n')}
        with self.assertRaisesRegex(appctl.DeployError, 'owned by project demo'):
            self.deploy('other')

    def test_existing_unmanaged_volume_is_rejected(self):
        self.volumes.add('app_data')
        self.desired = {'web.container': quadlet('Volume=app_data:/data\n')}
        with self.assertRaisesRegex(appctl.DeployError, 'Existing unmanaged volume: app_data'):
            self.deploy()
        self.assertEqual(self.calls, [])

    def test_services_can_share_a_registered_volume_and_redeploy_without_changes(self):
        self.desired = {
            'web.container': quadlet('Volume=app_data:/data\n'),
            'worker.container': quadlet('Mount=type=volume,src=app_data,dst=/data\n'),
        }
        (self.state / 'failed-project/history').mkdir(parents=True)
        self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.manifest()['named_volumes'], ['app_data'])
        args = SimpleNamespace(app='demo', command='restart', service=None)
        self.assertEqual(appctl.selected_units(args, self.state / 'demo').keys(), self.desired.keys())
        self.calls.clear()
        with patch.object(appctl, 'save', wraps=appctl.save) as save:
            self.assertEqual(self.deploy(), 'noop')
        save.assert_not_called()
        self.assertEqual(self.calls, [])

    def test_invalid_candidate_does_not_stop_or_replace_old_unit(self):
        self.desired = {'old.container': quadlet()}
        self.deploy()
        self.calls.clear()
        self.desired = {'new.container': quadlet()}
        self.preflight_invalid.add('new.container')
        with self.assertRaises(appctl.CommandError):
            self.deploy()
        self.assertEqual(self.calls, [('preflight',)])
        self.assertNotIn('old.container', self.preflight_sources)
        self.assertTrue((self.quad / 'old.container').is_file())
        self.assertIn('old.service', self.running)

    def test_live_load_failure_restores_definitions_without_stopping_old_unit(self):
        self.desired = {'old.container': quadlet(), 'keep.container': quadlet()}
        self.deploy()
        self.calls.clear()
        self.desired = {'new.container': quadlet(), 'keep.container': quadlet('Environment=MODE=two\n')}
        self.live_invalid.add('new.container')
        with self.assertRaisesRegex(appctl.DeployError, 'generation failed'):
            self.deploy()
        self.assertNotIn(('stop', 'old.service'), self.calls)
        self.assertIn('old.service', self.running)
        self.assertFalse((self.quad / 'new.container').exists())
        self.assertEqual((self.quad / 'keep.container').read_text(), quadlet())
        self.live_invalid.clear()
        self.assertEqual(self.deploy(), 'success')
        self.assertFalse((self.quad / 'old.container').exists())

    def test_startup_failure_keeps_old_definitions_for_retry(self):
        self.desired = {'old.container': quadlet()}
        self.deploy()
        self.desired = {'new.container': quadlet()}
        self.cannot_start.add('new.service')
        with self.assertRaisesRegex(appctl.DeployError, 'Start failed'):
            self.deploy()
        self.assertTrue((self.quad / 'old.container').is_file())
        self.assertIn('old.container', self.manifest()['files'])
        self.cannot_start.clear()
        self.assertEqual(self.deploy(), 'success')
        self.assertFalse((self.quad / 'old.container').exists())

    def test_renaming_the_only_service_can_keep_its_container_name(self):
        definition = quadlet('ContainerName=jielong\nVolume=app_data:/data\n')
        self.desired = {'jielong.container': definition}
        self.assertEqual(self.deploy('lx_jielong'), 'success')
        self.calls.clear()
        self.desired = {'lx_jielong.container': definition}
        self.assertEqual(self.deploy('lx_jielong'), 'success')
        self.assertLess(self.calls.index(('stop', 'jielong.service')),
                        self.calls.index(('start', 'lx_jielong.service')))
        self.assertEqual(self.running, {'lx_jielong.service': 'jielong'})
        self.assertFalse((self.quad / 'jielong.container').exists())
        manifest = self.manifest('lx_jielong')
        self.assertEqual(list(manifest['files']), ['lx_jielong.container'])
        self.assertEqual(manifest['named_volumes'], ['app_data'])
        self.assertEqual(self.deploy('lx_jielong'), 'noop')

    def test_rename_can_retry_after_the_replacement_has_started(self):
        definition = quadlet('ContainerName=shared-name\n')
        self.desired = {'old.container': definition}
        self.deploy()
        self.desired = {'new.container': definition}
        with patch.object(appctl, 'verify_services', side_effect=appctl.DeployError('verification interrupted')):
            with self.assertRaisesRegex(appctl.DeployError, 'verification interrupted'):
                self.deploy()
        self.assertEqual(self.running, {'new.service': 'shared-name'})
        self.assertTrue((self.quad / 'old.container').is_file())
        self.assertTrue(self.manifest()['reload_pending'])

        self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.running, {'new.service': 'shared-name'})
        self.assertFalse((self.quad / 'old.container').exists())
        self.assertFalse(self.manifest()['reload_pending'])

    def test_rename_does_not_take_over_an_unmanaged_container(self):
        definition = quadlet('ContainerName=shared-name\n')
        self.desired = {'old.container': definition}
        self.deploy()
        self.running = {'outside.service': 'shared-name'}
        self.desired = {'new.container': definition}
        self.calls.clear()

        with self.assertRaisesRegex(appctl.DeployError, 'unverified owner: shared-name'):
            self.deploy()
        self.assertEqual(self.calls, [])
        self.assertEqual(self.running, {'outside.service': 'shared-name'})

    def test_container_name_stays_reserved_to_its_project(self):
        definition = quadlet('ContainerName=shared-name\n')
        self.desired = {'old.container': definition}
        self.deploy('first')
        self.desired = {'new.container': definition}
        self.calls.clear()

        with self.assertRaisesRegex(appctl.DeployError, 'owned by project first'):
            self.deploy('second')
        self.assertEqual(self.calls, [])
        self.assertEqual(self.running, {'old.service': 'shared-name'})

    def test_required_removed_service_is_rejected_before_stop(self):
        self.desired = {'old.container': quadlet(), 'web.container': quadlet()}
        self.deploy()
        self.calls.clear()
        self.desired = {'web.container': quadlet(unit='Requires=old.service\nAfter=old.service\n')}
        with self.assertRaisesRegex(appctl.DeployError, 'requires removed unit'):
            self.deploy()
        self.assertNotIn(('stop', 'old.service'), self.calls)
        self.assertIn('old.service', self.running)
        self.assertEqual((self.quad / 'web.container').read_text(), quadlet())

    def test_dependency_restarts_before_consumer_and_queued_restart_is_joined(self):
        self.desired = {
            'a-web.container': quadlet(unit='Requires=z-db.service\nAfter=z-db.service\n'),
            'z-db.container': quadlet(),
        }
        self.deploy()
        self.calls.clear()
        self.assertEqual(self.deploy(force=True), 'success')
        self.assertEqual(self.calls, [('restart', 'z-db.service'), ('start', 'a-web.service')])
        self.assertEqual(self.invocations, {'z-db.service': '2', 'a-web.service': '2'})

    def test_end_verification_checks_services_previously_skipped(self):
        self.desired = {'a-web.container': quadlet(), 'z-worker.container': quadlet()}
        with patch.object(appctl, 'now', return_value='2026-11-21T08:00:00+00:00'):
            self.deploy()
        self.desired['z-worker.container'] = quadlet('Environment=MODE=two\n')
        self.stops_on_start['z-worker.service'] = ('a-web.service',)
        with self.assertRaisesRegex(appctl.DeployError, 'Service not active: a-web.service'):
            self.deploy()
        deployed = appctl.load(self.state / 'demo/state.json', {})
        self.assertEqual(deployed['z-worker.container'], {'deployed_at': '2026-11-21T08:00:00+00:00'})

    def test_project_deployment_time_updates_on_removal_but_not_on_noop(self):
        self.desired = {'web.container': quadlet(), 'worker.container': quadlet()}
        initial = '2026-11-20T08:00:00+00:00'
        later = '2026-11-21T08:00:00+00:00'
        with patch.object(appctl, 'now', return_value=initial):
            self.assertEqual(self.deploy(), 'success')
        with patch.object(appctl, 'now', return_value=later):
            self.assertEqual(self.deploy(), 'noop')
            self.assertEqual(self.manifest()['deployed_at'], initial)
            del self.desired['worker.container']
            self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.manifest()['deployed_at'], later)
        deployed = appctl.load(self.state / 'demo/state.json', {})
        self.assertEqual(deployed['web.container']['deployed_at'], initial)

    def test_status_inspect_and_history_show_current_project_and_service_times(self):
        self.desired = {'web.container': quadlet(), 'worker.container': quadlet()}
        with patch.object(appctl, 'now', return_value='2026-11-20T08:00:00+00:00'):
            self.deploy()
        self.started_at = {
            'web.service': '2026-11-21T07:00:00.123456789Z',
            'worker.service': '2026-11-21T15:58:00+08:00',
        }
        observed = datetime(2026, 11, 21, 8, 0, 0, tzinfo=timezone.utc).timestamp()
        for command in (['status', 'demo', 'web'], ['inspect', 'demo', 'web'], ['history', 'demo']):
            with self.subTest(command=command), redirect_stdout(StringIO()) as output, \
                    patch.object(appctl, 'OUT', appctl.Output()), patch.object(appctl, 'configure'), \
                    patch.object(appctl.shutil, 'which', return_value='/test/command'), \
                    patch.object(appctl.time, 'time', return_value=observed), patch.object(appctl.os, 'umask'), \
                    patch.dict(os.environ):
                self.assertEqual(appctl.main([*command, '--no-color']), 0)
            report = output.getvalue()
            self.assertIn('Project demo  |  Deployed (UTC) 2026-11-20 08:00:00  |  Uptime 2m', report)
            self.assertRegex(report, r'web[^\n]+2026-11-20 08:00:00\s+59m 59s')
        self.running.pop('worker.service')
        with patch.object(appctl.time, 'time', return_value=observed), \
                patch.object(appctl.shutil, 'which', return_value='/test/podman'):
            _, project_times, service_times = appctl.deployment_times(self.state / 'demo')
        self.assertEqual(project_times, ('2026-11-20 08:00:00', '-'))
        self.assertEqual(service_times['worker.container'], ('2026-11-20 08:00:00', '-'))

    def test_network_status_uses_podman_for_ordinary_services_without_appnet(self):
        self.desired = {'web.container': quadlet(), 'worker.container': quadlet()}
        self.deploy()
        self.running.pop('worker.service')
        container = self.inspect_container('systemd-web')
        container['NetworkSettings'] = {
            'Networks': {'frontend': {'IPAddress': '10.88.0.2'}},
            'Ports': {'80/tcp': [{'HostIp': '127.0.0.1', 'HostPort': '8080'}]},
        }
        args = appctl.parse_args(['status', 'demo', '--network'])
        with patch.object(appctl, 'inspect_container', side_effect=lambda name: container if name == 'systemd-web' else None), \
                patch.object(appctl, 'read_appnet_status') as query, redirect_stdout(StringIO()) as output:
            self.assertEqual(appctl.show_status(args, self.state / 'demo'), 0)
        query.assert_not_called()
        self.assertRegex(output.getvalue(), r'web +container/systemd-web +\- +frontend +running +10\.88\.0\.2')
        self.assertIn('127.0.0.1:8080->80/tcp', output.getvalue())
        self.assertRegex(output.getvalue(), r'worker[^\n]*absent')

    def test_shared_pod_network_view_scopes_ports_and_keeps_partial_results(self):
        self.desired = {'web.container': quadlet(), 'worker.container': quadlet()}
        self.deploy()
        for filename in self.desired:
            path = self.quad / filename
            path.write_text(path.read_text() + 'PodmanArgs=--pod=backend\n[Service]\n'
                            f'ExecStartPre={appctl.APPCTL} _appnet-pod-ready backend shared br-app\n')
        manifest = self.manifest()
        manifest['appnet_ports'] = {
            'tcp:18080': {'service': 'shared', 'file': 'web.container', 'target': 80},
            'tcp:19090': {'service': 'shared', 'file': 'worker.container', 'target': 90},
        }
        appctl.save(self.state / 'demo/manifest.json', manifest)
        report = {'version': 1, 'complete': False, 'issues': [{'component': 'host_listeners'}],
                  'services': [{'service': 'shared', 'project': 'another-project', 'owner_uid': os.getuid(),
                                'workload': {'kind': 'pod', 'name': 'backend'}, 'bridge': 'br-app',
                                'expected_ipv4': '10.20.0.3', 'attachment': {'state': 'attached', 'ipv4': ['10.20.0.3']}}],
                  'bridges': [{'name': 'br-app', 'gateway': '10.20.0.1', 'dns': {'state': 'ready'}},
                              {'name': 'unrelated-bridge'}],
                  'dnat': [{'service': 'shared', 'protocol': 'tcp', 'host_port': 18080, 'container_port': 80,
                            'state': 'installed', 'target_listener': 'listening'}]}
        for selection in ([], ['web']):
            with self.subTest(selection=selection), patch.object(appctl, 'run', return_value=SimpleNamespace(
                    returncode=1, stdout=json.dumps(report), stderr='partial status')) as run, \
                    redirect_stdout(StringIO()) as output:
                args = appctl.parse_args(['status', 'demo', *selection, '--view', 'network'])
                self.assertEqual(appctl.show_status(args, self.state / 'demo'), 1)
                run.assert_called_once_with(*appctl.SUDO_APPNET, 'status', 'shared', ok=(0, 1))
                table = output.getvalue()
                self.assertIn('host_listeners', table)
                self.assertRegex(table, r'web +pod/backend +shared +br-app +attached +10\.20\.0\.3')
                self.assertRegex(table, r'web +tcp:18080 +80 +80 +installed +listening')
                self.assertIn('10.20.0.1', table)
                self.assertNotIn('unrelated-bridge', table)
                self.assertEqual('tcp:19090' in table, not selection)

        manifest['network'] = {'pod': 'backend', 'service': 'shared', 'bridge': 'br-app'}
        appctl.save(self.state / 'demo/manifest.json', manifest)
        (self.quad / 'web.container').unlink()
        report.update(complete=True, issues=[])
        with patch.object(appctl, 'read_appnet_status', return_value=(SimpleNamespace(returncode=0), report)) as query, \
                redirect_stdout(StringIO()) as output:
            args = appctl.parse_args(['status', 'demo', 'web', '--network'])
            self.assertEqual(appctl.show_status(args, self.state / 'demo'), 1)
        query.assert_called_once_with('shared')
        self.assertRegex(output.getvalue(), r'web \(missing Quadlet\) +pod/backend +shared +br-app +attached')
        self.assertIn('tcp:18080', output.getvalue())

    def test_network_view_for_retained_managed_pod_queries_its_project(self):
        project = self.state / 'demo'
        spec = {'name': 'backend', 'id': 'a' * 64, 'bridge': 'br-app', 'ipv4': '10.20.0.3'}
        appctl.save(project / 'manifest.json', {'files': {}, 'named_volumes': [], 'managed_pod': spec})
        report = {'services': [{'owner_uid': os.getuid(), 'project': 'demo', 'service': 'backend',
                                'expected_ipv4': spec['ipv4'], 'bridge': 'br-app',
                                'workload': {'kind': 'pod', 'name': 'backend', 'id': spec['id']},
                                'attachment': {'state': 'detached', 'ipv4': []}}],
                  'complete': True, 'bridges': [], 'issues': [], 'dnat': []}
        with patch.object(appctl, 'read_appnet_status', return_value=(SimpleNamespace(returncode=0), report)) as query, \
                redirect_stdout(StringIO()) as output:
            self.assertEqual(appctl.show_status(appctl.parse_args(['status', 'demo', '--network']), project), 0)
        query.assert_called_once_with('--project', 'demo')
        self.assertRegex(output.getvalue(), r'pod/backend +backend +br-app +detached +- +10\.20\.0\.3')

    def test_anonymous_volume_and_unrelated_multiline_quadlet_are_accepted(self):
        continuation = '\\' + '\n'
        (self.quad / 'unrelated.container').write_text(
            '[Container]\nImage=docker.io/library/nginx:test\n'
            f'Environment=ONE=1 {continuation}# comment\n TWO=2\n'
        )
        self.desired = {'web.container': quadlet('Volume=/appctl-container-data\n')}
        self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.manifest()['named_volumes'], [])
        fields = appctl.parse(self.quad / 'unrelated.container')['Container']
        self.assertEqual(fields['Environment'][0].split(), ['ONE=1', 'TWO=2'])

    def test_deploy_tracks_replaced_bind_socket(self):
        endpoint = self.base / 'p.sock'
        self.desired = {
            'runner.container': quadlet(f'Volume={endpoint}:/var/run/docker.sock\n'),
            'worker.container': quadlet(f'Mount=type=bind,src={endpoint},dst=/run/api.sock\n'),
        }
        with self.assertRaisesRegex(appctl.DeployError, 'Missing config or bind source'):
            self.deploy()
        with socket.socket(socket.AF_UNIX) as original, socket.socket(socket.AF_UNIX) as replacement:
            original.bind(str(endpoint))
            self.assertEqual(self.deploy(), 'success')
            self.assertEqual(self.deploy(), 'noop')
            replacement.bind(str(self.base / 'new.sock'))
            os.replace(self.base / 'new.sock', endpoint)
            self.calls.clear()
            self.assertEqual(self.deploy(), 'success')
            self.assertIn(('restart', 'runner.service'), self.calls)
            self.assertIn(('restart', 'worker.service'), self.calls)
            self.assertEqual(self.deploy(), 'noop')
            self.desired = {'runner.container': quadlet(f'EnvironmentFile={endpoint}\n')}
            with self.assertRaisesRegex(appctl.DeployError, 'Invalid config or bind source type'):
                self.deploy()

    def test_xdg_and_dash_prefix_dropins_are_fingerprinted(self):
        self.desired = {'demo-web.container': quadlet('ServiceName=service-web\n')}
        self.deploy()
        root = self.config / 'systemd/user'
        prefix = root / 'service-.service.d/10-prefix.conf'
        specific = root / 'service-web.service.d/20-specific.conf'
        for path in (prefix, specific):
            path.parent.mkdir(parents=True)
            path.write_text('[Service]\nRestartSec=10s\n')
        self.calls.clear()
        self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.calls, [('preflight',), ('daemon-reload',), ('restart', 'service-web.service')])
        prefix.unlink()
        self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.deploy(), 'noop')

    def project_dropin(self, filename, content, app='demo'):
        source = self.apps / app / filename
        source.parent.mkdir(parents=True, exist_ok=True)
        source.write_text(content)
        return source

    def test_project_dropins_sync_with_the_generated_service_name(self):
        self.desired = {
            'gitea.container': quadlet('ContainerName=gitea-runtime\n'),
            'mysql.container': quadlet('ServiceName=mysql-db\n'),
        }
        gitea_name = 'gitea.container.d/10-service.conf'
        mysql_name = 'mysql.container.d/10-service.conf'
        gitea = self.project_dropin(gitea_name, '[Service]\nRestartSec=10\nTimeoutStartSec=300\n')
        mysql = self.project_dropin(mysql_name,
                                   '[Container]\nPodmanArgs=--memory=384m --memory-swap=384m\n'
                                   '[Service]\nTimeoutStopSec=120\n')
        local = self.quad / 'gitea.container.d/20-local.conf'
        local.parent.mkdir()
        local.write_text('[Service]\nMemoryHigh=400M\n')

        self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.preflight_dropins, {
            gitea_name: gitea.read_text(), mysql_name: mysql.read_text(),
            'gitea.container.d/20-local.conf': local.read_text(),
        })
        self.assertEqual(self.manifest()['dropins'], [gitea_name, mysql_name])
        self.assertEqual((self.quad / gitea_name).read_bytes(), gitea.read_bytes())
        self.assertEqual((self.quad / mysql_name).read_bytes(), mysql.read_bytes())
        self.assertEqual(self.deploy(), 'noop')

        self.calls.clear()
        gitea.write_text('[Service]\nRestartSec=15\n')
        self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.calls, [('preflight',), ('daemon-reload',), ('restart', 'gitea.service')])
        self.assertEqual((self.quad / gitea_name).read_bytes(), gitea.read_bytes())

        (self.quad / gitea_name).write_text('[Service]\nRestartSec=30\n')
        self.calls.clear()
        self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.calls, [('preflight',), ('daemon-reload',), ('restart', 'gitea.service')])
        self.assertEqual((self.quad / gitea_name).read_bytes(), gitea.read_bytes())

        mysql.unlink()
        self.calls.clear()
        self.assertEqual(self.deploy(), 'success')
        self.assertEqual(self.calls, [('preflight',), ('daemon-reload',), ('restart', 'mysql-db.service')])
        self.assertNotIn(mysql_name, self.preflight_dropins)
        self.assertFalse((self.quad / mysql_name).exists())
        self.assertEqual(self.manifest()['dropins'], [gitea_name])
        self.assertTrue(local.is_file())
        self.assertEqual(self.deploy(), 'noop')

    def test_project_dropins_refuse_existing_unmanaged_file_and_unsafe_flags(self):
        self.desired = {'web.container': quadlet()}
        name = 'web.container.d/10-service.conf'
        source = self.project_dropin(name, '[Container]\nPodmanArgs=--memory=384m --name=other\n')
        with self.assertRaisesRegex(appctl.DeployError, 'Only --memory and --memory-swap'):
            self.deploy()
        self.assertEqual(self.calls, [])
        source.write_text('[Service]\nRestartSec=10\n')
        installed = self.quad / name
        installed.parent.mkdir()
        installed.write_bytes(source.read_bytes())
        with self.assertRaisesRegex(appctl.DeployError, 'Unmanaged drop-in'):
            self.deploy()
        self.assertEqual(installed.read_bytes(), source.read_bytes())
        self.assertFalse(self.manifest())
        self.assertEqual(self.calls, [])

    def test_project_dropins_restore_previous_files_after_live_validation_failure(self):
        self.desired = {'web.container': quadlet()}
        old_name = 'web.container.d/10-service.conf'
        new_name = 'web.container.d/20-service.conf'
        original = '[Service]\nRestartSec=10\n'
        old_source = self.project_dropin(old_name, original)
        self.deploy()
        old_source.unlink()
        new_source = self.project_dropin(new_name, '[Service]\nRestartSec=12\n')
        self.live_invalid.add('web.container')
        self.calls.clear()
        with self.assertRaisesRegex(appctl.DeployError, 'Quadlet generation failed'):
            self.deploy()
        self.assertEqual(self.preflight_dropins, {new_name: new_source.read_text()})
        self.assertEqual((self.quad / old_name).read_text(), original)
        self.assertFalse((self.quad / new_name).exists())
        self.assertEqual(self.calls, [('preflight',), ('daemon-reload',), ('daemon-reload',)])

        self.live_invalid.clear()
        self.assertEqual(self.deploy(), 'success')
        self.assertEqual((self.quad / new_name).read_bytes(), new_source.read_bytes())
        self.assertFalse((self.quad / old_name).exists())
        self.assertEqual(self.deploy(), 'noop')

    def test_removing_services_cleans_up_only_their_managed_dropins(self):
        self.desired = {'old.container': quadlet(), 'web.container': quadlet()}
        old_name = 'old.container.d/10-service.conf'
        web_name = 'web.container.d/10-service.conf'
        old_source = self.project_dropin(old_name, '[Service]\nRestartSec=10\n')
        web_source = self.project_dropin(web_name, '[Service]\nRestartSec=12\n')
        self.deploy()
        local = self.quad / 'old.container.d/20-local.conf'
        local.write_text('[Service]\nMemoryHigh=400M\n')

        self.desired.pop('old.container')
        self.assertEqual(self.deploy(), 'success')
        self.assertFalse((self.quad / old_name).exists())
        self.assertTrue(local.is_file())
        self.assertTrue(old_source.is_file())
        self.assertEqual(self.manifest()['dropins'], [web_name])

        self.remove('web')
        self.assertFalse((self.quad / web_name).exists())
        self.assertTrue(web_source.is_file())
        self.assertEqual(self.manifest()['dropins'], [])


class RuntimeReadTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        appctl.save(self.root / 'demo/manifest.json', {
            'files': {
                'worker.container': {'kind': 'container', 'unit': 'worker.service', 'resource': 'systemd-worker'},
                'api.container': {'kind': 'container', 'unit': 'api-custom.service', 'resource': 'api-container'},
                'cache.volume': {'kind': 'volume', 'unit': 'cache-volume.service', 'resource': 'systemd-cache'},
            },
            'named_volumes': [],
            'reload_pending': False,
        })

    def list_services(self, args, containers, units, *, interfaces=None, root=None):
        root = self.root if root is None else root
        podman = ('podman', 'ps', '--all', '--format', 'json')
        ip = ('ip', '-j', 'address', 'show')
        responses = {podman: containers, ip: interfaces}
        binaries = {'podman', 'systemctl'}
        if interfaces is not None:
            binaries.add('ip')
        with patch.object(appctl, 'ROOT', root), patch.object(appctl, 'QUAD', root / 'quadlet'), \
                patch.object(appctl, 'OUT', appctl.Output()), patch.object(appctl, 'configure'), \
                patch.object(appctl.shutil, 'which', side_effect=lambda name: name if name in binaries else None), \
                patch.object(appctl.time, 'time', return_value=10_000), \
                patch.object(appctl, 'run', side_effect=lambda *cmd: SimpleNamespace(stdout=json.dumps(responses[cmd]))) as run, \
                patch.object(appctl, 'unit_info', side_effect=units.__getitem__) as unit_info, \
                redirect_stdout(StringIO()) as stdout:
            self.assertEqual(appctl.main([*args, '--no-color']), 0)
        self.assertFalse((root / 'deploy.lock').exists())
        self.assertEqual(list(root.glob('*/history/*')), [])
        commands = [podman] if units else []
        if interfaces is not None:
            commands.append(ip)
        self.assertEqual([call.args for call in run.call_args_list], commands)
        return stdout.getvalue(), [call.args[0] for call in unit_info.call_args_list]

    def test_list_reports_all_managed_services_including_stopped_and_failed(self):
        appctl.save(self.root / 'alpha/manifest.json', {
            'files': {
                'web.container': {'kind': 'container', 'unit': 'web.service', 'resource': 'web-runtime'},
            },
            'named_volumes': [],
        })
        containers = [
            {'Names': ['web-runtime'], 'Labels': {'PODMAN_SYSTEMD_UNIT': 'web.service'}, 'State': 'exited',
             'StartedAt': 9990, 'Ports': [{'host_port': 8080, 'container_port': 80}]},
            {'Names': ['api-container'], 'Labels': {'PODMAN_SYSTEMD_UNIT': 'api-custom.service'}, 'State': 'running',
             'StartedAt': 6340,
             'Id': 'hidden-id', 'Image': 'hidden-image', 'Command': ['hidden-command']},
            {'Names': ['unmanaged'], 'Labels': None, 'State': 'running'},
        ]
        units = {
            'web.service': {'LoadState': 'loaded', 'SourcePath': str(self.root / 'quadlet/web.container'),
                            'ActiveState': 'failed', 'SubState': 'failed'},
            'api-custom.service': {'LoadState': 'loaded', 'SourcePath': str(self.root / 'quadlet/api.container'),
                                   'ActiveState': 'active', 'SubState': 'running'},
            'worker.service': {'LoadState': 'loaded', 'SourcePath': str(self.root / 'quadlet/worker.container'),
                               'ActiveState': 'inactive', 'SubState': 'dead'},
        }

        report, queried = self.list_services(['list'], containers, units)

        self.assertEqual(queried, ['web.service', 'api-custom.service', 'worker.service'])
        _, _, header, _, *rows = report.splitlines()
        self.assertEqual(header.split(), ['SERVICE', 'STATUS', 'UPTIME', 'PORTS'])
        self.assertEqual([line.split() for line in rows], [
            ['alpha/web', 'failed', '-', '-'],
            ['demo/api', 'up', '1h1m', '-'],
            ['demo/worker', 'down', '-', '-'],
        ])
        for value in ('hidden-id', 'hidden-image', 'hidden-command', 'unmanaged', 'cache.volume'):
            self.assertNotIn(value, report)

    def test_list_shows_only_selected_services_appnet_claims_even_when_stopped(self):
        path = self.root / 'demo/manifest.json'
        manifest = appctl.load_manifest(path)
        manifest['appnet_ports'] = {
            'tcp:18080': {'service': 'backend', 'file': 'api.container', 'target': 80},
            'udp:15353': {'service': 'backend', 'file': 'worker.container', 'target': 53},
        }
        appctl.save(path, manifest)
        report, _ = self.list_services(['ps', 'demo', 'api'], [], {'api-custom.service': {'LoadState': 'not-found'}})
        self.assertIn('18080->80/tcp (Appnet)', report)
        self.assertNotIn('15353', report)

    def test_list_and_ps_support_project_and_service_filters(self):
        units = {
            'api-custom.service': {'LoadState': 'not-found'},
            'worker.service': {'LoadState': 'not-found'},
        }
        report, queried = self.list_services(['list', 'demo'], [], units)
        self.assertEqual(queried, ['api-custom.service', 'worker.service'])
        self.assertRegex(report, r'demo/worker\s+missing\s+-\s+-')
        report, queried = self.list_services(['ps', 'demo', 'api'], [], units)
        self.assertEqual(queried, ['api-custom.service'])
        self.assertRegex(report, r'demo/api\s+missing\s+-\s+-')
        self.assertNotIn('demo/worker', report)
        self.assertEqual(self.list_services(['list', 'demo', 'api'], [], units)[0], report)

    def test_list_checks_container_and_unit_ownership(self):
        containers = [{'Names': ['api-container'], 'Labels': None, 'State': 'running',
                       'StartedAt': 5000, 'Ports': [{'host_port': 8080, 'container_port': 80}]}]
        units = {
            'api-custom.service': {'LoadState': 'loaded', 'SourcePath': str(self.root / 'foreign.container'),
                                   'ActiveState': 'active', 'SubState': 'running'},
        }
        report, _ = self.list_services(['ps', 'demo', 'api'], containers, units)
        self.assertRegex(report, r'demo/api\s+conflict\s+-\s+-')

    def test_list_shortens_repeated_project_names_and_labels_port_bindings(self):
        appctl.save(self.root / 'arena/manifest.json', {
            'files': {
                'arena-queue.container': {'kind': 'container', 'unit': 'arena-queue.service', 'resource': 'queue-runtime'},
            },
            'named_volumes': [],
        })
        containers = [{
            'Names': ['queue-runtime'],
            'Labels': {'PODMAN_SYSTEMD_UNIT': 'arena-queue.service'},
            'State': 'running',
            'StartedAt': 9990,
            'Ports': [
                {'host_ip': '', 'host_port': 8080, 'container_port': 8080, 'protocol': 'tcp'},
                {'host_ip': '::', 'host_port': 8080, 'container_port': 8080, 'protocol': 'tcp'},
                {'host_ip': '::1', 'host_port': 5353, 'container_port': 53, 'protocol': 'udp'},
                {'host_ip': '192.0.2.6', 'host_port': 8000, 'container_port': 80, 'range': 3, 'protocol': 'tcp'},
                {'host_ip': '2001:db8::2', 'host_port': 8443, 'container_port': 8443, 'protocol': 'tcp'},
                {'host_ip': '192.0.2.9', 'host_port': 443, 'container_port': 443, 'protocol': 'tcp'},
            ],
            'ExposedPorts': {'9999': ['tcp']},
        }]
        units = {'arena-queue.service': {
            'LoadState': 'loaded', 'SourcePath': str(self.root / 'quadlet/arena-queue.container'),
            'ActiveState': 'active', 'SubState': 'running',
        }}
        interfaces = [
            {'ifname': 'eth0', 'addr_info': [{'family': 'inet', 'local': '192.0.2.6'}]},
            {'ifname': 'eth1', 'addr_info': [{'family': 'inet6', 'local': '2001:db8:0:0::2'}]},
        ]

        report, _ = self.list_services(['ps', 'arena', 'arena-queue'], containers, units, interfaces=interfaces)

        self.assertIn('LIST  arena-queue', report)
        self.assertRegex(report, r'arena-queue\s+up\s+10s\s+all:8080, local:5353->53/udp, '
                                 r'eth0:8000-8002->80-82, eth1:8443, bound:443')
        for text in ('arena/arena-queue', '192.0.2.', '2001:db8', '::1', '9999'):
            self.assertNotIn(text, report)
        report, _ = self.list_services(['ps', 'arena', 'arena-queue'], containers, units)
        self.assertIn('bound:8000-8002->80-82', report)

    def test_list_with_no_state_does_not_create_it(self):
        missing = self.root / 'missing'
        report, queried = self.list_services(['ps'], [], {}, root=missing)
        self.assertIn('No deployed services', report)
        self.assertEqual(queried, [])
        self.assertFalse(missing.exists())

    def logs(self, *args, source=None, child_status=0, podman_available=False):
        source_args = ['--source', source] if source else []
        executable = 'podman' if source == 'podman' else 'journalctl'
        binaries = {executable}
        if podman_available:
            binaries.add('podman')
        history = self.root / 'demo/history'
        had_history = history.exists()
        with patch.object(appctl, 'ROOT', self.root), patch.object(appctl, 'OUT', appctl.Output()), \
                patch.object(appctl, 'configure'), patch.object(appctl.shutil, 'which', side_effect=lambda name: name if name in binaries else None) as which, \
                patch.object(appctl.subprocess, 'run', return_value=SimpleNamespace(returncode=child_status)) as child, \
                redirect_stdout(StringIO()) as stdout, redirect_stderr(StringIO()) as stderr:
            status = appctl.main(['logs', 'demo', *args, *source_args, '--no-color'])
        self.assertEqual(which.call_args_list[0].args, (executable,))
        child.assert_called_once()
        self.assertFalse((self.root / 'deploy.lock').exists())
        self.assertEqual(history.exists(), had_history)
        return status, child.call_args, stdout.getvalue(), stderr.getvalue()

    @staticmethod
    def container(container_id, unit, driver):
        return {'Id': container_id, 'Config': {'Labels': {'PODMAN_SYSTEMD_UNIT': unit}},
                'HostConfig': {'LogConfig': {'Type': driver}}}

    def test_project_logs_match_each_unit_and_container_as_a_pair(self):
        status, journal, *_ = self.logs()
        uid = f'_UID={os.getuid()}'
        self.assertEqual(status, 0)
        self.assertEqual(journal.args, ([
            'journalctl', '--no-pager', '--output=with-unit', '--lines=100', '--',
            uid, '_SYSTEMD_USER_UNIT=api-custom.service', 'CONTAINER_NAME=api-container',
            '+', uid, '_SYSTEMD_USER_UNIT=worker.service', 'CONTAINER_NAME=systemd-worker',
        ],))
        self.assertEqual(set(journal.kwargs), {'env'})
        self.assertEqual(journal.kwargs['env']['SYSTEMD_COLORS'], '0')

    def test_single_service_follow_uses_line_count_and_time_range(self):
        status, journal, *_ = self.logs('worker', '-f', '-n', '0', '--since', '1 hour ago')
        self.assertEqual(status, 0)
        self.assertEqual(journal.args, ([
            'journalctl', '--no-pager', '--output=with-unit', '--lines=0', '--follow',
            '--since=1 hour ago', '--', f'_UID={os.getuid()}',
            '_SYSTEMD_USER_UNIT=worker.service', 'CONTAINER_NAME=systemd-worker',
        ],))

    def test_journal_errors_and_interrupt_have_appctl_exit_codes(self):
        self.assertEqual(self.logs(child_status=2)[0], 1)
        self.assertEqual(self.logs('-f', child_status=-signal.SIGINT)[0], 130)

    def test_logs_show_existing_deploy_times_on_stderr_and_keep_stdout_for_logs(self):
        project = self.root / 'demo'
        appctl.save(project / 'state.json', {
            'api.container': {'deployed_at': '2026-11-20T08:00:00+00:00'},
            'worker.container': {'deployed_at': '2026-11-20T07:00:00+00:00'},
        })
        appctl.save(project / 'history/001.json', {
            'command': 'deploy', 'result': 'success', 'finished_at': '2026-11-20T09:00:00+00:00',
        })
        appctl.save(project / 'history/002.json', {
            'command': 'deploy', 'result': 'noop', 'finished_at': '2026-11-21T08:00:00+00:00',
        })
        api = self.container('a' * 64, 'api-custom.service', 'journald')
        worker = self.container('b' * 64, 'worker.service', 'journald')
        api['State'] = {'Running': True, 'StartedAt': '2026-11-21T07:50:00Z'}
        worker['State'] = {'Running': True, 'StartedAt': '2026-11-21T07:55:00Z'}
        containers = {'api-container': api, 'systemd-worker': worker}
        observed = datetime(2026, 11, 21, 8, 0, 0, tzinfo=timezone.utc).timestamp()
        with patch.object(appctl, 'inspect_container', side_effect=containers.get), \
                patch.object(appctl.time, 'time', return_value=observed):
            status, _, stdout, stderr = self.logs('api', podman_available=True)
        self.assertEqual(status, 0)
        self.assertEqual(stdout, '')
        self.assertIn('Project demo  |  Deployed (UTC) 2026-11-20 09:00:00  |  Uptime 5m', stderr)
        self.assertRegex(stderr, r'api\s+2026-11-20 08:00:00\s+10m')
        self.assertNotIn('worker', stderr)
        _, _, _, stderr = self.logs('api')
        self.assertIn('Project demo  |  Deployed (UTC) 2026-11-20 09:00:00  |  Uptime -', stderr)

    def test_podman_logs_use_verified_ids_and_native_options_for_mixed_drivers(self):
        ids = ['a' * 64, 'b' * 64]
        containers = {
            'api-container': self.container(ids[0], 'api-custom.service', 'k8s-file'),
            'systemd-worker': self.container(ids[1], 'worker.service', 'journald'),
        }
        with patch.object(appctl, 'inspect_container', side_effect=containers.get):
            status, child, *_ = self.logs('-f', '-n', '0', '--since', '30m', source='podman')
        self.assertEqual(status, 0)
        self.assertEqual(child.args, ([
            'podman', 'logs', '--names', '--timestamps', '--tail=0', '--follow', '--since=30m', '--', *ids,
        ],))

    def test_podman_logs_skip_services_with_no_stored_output(self):
        containers = {
            'api-container': self.container('a' * 64, 'api-custom.service', 'k8s-file'),
            'systemd-worker': self.container('b' * 64, 'worker.service', 'none'),
        }
        with patch.object(appctl, 'inspect_container', side_effect=containers.get):
            status, child, _, stderr = self.logs(source='podman')
        self.assertEqual(status, 0)
        self.assertEqual(child.args[0][-2:], ['--', 'a' * 64])
        self.assertIn('Skipping worker: the none log driver stores no output', stderr)

    def test_podman_logs_require_a_container_owned_by_the_selected_service(self):
        with patch.object(appctl, 'inspect_container', return_value=None):
            with self.assertRaisesRegex(appctl.DeployError, 'container api-container no longer exists'):
                self.logs('api', source='podman')
        unrelated = self.container('a' * 64, 'other.service', 'k8s-file')
        with patch.object(appctl, 'inspect_container', return_value=unrelated):
            with self.assertRaisesRegex(appctl.DeployError, 'unverified owner: api-container'):
                self.logs('api', source='podman')

    def test_logs_reject_negative_line_counts(self):
        with redirect_stderr(StringIO()) as stderr, self.assertRaises(SystemExit) as error:
            appctl.parse_args(['logs', 'demo', '--lines', '-1'])
        self.assertEqual(error.exception.code, 2)
        self.assertIn('--lines must be non-negative', stderr.getvalue())

    def stats(self, containers, *args, child_status=0):
        with patch.object(appctl, 'ROOT', self.root), patch.object(appctl, 'OUT', appctl.Output()), \
                patch.object(appctl, 'configure'), patch.object(appctl.shutil, 'which', return_value='/test/podman') as which, \
                patch.object(appctl, 'inspect_container', side_effect=containers.get), \
                patch.object(appctl.subprocess, 'run', return_value=SimpleNamespace(returncode=child_status)) as child, \
                redirect_stdout(StringIO()) as stdout, redirect_stderr(StringIO()) as stderr:
            status = appctl.main(['stats', 'demo', *args, '--no-color'])
        which.assert_called_once_with('podman')
        self.assertFalse((self.root / 'deploy.lock').exists())
        self.assertFalse((self.root / 'demo/history').exists())
        return status, [call.args[0] for call in child.call_args_list], stdout.getvalue(), stderr.getvalue()

    def running_containers(self):
        api = self.container('a' * 64, 'api-custom.service', 'journald')
        worker = self.container('b' * 64, 'worker.service', 'journald')
        for container in (api, worker):
            container['State'] = {'Running': True, 'Status': 'running'}
        return {'api-container': api, 'systemd-worker': worker}

    def test_project_stats_snapshot_targets_only_the_projects_running_containers(self):
        status, commands, _, _ = self.stats(self.running_containers(), '--no-stream')
        self.assertEqual(status, 0)
        self.assertEqual(commands, [['podman', 'stats', '--no-stream', '--no-reset', '--', 'a' * 64, 'b' * 64]])

    def test_single_service_stream_respects_interval_and_interrupt(self):
        status, commands, _, _ = self.stats(self.running_containers(), 'api', '-i', '2',
                                             child_status=-signal.SIGINT)
        self.assertEqual(status, 130)
        self.assertEqual(commands, [['podman', 'stats', '--no-reset', '--interval=2', '--', 'a' * 64]])

    def test_process_snapshots_show_states_and_group_rows_by_service(self):
        status, commands, report, _ = self.stats(self.running_containers(), '--processes')
        details = ['user', 'pid', 'ppid', 'state', 'pcpu', 'etime', 'args']
        self.assertEqual(status, 0)
        self.assertEqual(commands, [['podman', 'top', '--', container_id, *details]
                                    for container_id in ('a' * 64, 'b' * 64)])
        self.assertEqual(report.split(), ['api', 'worker'])

    def test_stats_reports_stopped_services_and_fails_when_none_remain(self):
        containers = self.running_containers()
        containers['api-container']['State'] = {'Running': False, 'Status': 'exited'}
        status, commands, _, warnings = self.stats(containers, '--no-stream')
        self.assertEqual(status, 0)
        self.assertEqual(commands, [['podman', 'stats', '--no-stream', '--no-reset', '--', 'b' * 64]])
        self.assertIn('Skipping api: container is exited', warnings)
        with self.assertRaisesRegex(appctl.DeployError, 'No running containers in demo'):
            self.stats(containers, 'api')


if __name__ == '__main__':
    unittest.main()
