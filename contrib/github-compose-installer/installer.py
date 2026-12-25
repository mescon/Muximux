#!/usr/bin/env python3
"""Optional Compose installer behind Muximux's admin-only Unix-socket proxy."""
import http.server
import http.client
import hashlib
import json
import os
import re
import shutil
import socket
import socketserver
import subprocess
import tempfile
import threading
import time
import uuid
from pathlib import Path
from urllib.parse import urlparse

import yaml

ROOT = Path(os.environ.get('MUXIMUX_INSTALL_ROOT', '/var/lib/muximux/github-apps'))
SOCKET = Path(os.environ.get('MUXIMUX_INSTALL_SOCKET', '/run/muximux-installer/installer.sock'))
# Docker host address reachable from the Muximux container. Set explicitly
# when the container runs on a user-defined network.
GATEWAY = os.environ.get('MUXIMUX_INSTALL_GATEWAY', '172.17.0.1')
COMPOSE_NAMES = {'compose.yaml', 'compose.yml', 'docker-compose.yaml', 'docker-compose.yml'}
COMPOSE_VAR = re.compile(r'(?<!\$)\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:\?|\?|:-|-|:\+|\+)([^}]*))?\}')
JOBS = {}
PLANS = {}
LOCK = threading.Lock()


class OverrideList(list):
    """Compose's !override replaces upstream port lists instead of merging."""


def represent_override(dumper, value):
    return dumper.represent_sequence('!override', value)


yaml.SafeDumper.add_representer(OverrideList, represent_override)


def github_url(raw):
    parsed = urlparse(raw.strip())
    if parsed.scheme != 'https' or parsed.netloc.lower() != 'github.com' or parsed.username or parsed.password or parsed.query or parsed.fragment:
        raise ValueError('Use an HTTPS github.com repository URL.')
    parts = parsed.path.strip('/').removesuffix('.git').split('/')
    if len(parts) != 2 or any(not re.fullmatch(r'[A-Za-z0-9_.-]+', part) or part in {'.', '..'} for part in parts):
        raise ValueError('Expected https://github.com/owner/repository.')
    return f'https://github.com/{parts[0]}/{parts[1]}.git', parts[1]


def run(args, cwd=None, timeout=90, env=None):
    done = subprocess.run(args, cwd=cwd, env=env, capture_output=True, text=True, timeout=timeout, check=False)
    if done.returncode:
        raise RuntimeError((done.stderr or done.stdout or 'Command failed.')[-1600:].strip())
    return done.stdout.strip()


def clone(url, destination):
    run(['git', '-c', 'protocol.file.allow=never', 'clone', '--depth', '1', '--single-branch', '--no-tags', url, str(destination)], timeout=90)
    return run(['git', '-C', str(destination), 'rev-parse', 'HEAD'])


def compose_files(repo):
    return sorted(str(path.relative_to(repo)) for path in repo.rglob('*')
                  if path.is_file() and path.name.lower() in COMPOSE_NAMES
                  and len(path.relative_to(repo).parts) <= 3
                  and path.resolve().is_relative_to(repo.resolve())
                  and '.git' not in path.parts)


def exposed_ports(dockerfile):
    """Read numeric TCP EXPOSE hints without executing Dockerfile instructions."""
    try:
        source = dockerfile.read_text(encoding='utf-8')
    except (OSError, UnicodeError):
        return []
    ports = []
    for line in source.splitlines():
        match = re.match(r'^\s*EXPOSE\s+(.+?)(?:\s*#.*)?$', line, re.IGNORECASE)
        if not match:
            continue
        for token in match.group(1).split():
            number, _, protocol = token.partition('/')
            if number.isdigit() and 1 <= int(number) <= 65535 and protocol.lower() in ('', 'tcp'):
                ports.append(f'{number}/tcp')
    return list(dict.fromkeys(ports))


