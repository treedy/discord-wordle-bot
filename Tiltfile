# Tiltfile for local Kubernetes development of discord-wordle-bot.
# See https://tilt.dev/ for documentation.

config.define_string(
    'config-file',
    args=False,
    usage='Path to local config.json used to populate discord-wordle-bot-secret (default: config.json)',
)
config.define_bool(
    'skip-secret',
    args=False,
    usage='Skip managing discord-wordle-bot-secret (use an existing Secret in the cluster)',
)
config.define_string(
    'port',
    args=False,
    usage='Local port forwarded to the HTTP server container port 8080 (default: 8080)',
)
cfg = config.parse()

config_file_explicit = 'config-file' in cfg
config_file = cfg.get('config-file', 'config.json')
skip_secret = cfg.get('skip-secret', False)
local_port_str = cfg.get('port', '8080')
if not local_port_str.isdigit() or int(local_port_str) < 1 or int(local_port_str) > 65535:
    fail('invalid --port %r: must be an integer between 1 and 65535' % local_port_str)
local_port = int(local_port_str)

non_code_ignore = [
    '.git',
    '.gitignore',
    'Tiltfile',
    'k8s',
    'docs',
    'assets',
    'README.md',
    'AGENTS.md',
    'GLOSSARY.md',
    'LICENSE',
    'config.json',
    'config.sample.json',
    'discord-wordle-bot',
    '*.db',
    '*.db-shm',
    '*.db-wal',
    '.env',
]
is_local_config_file = (
    not config_file.startswith('/') and
    not config_file.startswith('\\') and
    not config_file.startswith('..') and
    ':' not in config_file
)
if is_local_config_file and config_file not in non_code_ignore:
    non_code_ignore.append(config_file)

# Build the bot image using the repository Dockerfile.
# Image name matches k8s/deployment.yaml (your-registry/discord-wordle-bot:latest).
docker_build(
    'your-registry/discord-wordle-bot',
    '.',
    dockerfile='Dockerfile',
    ignore=non_code_ignore + ['*_test.go'],
)

# Apply the Kubernetes Deployment, Service, and SQLite PVC.
# k8s/cronjobs.yaml is intentionally excluded from local dev to avoid
# scheduled Discord posts while developing.
k8s_yaml('k8s/deployment.yaml')

server_objects = [
    'discord-wordle-bot-db:PersistentVolumeClaim',
]

# Populate discord-wordle-bot-secret from local config.json when present.
if not skip_secret:
    watch_file(config_file)
    if os.path.exists(config_file):
        config_contents = str(read_file(config_file))
        k8s_yaml(encode_yaml({
            'apiVersion': 'v1',
            'kind': 'Secret',
            'metadata': {
                'name': 'discord-wordle-bot-secret',
            },
            'type': 'Opaque',
            'stringData': {
                'config.json': config_contents,
            },
        }))
    elif config_file_explicit:
        fail('Config file "%s" not found.' % config_file)
    else:
        warn((
            'Local config file "%s" not found; applying placeholder k8s/discord-wordle-bot-secret.yaml. ' +
            'Copy config.sample.json to %s and fill in bot_token and channel_id, or pass --skip-secret ' +
            'if discord-wordle-bot-secret already exists in your cluster.'
        ) % (config_file, config_file))
        k8s_yaml('k8s/discord-wordle-bot-secret.yaml')
    server_objects.append('discord-wordle-bot-secret:Secret')

k8s_resource(
    'discord-wordle-bot-server',
    port_forwards=['%d:8080' % local_port],
    objects=server_objects,
    links=[
        link('http://localhost:%d/' % local_port, 'admin-ui'),
        link('http://localhost:%d/healthz' % local_port, 'healthz'),
        link('http://localhost:%d/readyz' % local_port, 'readyz'),
        link('http://localhost:%d/users' % local_port, 'users'),
    ],
    labels=['server'],
)

# Run Go unit tests locally on Go source or module changes.
local_resource(
    'go-test',
    cmd='go test ./...',
    deps=['.'],
    ignore=non_code_ignore + ['Dockerfile', '.dockerignore'],
    labels=['tests'],
)
