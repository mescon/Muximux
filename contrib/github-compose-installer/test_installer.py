"""Focused offline tests for URL validation and port planning."""
import importlib.util
import json
import socketserver
import tempfile
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch

# Windows has no UnixStreamServer; tests exercise only the pure planning code.
if not hasattr(socketserver, 'UnixStreamServer'):
    socketserver.UnixStreamServer = socketserver.TCPServer
SPEC = importlib.util.spec_from_file_location('installer', Path(__file__).with_name('installer.py'))
installer = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(installer)


class InstallerTests(unittest.TestCase):
    def test_portless_preflight_checks_compose_then_auto_detects_expose(self):
        with tempfile.TemporaryDirectory() as temp:
            repo = Path(temp)
            compose = repo / 'compose.yaml'
            compose.write_text('services:\n  engine:\n    image: busybox:latest\n')
            details = {'repository': 'https://github.com/example/app.git', 'project': 'fixture-portless',
                       'commit': 'a' * 40, 'file': 'compose.yaml', 'service': 'engine',
                       'app_name': 'Fixture', 'internal_port': 0, 'environment': {}}
            config = {'services': {'engine': {'image': 'busybox:latest'}}}
            with patch.object(installer, 'ROOT', repo), patch.object(installer, 'check_external'), \
                 patch.object(installer, 'docker_bindings', return_value=[]), \
                 patch.object(installer, 'next_port', return_value=18001), \
                 patch.object(installer, 'run', side_effect=lambda args, **kwargs: json.dumps(config) if args[1] == 'compose' else '[]'):
                plan = installer.build_plan(repo, details, 'compose.yaml')
                self.assertTrue(plan['needs_port'])
                self.assertEqual(plan['internal_port'], 0)
                compose.write_text('services:\n  engine:\n    image: busybox:latest\n    expose:\n      - "3000"\n')
                config['services']['engine']['expose'] = ['3000/tcp']
                plan = installer.build_plan(repo, details, 'compose.yaml')
                self.assertFalse(plan['needs_port'])
                self.assertEqual(plan['internal_port'], 3000)
                self.assertEqual(details['internal_port'], 3000)

    def test_required_nested_env_file_is_prompted_and_written(self):
        with tempfile.TemporaryDirectory() as temp:
            repo = Path(temp)
            (repo / 'deploy').mkdir()
            (repo / 'compose.yaml').write_text('''services:
  engine:
    image: busybox
    env_file: deploy/.env
    environment:
      OUTFLARE_SECRET_KEY: ${OUTFLARE_SECRET_KEY:?set it in deploy/.env}
''')
            (repo / 'deploy' / '.env.example').write_text('OUTFLARE_SECRET_KEY=\n')
            hints = installer.env_hints(repo, 'compose.yaml')
            self.assertEqual(hints[0]['key'], 'OUTFLARE_SECRET_KEY')
            self.assertTrue(hints[0]['required'])
            self.assertTrue(hints[0]['secret'])
            details = {'file': 'compose.yaml', 'service': 'engine', 'environment': {}}
            with self.assertRaisesRegex(ValueError, 'OUTFLARE_SECRET_KEY'):
                installer.prepare_repo(repo, details)
            details['environment'] = {'OUTFLARE_SECRET_KEY': 'generated-secret'}
            self.assertEqual(installer.prepare_repo(repo, details), 'compose.yaml')
            self.assertTrue((repo / '.env').is_file())
            self.assertTrue((repo / 'deploy' / '.env').is_file())
            self.assertIn('generated-secret', (repo / 'deploy' / '.env').read_text())

    def test_inspection_includes_compose_and_dockerfile_port_hints(self):
        with tempfile.TemporaryDirectory() as temp:
            repo = Path(temp)
            (repo / 'frontend').mkdir()
            (repo / 'frontend' / 'Dockerfile').write_text('FROM nginx\nEXPOSE 5173 3000/tcp 9999/udp\n')
            compose = repo / 'compose.yaml'
            compose.write_text('services:\n  web:\n    build: ./frontend\n    ports:\n      - "8080:3000"\n      - 7000\n      - target: 8787\n        published: 8787\n        protocol: udp\n    expose:\n      - "9000"\n')
            service = installer.services_in(compose, repo)[0]
            self.assertEqual(service['ports'], ['8080:3000', '7000', '8787:8787/udp', '9000', '5173/tcp', '3000/tcp'])
            self.assertEqual(installer.exposed_ports(repo / 'frontend' / 'Dockerfile'), ['5173/tcp', '3000/tcp'])

    def test_github_url_rejects_other_hosts_and_extra_paths(self):
        for value in ('https://github.com.evil.test/a/b', 'http://github.com/a/b',
                      'https://github.com/a/b/tree/main', 'https://github.com/a/b?x=1'):
            with self.subTest(value=value), self.assertRaises(ValueError):
                installer.github_url(value)
        self.assertEqual(installer.github_url('https://github.com/example/app'),
                         ('https://github.com/example/app.git', 'app'))

    def test_conflicting_port_is_remapped(self):
        details = {'repository': 'https://github.com/example/app.git', 'project': 'example-app',
                   'commit': 'a' * 40, 'file': 'compose.yaml', 'service': 'web',
                   'internal_port': 8080, 'environment': {}}
        config = {'services': {'web': {'ports': [
            {'target': 8080, 'published': '8080', 'host_ip': '0.0.0.0', 'protocol': 'tcp'}]}}}
        def command(args, **_):
            if args[-3:] == ['config', '--format', 'json']:
                import json
                return json.dumps(config)
            return ''
        with patch.object(installer, 'run', side_effect=command), \
             patch.object(installer, 'docker_bindings', return_value=[('0.0.0.0', 8080, 'tcp')]), \
             patch.object(installer, 'available', side_effect=lambda host, port, *_: port not in (8080,)), \
             patch.object(installer, 'check_external'):
            plan = installer.build_plan(Path('.'), details, 'compose.yaml')
        self.assertEqual(plan['changes'][0]['from'], '0.0.0.0:8080/tcp')
        self.assertEqual(plan['changes'][0]['to'], '0.0.0.0:20000/tcp')
        ports = plan['override']['services']['web']['ports']
        self.assertEqual([entry['published'] for entry in ports], ['20000', '18000'])

    def test_approved_ports_remain_valid_when_original_port_becomes_free(self):
        details = {'project': 'example-app'}
        plan = {'override': {'services': {'web': {'ports': installer.OverrideList([
            {'target': 8080, 'published': '20000', 'host_ip': '0.0.0.0', 'protocol': 'tcp'},
            {'target': 8080, 'published': '18000', 'host_ip': installer.GATEWAY, 'protocol': 'tcp'},
        ])}}}}
        config = {'services': {'web': {'ports': plan['override']['services']['web']['ports']}}}
        with tempfile.TemporaryDirectory() as temp, \
             patch.object(installer, 'ROOT', Path(temp)), \
             patch.object(installer, 'run', return_value=json.dumps(config)), \
             patch.object(installer, 'docker_bindings', return_value=[]), \
             patch.object(installer, 'check_external'), \
             patch.object(installer, 'available', return_value=True) as available:
            installer.validate_approved_plan(Path(temp), details, 'compose.yaml', plan)
        self.assertEqual([call.args[1] for call in available.call_args_list], [20000, 18000])

    def test_approved_port_is_rejected_when_taken(self):
        details = {'project': 'example-app'}
        plan = {'override': {'services': {'web': {'ports': installer.OverrideList([
            {'target': 8080, 'published': '18000', 'host_ip': installer.GATEWAY, 'protocol': 'tcp'},
        ])}}}}
        config = {'services': {'web': {'ports': plan['override']['services']['web']['ports']}}}
        with tempfile.TemporaryDirectory() as temp, \
             patch.object(installer, 'ROOT', Path(temp)), \
             patch.object(installer, 'run', return_value=json.dumps(config)), \
             patch.object(installer, 'docker_bindings', return_value=[]), \
             patch.object(installer, 'check_external'), \
             patch.object(installer, 'available', return_value=False):
            with self.assertRaisesRegex(ValueError, '18000'):
                installer.validate_approved_plan(Path(temp), details, 'compose.yaml', plan)

    def test_json_endpoint_is_not_accepted_as_web_ui(self):
        response = MagicMock()
        response.status = 200
        response.getheader.return_value = 'application/json; charset=utf-8'
        response.read.return_value = b'{"name":"API"}'
        connection = MagicMock()
        connection.getresponse.return_value = response
        with patch.object(installer.http.client, 'HTTPConnection', return_value=connection):
            self.assertEqual(installer.web_response('localhost', 18000), 'json')
        response.getheader.return_value = 'text/html; charset=utf-8'
        response.read.return_value = b'<html><title>App</title></html>'
        with patch.object(installer.http.client, 'HTTPConnection', return_value=connection):
            self.assertEqual(installer.web_response('localhost', 18000), 'html')
        response.getheader.return_value = 'text/plain'
        response.read.return_value = b'OK'
        with patch.object(installer.http.client, 'HTTPConnection', return_value=connection):
            self.assertEqual(installer.web_response('localhost', 18000), 'other')

    def test_unique_alternate_html_port(self):
        plan = {'override': {'services': {'web': {'ports': [
            {'target': 3000, 'published': '3000', 'host_ip': '0.0.0.0'},
            {'target': 5173, 'published': '5173', 'host_ip': '0.0.0.0'},
            {'target': 3000, 'published': '18000', 'host_ip': installer.GATEWAY},
        ]}}}}
        with patch.object(installer, 'web_response', side_effect=lambda _, port: 'html' if str(port) == '5173' else 'json'):
            self.assertEqual(installer.alternate_html_port(plan, 'web', 18000, 3000), 5173)

    def test_uninstall_archives_managed_project_and_preserves_volumes(self):
        with tempfile.TemporaryDirectory() as temp, patch.object(installer, 'ROOT', Path(temp)):
            project = Path(temp) / 'demo-app'
            project.mkdir()
            (project / 'docker-compose.yml').write_text('services:\n  web:\n    image: nginx\n')
            (project / 'compose.muximux.yaml').write_text('services:\n  web: {}\n')
            (project / '.muximux.json').write_text(json.dumps({
                'app_name': 'Demo App', 'service': 'web', 'compose_file': 'docker-compose.yml'}))
            (project / '.mux-port-18000').touch()
            self.assertEqual(installer.installations()[0]['project'], 'demo-app')
            with patch.object(installer, 'run', return_value='') as run:
                result = installer.uninstall('demo-app')
            self.assertTrue(result['volumes_preserved'])
            self.assertFalse(project.exists())
            self.assertTrue(Path(result['archived']).is_dir())
            self.assertEqual(installer.installations(), [])
            self.assertIn('down', run.call_args.args[0])
            self.assertNotIn('-v', run.call_args.args[0])


if __name__ == '__main__':
    unittest.main()
