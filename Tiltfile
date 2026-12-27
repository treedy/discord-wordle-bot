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
config.define_bool(
    'mock-discord',
    args=False,
    usage='Run a local mock Discord server in Kubernetes and point the bot at it',
)
config.define_string(
    'mock-discord-port',
    args=False,
    usage='Local port forwarded to mock-discord port 8081 when --mock-discord is enabled (default: 8081)',
)
config.define_string(
    'registry',
    args=False,
    usage='Target container registry (or registry/namespace) for the manual push-image task; falls back to IMAGE_REGISTRY',
)
config.define_string(
    'image-tag',
    args=False,
    usage='Override image tag for the manual push-image task (default: YYYY-MM-DD-<short-git-sha>); falls back to IMAGE_TAG',
)
cfg = config.parse()

config_file_explicit = 'config-file' in cfg
config_file = cfg.get('config-file', 'config.json')
skip_secret = cfg.get('skip-secret', False)
mock_discord = cfg.get('mock-discord', False)

registry_explicit = 'registry' in cfg
image_registry = cfg.get('registry', '') if registry_explicit else os.environ.get('IMAGE_REGISTRY', '')

image_tag_explicit = 'image-tag' in cfg
image_tag = cfg.get('image-tag', '') if image_tag_explicit else os.environ.get('IMAGE_TAG', '')

local_port_str = cfg.get('port', '8080')
if not local_port_str.isdigit() or int(local_port_str) < 1 or int(local_port_str) > 65535:
    fail('invalid --port %r: must be an integer between 1 and 65535' % local_port_str)
local_port = int(local_port_str)

mock_port_str = cfg.get('mock-discord-port', '8081')
if not mock_port_str.isdigit() or int(mock_port_str) < 1 or int(mock_port_str) > 65535:
    fail('invalid --mock-discord-port %r: must be an integer between 1 and 65535' % mock_port_str)
mock_discord_port = int(mock_port_str)

mock_default_token = 'mock-dev-bot-token'
mock_default_channel_id = '100000000000000001'

non_code_ignore = [
    '.git',
    '.gitignore',
    'Tiltfile',
    'k8s',
    'docs',
    'assets',
    'scripts',
    'README.md',
    'AGENTS.md',
    'GLOSSARY.md',
    'LICENSE',
    'config.json',
    'config.sample.json',
    'discord-wordle-bot',
    '/mock-discord',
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
    ignore=non_code_ignore + ['*_test.go', 'Dockerfile.mock-discord'],
)

# Apply the Kubernetes Deployment, Service, and SQLite PVC.
# k8s/cronjobs.yaml is intentionally excluded from local dev to avoid
# scheduled Discord posts while developing.
if mock_discord:
    deployment_docs = decode_yaml_stream(read_file('k8s/deployment.yaml'))
    for doc in deployment_docs:
        if doc and doc.get('kind') == 'Deployment' and doc.get('metadata', {}).get('name') == 'discord-wordle-bot-server':
            for container in doc['spec']['template']['spec']['containers']:
                if container.get('name') == 'discord-wordle-bot':
                    env = container.get('env', [])
                    env.append({
                        'name': 'DISCORD_API_BASE_URL',
                        'value': 'http://mock-discord:8081',
                    })
                    container['env'] = env
    k8s_yaml(encode_yaml_stream(deployment_docs))
else:
    k8s_yaml('k8s/deployment.yaml')

server_objects = [
    'discord-wordle-bot-db:PersistentVolumeClaim',
]
server_deps = []
mock_bot_token = mock_default_token
mock_channel_id = mock_default_channel_id

# Populate discord-wordle-bot-secret.
# When --mock-discord is enabled without an explicit --config-file, generate a
# self-contained mock config so real bot tokens are never mounted into mock dev.
if not skip_secret:
    if mock_discord and not config_file_explicit:
        mock_config = encode_json({
            'bot_token': 'Bot ' + mock_default_token,
            'channel_id': mock_default_channel_id,
            'starter_prompt': 'Enter your Wordle score here',
            'tracked_user_ids': [
                '123456789012345678',
                '234567890123456789',
                '345678901234567890',
            ],
            'timezone': 'America/New_York',
        })
        k8s_yaml(encode_yaml({
            'apiVersion': 'v1',
            'kind': 'Secret',
            'metadata': {
                'name': 'discord-wordle-bot-secret',
            },
            'type': 'Opaque',
            'stringData': {
                'config.json': mock_config,
            },
        }))
    else:
        watch_file(config_file)
        if os.path.exists(config_file):
            config_contents = str(read_file(config_file))
            if mock_discord:
                parsed_cfg = decode_json(config_contents)
                if parsed_cfg.get('bot_token'):
                    mock_bot_token = str(parsed_cfg['bot_token'])
                if parsed_cfg.get('channel_id'):
                    mock_channel_id = str(parsed_cfg['channel_id'])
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

