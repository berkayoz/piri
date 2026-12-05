"""A single-node Redis cache, written natively (no Helm chart): Secret, ConfigMap,
StatefulSet and Service."""

load("@k8s//apps/v1", "StatefulSet")
load("@k8s//core/v1", "ConfigMap", "Container", "Secret", "Service")
load("@std//checksum", "config_hash")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("@std//probes", exec_probe = "exec")
load("@std//secrets", "generated")
load(
    "@std//security",
    "restricted_container_security_context",
    "restricted_pod_security_context",
)

COMPONENT = "redis"

REDIS_PORT = 6379
PORT_NAME = "redis"

# The key of the generated password in the auth Secret.
PASSWORD_KEY = "password"

# redis-server and redis-cli read the password from this variable.
_PASSWORD_ENV = "REDIS_PASSWORD"

# The UID and GID of the image's redis user.
_REDIS_USER = 999

_CONFIG_DIR = "/etc/redis"
_CONFIG_FILE = "redis.conf"
_DATA_DIR = "/data"

_CONFIG_VOLUME = "config"
_DATA_VOLUME = "data"

def redis_service_name(ctx: Ctx) -> str:
    return fullname(ctx, suffix = COMPONENT)

def redis_auth_secret_name(ctx: Ctx) -> str:
    return fullname(ctx, suffix = COMPONENT + "-auth")

def _redis_conf(v: Values) -> str:
    lines = [
        "maxmemory %s" % v.redis.maxMemory,
        "maxmemory-policy allkeys-lru",
        "appendonly yes",
        "dir " + _DATA_DIR,
    ]
    return "\n".join(lines) + "\n"

def _container(ctx: Ctx, auth: Secret) -> Container:
    v = ctx.values
    server = "exec redis-server %s/%s --requirepass \"$%s\"" % (
        _CONFIG_DIR,
        _CONFIG_FILE,
        _PASSWORD_ENV,
    )
    ping = "redis-cli -a \"$%s\" ping | grep PONG" % _PASSWORD_ENV
    return Container(
        name = "redis",
        image = v.redis.image,
        command = ["sh", "-c", server],
        env = [
            {
                "name": _PASSWORD_ENV,
                "valueFrom": {
                    "secretKeyRef": {"name": auth.metadata.name, "key": PASSWORD_KEY},
                },
            },
        ],
        ports = [{"name": PORT_NAME, "containerPort": REDIS_PORT}],
        readinessProbe = exec_probe(["sh", "-c", ping], period = 5),
        resources = {
            "requests": {"cpu": "50m", "memory": "64Mi"},
            "limits": {"memory": "256Mi"},
        },
        securityContext = restricted_container_security_context(),
        volumeMounts = [
            {"name": _DATA_VOLUME, "mountPath": _DATA_DIR},
            {"name": _CONFIG_VOLUME, "mountPath": _CONFIG_DIR, "readOnly": True},
        ],
    )

def redis(ctx: Ctx) -> list[Secret | ConfigMap | StatefulSet | Service]:
    v = ctx.values
    name = redis_service_name(ctx)
    labels = standard_labels(ctx, component = COMPONENT)
    selector = selector_labels(ctx, component = COMPONENT)

    auth = generated(
        redis_auth_secret_name(ctx),
        keys = {PASSWORD_KEY: {"length": 32, "charset": "alnum"}},
        labels = labels,
    )

    config = ConfigMap(
        metadata = {"name": name + "-config", "labels": labels},
        data = {_CONFIG_FILE: _redis_conf(v)},
    )

    pod_security_context = restricted_pod_security_context(
        run_as_user = _REDIS_USER,
        fs_group = _REDIS_USER,
    )
    sts = StatefulSet(
        metadata = {"name": name, "labels": labels},
        spec = {
            "serviceName": name,
            "replicas": 1,
            "selector": {"matchLabels": selector},
            "template": {
                "metadata": {
                    "labels": labels,
                    "annotations": {"checksum/config": config_hash(config)},
                },
                "spec": {
                    "securityContext": pod_security_context,
                    "containers": [_container(ctx, auth)],
                    "volumes": [
                        {
                            "name": _CONFIG_VOLUME,
                            "configMap": {"name": config.metadata.name},
                        },
                    ],
                },
            },
            "volumeClaimTemplates": [
                {
                    "metadata": {"name": _DATA_VOLUME},
                    "spec": {
                        "accessModes": ["ReadWriteOnce"],
                        "storageClassName": v.redis.storageClassName,
                        "resources": {"requests": {"storage": v.redis.storage}},
                    },
                },
            ],
        },
    )

    svc = Service(
        metadata = {"name": name, "labels": labels},
        spec = {
            "selector": selector,
            "ports": [
                {"name": PORT_NAME, "port": REDIS_PORT, "targetPort": PORT_NAME},
            ],
        },
    )

    return [auth, config, sts, svc]