def services_in(path, repo=None):
    try:
        data = yaml.safe_load(path.read_text(encoding='utf-8')) or {}
    except (yaml.YAMLError, UnicodeError) as exc:
        raise ValueError(f'Invalid Compose file: {exc}') from exc
    if not isinstance(data, dict) or not isinstance(data.get('services'), dict):
        raise ValueError('The file contains no Compose services.')
    result = []
    for name, service in data['services'].items():
        if not isinstance(service, dict):
            continue
        ports = []
        for port in service.get('ports') or []:
            if isinstance(port, str):
                ports.append(port)
            elif isinstance(port, int):
                ports.append(str(port))
            elif isinstance(port, dict):
                protocol = port.get('protocol', 'tcp')
                ports.append(f"{port.get('published', 'auto')}:{port.get('target', '?')}/{protocol}")
        for port in service.get('expose') or []:
            if isinstance(port, (str, int)):
                ports.append(str(port))
        build = service.get('build')
        if build and repo:
            context = build if isinstance(build, str) else build.get('context', '.') if isinstance(build, dict) else None
            filename = build.get('dockerfile', 'Dockerfile') if isinstance(build, dict) else 'Dockerfile'
            if isinstance(context, str) and isinstance(filename, str):
                dockerfile = (path.parent / context / filename).resolve()
                if dockerfile.is_file() and dockerfile.is_relative_to(repo.resolve()):
                    ports.extend(exposed_ports(dockerfile))
        ports = list(dict.fromkeys(ports))
        mounts = [str(mount) for mount in (service.get('volumes') or [])]
        warnings = []
        if service.get('privileged'):
            warnings.append('Privileged host access')
        if service.get('network_mode') == 'host':
            warnings.append('Uses host networking')
        if service.get('devices'):
            warnings.append('Physical device access')
        if service.get('cap_add'):
            warnings.append('Additional Linux capabilities')
        if any('/var/run/docker.sock' in mount for mount in mounts):
            warnings.append('Docker socket access')
        result.append({'name': name, 'image': str(service.get('image', 'build local')),
                       'ports': ports, 'build': bool(service.get('build')),
                       'volumes': mounts, 'warnings': warnings})
    return result


def env_file_paths(repo, compose):
    """Resolve Compose env_file references inside the cloned project only."""
    path = repo / compose
    data = yaml.safe_load(path.read_text(encoding='utf-8')) or {}
    result = []
    for service in (data.get('services') or {}).values():
        if not isinstance(service, dict):
            continue
        raw = service.get('env_file') or []
        for entry in raw if isinstance(raw, list) else [raw]:
            name = entry.get('path') if isinstance(entry, dict) else entry
            if not isinstance(name, str) or not name or '$' in name:
                raise ValueError('Dynamic or invalid env_file path; fix the Compose file before installation.')
            target = (path.parent / name).resolve()
            if not target.is_relative_to(repo.resolve()) or target.is_dir():
                raise ValueError(f'Environment file {name} is outside the repository.')
            result.append(target)
    return list(dict.fromkeys(result))


def env_hints(repo, compose):
    path = repo / compose
    source = path.read_text(encoding='utf-8')
    fields = {}
    for match in COMPOSE_VAR.finditer(source):
        key, operator, message = match.groups()
        required = operator in ('?', ':?')
        current = fields.setdefault(key, {'key': key, 'required': False, 'hint': '',
                                          'secret': bool(re.search(r'(SECRET|TOKEN|PASSWORD|PASSWD|API_KEY|PRIVATE_KEY)', key, re.I))})
        if required:
            current['required'] = True
            current['hint'] = (message or '').strip()[:180]
    for parent in (repo, path.parent):
        for filename in ('.env.example', '.env.sample', 'example.env'):
            candidate = parent / filename
            if not candidate.is_file() or not candidate.resolve().is_relative_to(repo.resolve()):
                continue
            for line in candidate.read_text(encoding='utf-8', errors='replace').splitlines():
                match = re.match(r'^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=', line)
                if match:
                    key = match.group(1)
                    fields.setdefault(key, {'key': key, 'required': False, 'hint': '',
                                            'secret': bool(re.search(r'(SECRET|TOKEN|PASSWORD|PASSWD|API_KEY|PRIVATE_KEY)', key, re.I))})
    locations = [repo / '.env', path.parent / '.env', *env_file_paths(repo, compose)]
    for field in fields.values():
        field['configured'] = existing_env_value(locations, field['key'], repo)
    return sorted(fields.values(), key=lambda field: (not field['required'], field['key']))[:80]


