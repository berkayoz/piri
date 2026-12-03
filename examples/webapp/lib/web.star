"""The web application: ServiceAccount, ConfigMap, Deployment and Service."""

load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "ConfigMap", "Container", "Service", "ServiceAccount")
load("@std//checksum", "config_hash")
load("@std//images", image_ref = "format")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("@std//probes", http_probe = "http")
load(
    "@std//security",
    "restricted_container_security_context",
    "restricted_pod_security_context",
)
load(
    "//lib/redis.star",
    "PASSWORD_KEY",
    "REDIS_PORT",
    "redis_auth_secret_name",
    "redis_service_name",
)

COMPONENT = "web"

PORT_NAME = "http"
CONTAINER_PORT = 8080
SERVICE_PORT = 80

# The UID of the image's webapp user (also used by the migration Job).
RUN_AS_USER = 10001

_CONFIG_FILE = "webapp.toml"
_HEALTH_PATH = "/healthz"

_CONFIG_VOLUME = "config"
_TMP_VOLUME = "tmp"

def _env(ctx: Ctx) -> list[Any]:
    v = ctx.values
    env: list[Any] = [
        {"name": name, "value": value}
        for name, value in sorted(v.env.items())
    ]
    if v.redis.enabled:
        address = "%s:%d" % (redis_service_name(ctx), REDIS_PORT)
        secret = {"name": redis_auth_secret_name(ctx), "key": PASSWORD_KEY}
        env.append({"name": "REDIS_ADDR", "value": address})
        env.append({"name": "REDIS_PASSWORD", "valueFrom": {"secretKeyRef": secret}})
    return env

def web_container(ctx: Ctx) -> Container:
    v = ctx.values
    tag = v.image.tag or ctx.package.app_version
    return Container(
        name = COMPONENT,
        image = image_ref(v.image.repository, tag = tag),
        imagePullPolicy = v.image.pullPolicy,
        env = _env(ctx),
        ports = [{"name": PORT_NAME, "containerPort": CONTAINER_PORT}],
        readinessProbe = http_probe(_HEALTH_PATH, PORT_NAME, period = 5),
        livenessProbe = http_probe(_HEALTH_PATH, PORT_NAME, initial_delay = 10),
        resources = v.resources,
        securityContext = restricted_container_security_context(),
        volumeMounts = [
            {"name": _CONFIG_VOLUME, "mountPath": "/etc/webapp", "readOnly": True},
            {"name": _TMP_VOLUME, "mountPath": "/tmp"},
        ],
    )

def web(ctx: Ctx) -> list[ServiceAccount | ConfigMap | Deployment | Service]:
    v = ctx.values
    name = fullname(ctx)
    labels = standard_labels(ctx, component = COMPONENT)
    selector = selector_labels(ctx, component = COMPONENT)

    config = ConfigMap(
        metadata = {"name": name + "-config", "labels": labels},
        data = {_CONFIG_FILE: ctx.files.read("files/" + _CONFIG_FILE)},
    )

    sa = ServiceAccount(
        metadata = {"name": name, "labels": labels},
        automountServiceAccountToken = False,
    )

    annotations = v.podAnnotations | {"checksum/config": config_hash(config)}

    pod_security_context = restricted_pod_security_context(run_as_user = RUN_AS_USER)
    deploy = Deployment(
        metadata = {"name": name, "labels": labels},
        spec = {
            "replicas": v.replicas,
            "selector": {"matchLabels": selector},
            "template": {
                "metadata": {"labels": labels, "annotations": annotations},
                "spec": {
                    "serviceAccountName": sa.metadata.name,
                    "securityContext": pod_security_context,
                    "containers": [web_container(ctx)],
                    "volumes": [
                        {
                            "name": _CONFIG_VOLUME,
                            "configMap": {"name": config.metadata.name},
                        },
                        {"name": _TMP_VOLUME, "emptyDir": {}},
                    ],
                },
            },
        },
    )

    svc = Service(
        metadata = {"name": name, "labels": labels},
        spec = {
            "selector": selector,
            "ports": [
                {"name": PORT_NAME, "port": SERVICE_PORT, "targetPort": PORT_NAME},
            ],
        },
    )

    return [sa, config, deploy, svc]