if mock_discord:
    docker_build(
        'your-registry/mock-discord',
        '.',
        dockerfile='Dockerfile.mock-discord',
        ignore=non_code_ignore + ['*_test.go', 'Dockerfile', 'web'],
    )
    mock_docs = decode_yaml_stream(read_file('k8s/mock-discord.yaml'))
    for doc in mock_docs:
        if doc and doc.get('kind') == 'Deployment' and doc.get('metadata', {}).get('name') == 'mock-discord':
            for container in doc['spec']['template']['spec']['containers']:
                if container.get('name') == 'mock-discord':
                    for item in container.get('env', []):
                        if item.get('name') == 'MOCK_DISCORD_BOT_TOKEN':
                            item['value'] = mock_bot_token
                        elif item.get('name') == 'MOCK_DISCORD_CHANNEL_ID':
                            item['value'] = mock_channel_id
    k8s_yaml(encode_yaml_stream(mock_docs))
    k8s_resource(
        'mock-discord',
        port_forwards=['%d:8081' % mock_discord_port],
        links=[
            link('http://localhost:%d/_mock/state' % mock_discord_port, 'mock-state'),
            link('http://localhost:%d/healthz' % mock_discord_port, 'healthz'),
        ],
        labels=['mock'],
    )
    server_deps.append('mock-discord')

k8s_resource(
    'discord-wordle-bot-server',
    port_forwards=['%d:8080' % local_port],
    objects=server_objects,
    resource_deps=server_deps,
    links=[
        link('http://localhost:%d/' % local_port, 'admin-ui'),
        link('http://localhost:%d/healthz' % local_port, 'healthz'),
        link('http://localhost:%d/readyz' % local_port, 'readyz'),
        link('http://localhost:%d/users' % local_port, 'users'),
    ],
    labels=['server'],
)

# Run Go unit and integration tests locally on Go source or module changes.
local_resource(
    'go-test',
    cmd='go test ./...',
    deps=['.'],
    ignore=non_code_ignore + ['Dockerfile', '.dockerignore'],
    labels=['tests'],
)

# Manual task to build and push the discord-wordle-bot image to a configured registry.
# Validation happens inside scripts/push-image.sh when triggered, so normal `tilt up`
# dev loops do not fail when no registry is configured.
# Trigger from the Tilt UI or via: tilt trigger push-image
push_image_cmd = ['./scripts/push-image.sh']
if registry_explicit or image_registry.strip():
    push_image_cmd += ['--registry', image_registry]
if image_tag_explicit or image_tag.strip():
    push_image_cmd += ['--tag', image_tag]

local_resource(
    'push-image',
    cmd=push_image_cmd,
    auto_init=False,
    trigger_mode=TRIGGER_MODE_MANUAL,
    labels=['release'],
)

# Manual task to seed fake Tracked users and 45 days of Wordle stats into the
# running server pod's SQLite database (insert-only; preserves existing rows).
# Trigger from the Tilt UI or via: tilt trigger seed-db
local_resource(
    'seed-db',
    cmd=['./scripts/seed-db.sh'],
    auto_init=False,
    trigger_mode=TRIGGER_MODE_MANUAL,
    resource_deps=['discord-wordle-bot-server'],
    labels=['database'],
)

# Manual task to wipe all existing Tracked users, Submissions, and Reminders
# and reseed the fresh 45-day test dataset in the running server pod's SQLite database.
# Trigger from the Tilt UI or via: tilt trigger seed-db-reset
local_resource(
    'seed-db-reset',
    cmd=['./scripts/seed-db.sh', '--reset'],
    auto_init=False,
    trigger_mode=TRIGGER_MODE_MANUAL,
    resource_deps=['discord-wordle-bot-server'],
    labels=['database'],
)