def existing_env_value(paths, key, repo=None):
    for path in paths:
        if path.is_symlink() or (repo and not path.resolve().is_relative_to(repo.resolve())) or not path.is_file():
            continue
        for line in path.read_text(encoding='utf-8', errors='replace').splitlines():
            match = re.match(r'^\s*(?:export\s+)?' + re.escape(key) + r'\s*=\s*(.*)$', line)
            if match and match.group(1).strip().strip('"\''):
                return True
    return False


def write_env(path, values):
    if path.is_symlink():
        raise ValueError(f'Environment file {path.name} is a symbolic link.')
    lines = path.read_text(encoding='utf-8').splitlines() if path.is_file() else []
    pending = dict(values)
    seen = set()
    result = []
    for line in lines:
        match = re.match(r'^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=', line)
        if match and match.group(1) in seen:
            continue
        if match and match.group(1) in pending:
            key = match.group(1)
            seen.add(key)
            result.append(f"{key}='{pending.pop(key).replace(chr(39), chr(92) + chr(39))}'")
        else:
            result.append(line)
    result.extend(f"{key}='{value.replace(chr(39), chr(92) + chr(39))}'" for key, value in pending.items())
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text('\n'.join(result) + '\n', encoding='utf-8')
    path.chmod(0o600)


def inspect(body):
    url, name = github_url(str(body.get('repository', '')))
    ROOT.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='.preview-', dir=ROOT) as tmp:
        repo = Path(tmp) / 'repo'
        commit = clone(url, repo)
        files = compose_files(repo)
        dockerfile = (repo / 'Dockerfile').is_file() and (repo / 'Dockerfile').resolve().is_relative_to(repo.resolve())
        if not files and not dockerfile:
            raise ValueError('No Compose file or root Dockerfile was found.')
        options = [{'file': f, 'services': services_in(repo / f, repo),
                    'variables': env_hints(repo, f),
                    'env_files': [str(path.relative_to(repo)) for path in env_file_paths(repo, f)]} for f in files]
        if dockerfile:
            options.append({'file': 'Dockerfile', 'services': [{'name': 'app', 'image': 'build local', 'ports': exposed_ports(repo / 'Dockerfile'), 'build': True, 'volumes': [], 'warnings': []}], 'variables': [], 'env_files': []})
        return {'repository': url, 'name': name, 'commit': commit, 'options': options}


def validate_env(raw):
    if not isinstance(raw, dict) or len(raw) > 80:
        raise ValueError('Invalid environment variables.')
    for key, value in raw.items():
        if not re.fullmatch(r'[A-Za-z_][A-Za-z0-9_]*', key) or not isinstance(value, str) or '\n' in value or '\r' in value:
            raise ValueError('An environment variable is invalid.')
    return raw


def request_details(body):
    url, _ = github_url(str(body.get('repository', '')))
    project = str(body.get('project', '')).strip().lower()
    if not re.fullmatch(r'[a-z][a-z0-9-]{1,48}', project):
        raise ValueError('Invalid installation name.')
    commit = str(body.get('commit', ''))
    if not re.fullmatch(r'[0-9a-f]{40}', commit):
        raise ValueError('Inspect the repository again.')
    selected = str(body.get('file', ''))
    service = str(body.get('service', ''))
    if not re.fullmatch(r'[A-Za-z0-9_.-]+', service):
        raise ValueError('Invalid service name.')
    app_name = str(body.get('app_name', '')).strip()
    if not app_name or len(app_name) > 80 or any(ord(char) < 32 for char in app_name):
        raise ValueError('Invalid app name.')
    try:
        internal_port = int(body.get('internal_port', 0))
    except (TypeError, ValueError) as exc:
        raise ValueError('Enter a valid internal HTTP port.') from exc
    if not 0 <= internal_port <= 65535:
        raise ValueError('Enter a valid internal HTTP port.')
    return {'repository': url, 'project': project, 'commit': commit, 'file': selected,
            'service': service, 'app_name': app_name, 'internal_port': internal_port,
            'environment': validate_env(body.get('environment', {}))}


