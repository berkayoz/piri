load("@std//schema", "s")

schema = s.object(
    replicas = s.int(default = 2, minimum = 0, doc = "Number of web pods."),
    image = s.object(
        repository = s.string(default = "ghcr.io/example/webapp"),
        tag = s.string(
            default = "",
            doc = "Image tag. Empty means the package appVersion.",
        ),
        pullPolicy = s.enum(
            "Always",
            "IfNotPresent",
            "Never",
            default = "IfNotPresent",
        ),
    ),
    env = s.map(
        s.string(),
        default = {},
        doc = "Extra environment variables for the web container.",
    ),
    resources = s.k8s(
        "core/v1",
        "ResourceRequirements",
        default = {
            "requests": {"cpu": "100m", "memory": "128Mi"},
            "limits": {"memory": "256Mi"},
        },
    ),
    podAnnotations = s.map(s.string(), default = {}),
    ingress = s.object(
        enabled = s.bool(default = False),
        className = s.string(optional = True),
        host = s.string(optional = True, format = "hostname"),
        tls = s.bool(default = True),
    ),
    migrations = s.object(
        enabled = s.bool(
            default = True,
            doc = "Run database migrations before each install/upgrade.",
        ),
        command = s.list(s.string(), default = ["webapp", "migrate"]),
    ),
    redis = s.object(
        enabled = s.bool(default = True),
        image = s.string(default = "redis:7.4-alpine"),
        storage = s.string(default = "1Gi", format = "quantity"),
        storageClassName = s.string(optional = True),
        maxMemory = s.string(default = "200mb", doc = "Redis maxmemory setting."),
    ),
)

def validate(v: Values) -> list[Any]:
    errors: list[Any] = []

    if v.ingress.enabled and not v.ingress.host:
        errors.append(s.error(".ingress.host", "required when ingress.enabled is true"))

    if v.replicas > 1 and not v.redis.enabled:
        message = "more than one replica needs Redis for shared sessions"
        errors.append(s.error(".redis.enabled", message))

    return errors
