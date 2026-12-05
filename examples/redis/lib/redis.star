"""An in-memory Redis cache: ConfigMap, Deployment and Service."""

load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "ConfigMap", "ContainerDict", "PodSpecDict", "Service")
load("@std//checksum", "config_hash")
load("@std//images", image_ref = "format")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("@std//probes", exec_probe = "exec", tcp_probe = "tcp")

PORT_NAME = "redis"

# The port redis-server listens on (the image's default).
CONTAINER_PORT = 6379

CONFIG_FILE = "redis.conf"
CONFIG_DIR = "/redis-master"

# The image's data directory. It is an emptyDir, so the root filesystem can be
# read-only.
DATA_DIR = "/data"

DATA_VOLUME = "data"
CONFIG_VOLUME = "config"

def redis_conf(v: Any) -> str:
    """The redis.conf contents: a bounded cache with no persistence."""
    lines = [
        "maxmemory %s" % v.maxMemory,
        "maxmemory-policy %s" % v.maxMemoryPolicy,
        "save \"\"",
        "appendonly no",
        "dir " + DATA_DIR,
    ]
    lines.extend(v.extraConfig)
    return "\n".join(lines) + "\n"

def _container(ctx: Ctx) -> ContainerDict:
    v = ctx.values
    tag = v.image.tag or ctx.package.app_version
    return {
        "name": "redis",
        "image": image_ref(v.image.repository, tag = tag),
        "imagePullPolicy": v.image.pullPolicy,
        "command": ["redis-server", CONFIG_DIR + "/" + CONFIG_FILE],
        "ports": [
            {"name": PORT_NAME, "containerPort": CONTAINER_PORT, "protocol": "TCP"},
        ],
        "livenessProbe": tcp_probe(PORT_NAME, initial_delay = 5, timeout = 5),
        "readinessProbe": exec_probe(
            ["redis-cli", "ping"],
            initial_delay = 5,
            timeout = 5,
        ),
        "resources": v.resources,
        "securityContext": v.securityContext,
        "volumeMounts": [
            {"name": DATA_VOLUME, "mountPath": DATA_DIR},
            {"name": CONFIG_VOLUME, "mountPath": CONFIG_DIR, "readOnly": True},
        ],
    }

def _pod_spec(ctx: Ctx, config: ConfigMap) -> PodSpecDict:
    v = ctx.values
    return {
        "automountServiceAccountToken": False,
        "serviceAccountName": v.serviceAccountName,
        "imagePullSecrets": v.image.pullSecrets or None,
        "securityContext": v.podSecurityContext,
        "nodeSelector": v.nodeSelector or None,
        "tolerations": v.tolerations or None,
        "affinity": v.affinity,
        "containers": [_container(ctx)],
        "volumes": [
            {"name": DATA_VOLUME, "emptyDir": {}},
            {
                "name": CONFIG_VOLUME,
                "configMap": {
                    "name": config.metadata.name,
                    "items": [{"key": CONFIG_FILE, "path": CONFIG_FILE}],
                },
            },
        ],
    }

def redis(ctx: Ctx) -> list[ConfigMap | Deployment | Service]:
    v = ctx.values
    name = fullname(ctx)
    labels = standard_labels(ctx)
    selector = selector_labels(ctx)

    config = ConfigMap(
        metadata = {"name": name, "labels": labels},
        data = {CONFIG_FILE: redis_conf(v)},
    )

    annotations = v.podAnnotations | {"checksum/config": config_hash(config)}

    deploy = Deployment(
        metadata = {"name": name, "labels": labels},
        spec = {
            # One pod with an emptyDir: never run two side by side.
            "replicas": 1,
            "strategy": {"type": "Recreate"},
            "selector": {"matchLabels": selector},
            "template": {
                "metadata": {"labels": labels, "annotations": annotations},
                "spec": _pod_spec(ctx, config),
            },
        },
    )

    svc = Service(
        metadata = {"name": name, "labels": labels},
        spec = {
            "type": "ClusterIP",
            "selector": selector,
            "ports": [
                {
                    "name": PORT_NAME,
                    "port": v.service.port,
                    "protocol": "TCP",
                    "targetPort": PORT_NAME,
                    "appProtocol": "redis",
                },
            ],
        },
    )

    return [config, deploy, svc]