def prepare_repo(repo, details):
    selected, service = details['file'], details['service']
    if selected == 'Dockerfile':
        dockerfile = repo / 'Dockerfile'
        if not dockerfile.is_file() or not dockerfile.resolve().is_relative_to(repo.resolve()) or service != 'app':
            raise ValueError('Dockerfile not found or invalid service.')
        compose = 'compose.muximux.generated.yaml'
        data = {'services': {'app': {'build': '.', 'restart': 'unless-stopped'}}}
        (repo / compose).write_text(yaml.safe_dump(data), encoding='utf-8')
    else:
        if selected not in compose_files(repo) or service not in {item['name'] for item in services_in(repo / selected, repo)}:
            raise ValueError('Compose file or service not found.')
        compose = selected
    if selected != 'Dockerfile':
        required = [item['key'] for item in env_hints(repo, compose) if item['required']]
        paths = [repo / '.env', (repo / compose).parent / '.env', *env_file_paths(repo, compose)]
        missing = [key for key in required if not details['environment'].get(key)
                   and not existing_env_value(paths, key, repo)]
        if missing:
            raise ValueError('Fill the required .env variables before checking compatibility: ' + ', '.join(missing))
        for path in env_file_paths(repo, compose):
            if not path.exists() and not details['environment']:
                raise ValueError(f'Missing {path.relative_to(repo)}. Enter environment variables in the form.')
    else:
        paths = [repo / '.env']
    if details['environment']:
        for path in dict.fromkeys(paths):
            if not path.resolve().is_relative_to(repo.resolve()):
                raise ValueError('Environment file is outside the repository.')
            write_env(path, details['environment'])
    return compose


def docker_bindings():
    ids = run(['docker', 'ps', '-q'], timeout=20).splitlines()
    if not ids:
        return []
    containers = json.loads(run(['docker', 'inspect', *ids], timeout=30))
    bindings = []
    for container in containers:
        for container_port, published in (container.get('HostConfig', {}).get('PortBindings') or {}).items():
            protocol = container_port.split('/')[-1]
            for entry in published or []:
                if str(entry.get('HostPort', '')).isdigit():
                    bindings.append((entry.get('HostIp') or '0.0.0.0', int(entry['HostPort']), protocol))
    return bindings


def overlaps(left, right):
    return left == right or left in {'', '0.0.0.0', '::'} or right in {'', '0.0.0.0', '::'}


def available(host, port, protocol, bindings, reserved):
    if any(p == port and proto == protocol and overlaps(host, ip) for ip, p, proto in bindings + reserved):
        return False
    family = socket.AF_INET6 if ':' in host else socket.AF_INET
    kind = socket.SOCK_DGRAM if protocol == 'udp' else socket.SOCK_STREAM
    with socket.socket(family, kind) as sock:
        try:
            sock.bind((host, port))
            return True
        except OSError:
            return False


def next_port(host, protocol, start, stop, bindings, reserved):
    for port in range(start, stop):
        if available(host, port, protocol, bindings, reserved):
            return port
    raise RuntimeError('No free host port is available for this deployment.')


def check_external(config):
    for kind, command in (('networks', 'network'), ('volumes', 'volume')):
        for key, item in (config.get(kind) or {}).items():
            if isinstance(item, dict) and item.get('external'):
                name = item.get('name') or key
                try:
                    run(['docker', command, 'inspect', name], timeout=15)
                except RuntimeError as exc:
                    raise ValueError(f'External {kind[:-1]} "{name}" does not exist on this host.') from exc
    existing = set(run(['docker', 'ps', '-a', '--format', '{{.Names}}'], timeout=20).splitlines())
    for service, item in (config.get('services') or {}).items():
        container_name = item.get('container_name') if isinstance(item, dict) else None
        if container_name in existing:
            raise ValueError(f'Container name "{container_name}" for {service} is already in use.')


def internal_port_candidates(repo, compose, selected, service):
    """Find TCP targets after Compose interpolation, then use source hints."""
    candidates = set()
    for entry in service.get('ports') or []:
        if (entry.get('protocol') or 'tcp').lower() != 'tcp':
            continue
        target = str(entry.get('target', ''))
        if target.isdigit() and 1 <= int(target) <= 65535:
            candidates.add(int(target))
    for entry in service.get('expose') or []:
        number, _, protocol = str(entry).partition('/')
        if number.isdigit() and 1 <= int(number) <= 65535 and protocol.lower() in ('', 'tcp'):
            candidates.add(int(number))
    if compose == 'compose.muximux.generated.yaml':
        source_ports = exposed_ports(repo / 'Dockerfile')
    else:
        source_path = repo / compose
        source_ports = next((item['ports'] for item in services_in(source_path, repo) if item['name'] == selected), []) if source_path.is_file() else []
    for entry in source_ports:
        number, _, protocol = str(entry).split(':')[-1].partition('/')
        if number.isdigit() and 1 <= int(number) <= 65535 and protocol.lower() in ('', 'tcp'):
            candidates.add(int(number))
    image = service.get('image')
    if image and not candidates:
        try:
            image_info = json.loads(run(['docker', 'image', 'inspect', image], timeout=10))
            for entry in (image_info[0].get('Config', {}).get('ExposedPorts') or {}):
                number, _, protocol = entry.partition('/')
                if number.isdigit() and 1 <= int(number) <= 65535 and protocol.lower() in ('', 'tcp'):
                    candidates.add(int(number))
        except (RuntimeError, ValueError, IndexError, KeyError):
            pass
    return sorted(candidates)


def build_plan(repo, details, compose):
    base = ['docker', 'compose', '-p', f"muxgit-{details['project']}", '-f', compose]
    config = json.loads(run(base + ['config', '--format', 'json'], cwd=repo, timeout=60))
    services = config.get('services') or {}
    selected = details['service']
    if selected not in services:
        raise ValueError('The selected service is not active in this Compose configuration.')
    if services[selected].get('network_mode') == 'host':
        raise ValueError('The selected service uses host networking and cannot be connected through an isolated port.')
    check_external(config)
    candidates = internal_port_candidates(repo, compose, selected, services[selected])
    if details['internal_port'] == 0:
        if len(candidates) == 1:
            details['internal_port'] = candidates[0]
        else:
            return {'needs_port': True, 'internal_port': 0, 'port_candidates': candidates,
                    'gateway_port': 0, 'plan_hash': '', 'changes': [],
                    'checks': ['Valid Compose', 'External resources checked', 'HTTP port not identified yet']}
    bindings = docker_bindings()
    reserved = [(GATEWAY, int(p.name.removeprefix('.mux-port-')), 'tcp')
                for p in ROOT.glob('*/.mux-port-*') if p.name.removeprefix('.mux-port-').isdigit()]
    gateway_port = next_port(GATEWAY, 'tcp', 18000, 19000, bindings, reserved)
    reserved.append((GATEWAY, gateway_port, 'tcp'))
    override = {'services': {}}
    changes = []
    for service, item in services.items():
        ports = [dict(entry) for entry in (item.get('ports') or [])]
        changed = False
        for entry in ports:
            published = entry.get('published')
            if published in (None, ''):
                continue
            if not str(published).isdigit():
                raise ValueError(f'Published port "{published}" for {service} needs manual configuration.')
            host = entry.get('host_ip') or '0.0.0.0'
            protocol = entry.get('protocol') or 'tcp'
            port = int(published)
            if not available(host, port, protocol, bindings, reserved):
                replacement = next_port(host, protocol, 20000, 30000, bindings, reserved)
                entry['published'] = str(replacement)
                changes.append({'service': service, 'from': f'{host}:{port}/{protocol}',
                                'to': f'{host}:{replacement}/{protocol}'})
                port = replacement
                changed = True
            reserved.append((host, port, protocol))
        if service == selected:
            ports.append({'target': details['internal_port'], 'published': str(gateway_port),
                          'host_ip': GATEWAY, 'protocol': 'tcp'})
            changed = True
        if changed:
            override['services'][service] = {'ports': OverrideList(ports)}
    plan_hash = plan_digest(details, gateway_port, changes)
    return {'plan_hash': plan_hash, 'gateway_port': gateway_port, 'changes': changes,
            'checks': ['Valid Compose', 'External resources found', 'Ports checked'],
            'internal_port': details['internal_port'], 'port_candidates': candidates,
            'needs_port': False, 'override': override}


def plan_digest(details, gateway_port, changes):
    digest_data = {key: details[key] for key in ('repository', 'project', 'commit', 'file', 'service', 'internal_port', 'environment')}
    digest_data.update({'gateway_port': gateway_port, 'changes': changes})
    return hashlib.sha256(json.dumps(digest_data, sort_keys=True).encode()).hexdigest()


def validate_approved_plan(repo, details, compose, plan):
    """Check the approved final bindings without selecting a different plan."""
    override_path = repo / 'compose.muximux.yaml'
    override_path.write_text(yaml.safe_dump(plan['override']), encoding='utf-8')
    cmd = ['docker', 'compose', '-p', f"muxgit-{details['project']}", '-f', compose, '-f', override_path.name]
    config = json.loads(run(cmd + ['config', '--format', 'json'], cwd=repo, timeout=60))
    check_external(config)
    bindings = docker_bindings()
    reserved = [(GATEWAY, int(p.name.removeprefix('.mux-port-')), 'tcp')
                for p in ROOT.glob('*/.mux-port-*') if p.name.removeprefix('.mux-port-').isdigit()]
    for service, item in (config.get('services') or {}).items():
        for entry in item.get('ports') or []:
            published = entry.get('published')
            if published in (None, ''):
                continue
            host = entry.get('host_ip') or '0.0.0.0'
            protocol = entry.get('protocol') or 'tcp'
            port = int(published)
            if not available(host, port, protocol, bindings, reserved):
                raise ValueError(f'Approved port {host}:{port}/{protocol} for {service} is busy. Run compatibility again.')
            reserved.append((host, port, protocol))


def preflight(body):
    details = request_details(body)
    ROOT.mkdir(parents=True, exist_ok=True)
    if (ROOT / details['project']).exists():
        raise ValueError('An installation with this name already exists.')
    with tempfile.TemporaryDirectory(prefix='.preflight-', dir=ROOT) as tmp:
        repo = Path(tmp) / 'repo'
        if clone(details['repository'], repo) != details['commit']:
            raise ValueError('The repository changed since inspection. Inspect it again.')
        compose = prepare_repo(repo, details)
        with LOCK:
            plan = build_plan(repo, details, compose)
            if plan.get('needs_port'):
                return plan
            now = time.monotonic()
            if len(PLANS) > 100:
                PLANS.clear()
            for key in [key for key, value in PLANS.items() if now - value['created'] >= 3600]:
                PLANS.pop(key, None)
            PLANS[plan['plan_hash']] = {'plan': plan, 'created': now}
        return {key: value for key, value in plan.items() if key != 'override'}


def web_response(host, port):
    """Probe with GET because many web apps reject HEAD."""
    connection = http.client.HTTPConnection(host, int(port), timeout=3)
    try:
        connection.request('GET', '/', headers={'Accept': 'text/html'})
        response = connection.getresponse()
        content_type = response.getheader('Content-Type', '').lower()
        location = response.getheader('Location', '')
        prefix = response.read(2048).lstrip().lower()
        if response.status >= 400:
            return 'error'
        if 'text/html' in content_type or 'application/xhtml+xml' in content_type or prefix.startswith((b'<!doctype html', b'<html')):
            return 'html'
        if 'application/json' in content_type or '+json' in content_type or prefix.startswith((b'{', b'[')):
            return 'json'
        if 300 <= response.status < 400 and location:
            return 'html'
        return 'other'
    except (OSError, TimeoutError, http.client.HTTPException):
        return 'unavailable'
    finally:
        connection.close()


def gateway_response(port, attempts=20):
    result = 'unavailable'
    for _ in range(attempts):
        result = web_response(GATEWAY, port)
        if result != 'unavailable':
            return result
        time.sleep(1)
    return result


def alternate_html_port(plan, service, gateway_port, selected_port):
    """Select another published target only when exactly one serves HTML."""
    candidates = set()
    entries = plan['override']['services'][service]['ports']
    for entry in entries:
        target, published = entry.get('target'), entry.get('published')
        host = entry.get('host_ip') or '0.0.0.0'
        if str(target) == str(selected_port) or str(published) == str(gateway_port):
            continue
        if entry.get('protocol', 'tcp') != 'tcp' or not str(published).isdigit() or not str(target).isdigit():
            continue
        if host in ('0.0.0.0', ''):
            host = '127.0.0.1'
        if ':' in host:
            continue
        if web_response(host, published) == 'html':
            candidates.add(int(target))
    return next(iter(candidates)) if len(candidates) == 1 else None


def deploy_worker(job_id, body):
    staging = ROOT / f'.install-{job_id}'
    try:
        details = request_details(body)
        if details['internal_port'] == 0:
            raise ValueError('Set the internal HTTP port before deployment.')
        if not re.fullmatch(r'[0-9a-f]{64}', str(body.get('plan_hash', ''))):
            raise ValueError('Run the compatibility check before deployment.')
        ROOT.mkdir(parents=True, exist_ok=True)
        destination = ROOT / details['project']
        if destination.exists():
            raise ValueError('An installation with this name already exists.')
        if clone(details['repository'], staging) != details['commit']:
            raise ValueError('The repository changed since inspection. Inspect it again.')
        compose = prepare_repo(staging, details)
        with LOCK:
            if destination.exists():
                raise ValueError('An installation with this name already exists.')
            cached = PLANS.get(body['plan_hash'])
            if not cached or time.monotonic() - cached['created'] >= 3600:
                raise ValueError('The compatibility check expired. Run it again.')
            plan = cached['plan']
            if plan_digest(details, plan['gateway_port'], plan['changes']) != body['plan_hash']:
                raise ValueError('Installation details changed. Run compatibility again.')
            validate_approved_plan(staging, details, compose, plan)
            port = plan['gateway_port']
            (staging / f'.mux-port-{port}').touch()
            staging.rename(destination)
            PLANS.pop(body['plan_hash'], None)
        (destination / '.muximux.json').write_text(json.dumps({'app_name': details['app_name'], 'service': details['service'], 'compose_file': compose}) + '\n', encoding='utf-8')
        cmd = ['docker', 'compose', '-p', f"muxgit-{details['project']}", '-f', compose, '-f', 'compose.muximux.yaml']
        run(cmd + ['config', '--quiet'], cwd=destination, timeout=45)
        run(cmd + ['up', '-d', '--build'], cwd=destination, timeout=1800)
        url = f'http://{GATEWAY}:{port}'
        ui_result = gateway_response(port)
        corrected_port = None
        if ui_result == 'json':
            corrected_port = alternate_html_port(plan, details['service'], port, details['internal_port'])
            if corrected_port is not None:
                plan['override']['services'][details['service']]['ports'][-1]['target'] = corrected_port
                (destination / 'compose.muximux.yaml').write_text(yaml.safe_dump(plan['override']), encoding='utf-8')
                run(cmd + ['config', '--quiet'], cwd=destination, timeout=45)
                run(cmd + ['up', '-d', '--no-build'], cwd=destination, timeout=180)
                ui_result = gateway_response(port)
        result = {'state': 'done', 'url': url, 'project': details['project'],
                  'service': details['service'], 'repository': details['repository'], 'commit': details['commit'],
                  'changes': plan['changes']}
        if corrected_port is not None and ui_result == 'html':
            result['ui_port_corrected'] = {'from': details['internal_port'], 'to': corrected_port}
        elif ui_result != 'html':
            result['warning'] = (f'The selected internal port did not serve an HTML web UI ({ui_result}). '
                                 f'The project remains installed at {url}; correct the gateway mapping before adding the app.')
        with LOCK:
            JOBS[job_id] = result
    except Exception as exc:
        with LOCK:
            JOBS[job_id] = {'state': 'error', 'error': str(exc)[:1600]}
    finally:
        if staging.exists():
            shutil.rmtree(staging)


def installations():
    """List only installations created by this helper."""
    result = []
    if not ROOT.is_dir():
        return result
    for path in ROOT.iterdir():
        if not path.is_dir() or path.name.startswith('.') or not (path / '.muximux.json').is_file():
            continue
        try:
            metadata = json.loads((path / '.muximux.json').read_text(encoding='utf-8'))
            markers = [item for item in path.glob('.mux-port-*') if item.name.removeprefix('.mux-port-').isdigit()]
            port = int(markers[0].name.removeprefix('.mux-port-')) if len(markers) == 1 else None
            result.append({'project': path.name, 'app_name': metadata.get('app_name', ''),
                           'service': metadata.get('service', ''),
                           'url': f'http://{GATEWAY}:{port}' if port else ''})
        except (OSError, ValueError, TypeError):
            continue
    return sorted(result, key=lambda item: item['project'])


def uninstall(project):
    """Stop a managed project and archive its checkout without deleting volumes."""
    if not re.fullmatch(r'[a-z][a-z0-9-]{1,48}', project):
        raise ValueError('Invalid installation name.')
    destination = ROOT / project
    if not destination.is_dir() or destination.is_symlink() or not (destination / '.muximux.json').is_file():
        raise ValueError('Managed installation not found.')
    metadata = json.loads((destination / '.muximux.json').read_text(encoding='utf-8'))
    compose = metadata.get('compose_file')
    if not compose:
        files = compose_files(destination)
        if (destination / 'compose.muximux.generated.yaml').is_file():
            files.append('compose.muximux.generated.yaml')
        if len(files) != 1:
            raise ValueError('The Compose file cannot be identified. Remove this project manually.')
        compose = files[0]
    if compose not in compose_files(destination) and compose != 'compose.muximux.generated.yaml':
        raise ValueError('Installation Compose file not found.')
    if compose == 'compose.muximux.generated.yaml' and not (destination / compose).is_file():
        raise ValueError('Installation Compose file not found.')
    if not (destination / 'compose.muximux.yaml').is_file():
        raise ValueError('Installation override not found.')
    with LOCK:
        cmd = ['docker', 'compose', '-p', f'muxgit-{project}', '-f', compose, '-f', 'compose.muximux.yaml']
        run(cmd + ['down', '--timeout', '15', '--remove-orphans'], cwd=destination, timeout=90)
        archive_root = ROOT / '.uninstalled'
        archive_root.mkdir(mode=0o700, exist_ok=True)
        archive = archive_root / f'{project}-{time.strftime("%Y%m%d-%H%M%S")}-{uuid.uuid4().hex[:8]}'
        destination.rename(archive)
    return {'project': project, 'archived': str(archive), 'volumes_preserved': True}


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def reply(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json; charset=utf-8')
        self.send_header('Cache-Control', 'no-store')
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path == '/health':
            return self.reply(200, {'ok': True})
        if self.path == '/installations':
            return self.reply(200, installations())
        match = re.fullmatch(r'/jobs/([0-9a-f]{32})', self.path)
        if match:
            with LOCK:
                job = JOBS.get(match.group(1))
            return self.reply(200 if job else 404, job or {'error': 'Job not found.'})
        self.reply(404, {'error': 'Not found.'})

    def do_POST(self):
        try:
            size = int(self.headers.get('Content-Length', '0'))
            if size < 1 or size > 20000:
                raise ValueError('Invalid request.')
            body = json.loads(self.rfile.read(size))
            if not isinstance(body, dict):
                raise ValueError('Invalid request.')
            if self.path == '/inspect':
                return self.reply(200, inspect(body))
            if self.path == '/preflight':
                return self.reply(200, preflight(body))
            if self.path == '/deploy':
                job_id = uuid.uuid4().hex
                with LOCK:
                    JOBS[job_id] = {'state': 'running'}
                threading.Thread(target=deploy_worker, args=(job_id, body), daemon=True).start()
                return self.reply(202, {'job_id': job_id})
            self.reply(404, {'error': 'Not found.'})
        except (ValueError, RuntimeError, subprocess.TimeoutExpired) as exc:
            self.reply(400, {'error': str(exc)[:1600]})
        except Exception:
            self.reply(500, {'error': 'Repository inspection failed.'})

    def do_DELETE(self):
        match = re.fullmatch(r'/installations/([a-z][a-z0-9-]{1,48})', self.path)
        if not match:
            return self.reply(404, {'error': 'Installation not found.'})
        try:
            self.reply(200, uninstall(match.group(1)))
        except (ValueError, RuntimeError, subprocess.TimeoutExpired) as exc:
            self.reply(400, {'error': str(exc)[:1600]})
        except Exception:
            self.reply(500, {'error': 'Failed to uninstall the project.'})


class UnixServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


if __name__ == '__main__':
    SOCKET.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    if SOCKET.exists():
        SOCKET.unlink()
    with UnixServer(str(SOCKET), Handler) as server:
        SOCKET.chmod(0o600)
        server.serve_forever()
