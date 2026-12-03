load("@std//schema", "s")

_MEMORY_POLICIES = [
    "noeviction",
    "allkeys-lru",
    "allkeys-lfu",
    "allkeys-random",
    "volatile-lru",
    "volatile-lfu",
    "volatile-random",
    "volatile-ttl",
]

# Bytes per Redis memory unit: k/m/g are powers of 1000, kb/mb/gb powers of 1024.
# Longer suffixes come first, so "mb" is matched before "b".
_REDIS_UNITS = {
    "gb": 1024 * 1024 * 1024,
    "mb": 1024 * 1024,
    "kb": 1024,
    "g": 1000 * 1000 * 1000,
    "m": 1000 * 1000,
    "k": 1000,
    "b": 1,
}

schema = s.object(
    image = s.object(
        repository = s.string(
            default = "docker.io/redis",
            doc = "Redis image repository.",
        ),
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
        pullSecrets = s.list(
            s.k8s("core/v1", "LocalObjectReference"),
            default = [],
            doc = "Secrets for pulling the image from a private registry.",
        ),
    ),
    maxMemory = s.string(
        default = "64mb",
        pattern = "^[0-9]+(b|k|kb|m|mb|g|gb)?$",
        doc = (
            "Redis `maxmemory`, in Redis units (`64mb`, `1gb`). " +
            "Keep it below the container memory limit."
        ),
    ),
    maxMemoryPolicy = s.enum(
        default = "allkeys-lru",
        doc = "Redis `maxmemory-policy` (what to evict when maxMemory is reached).",
        *_MEMORY_POLICIES
    ),
    extraConfig = s.list(
        s.string(),
        default = [],
        doc = "Extra `redis.conf` lines, appended after the generated ones.",
    ),
    service = s.object(
        port = s.int(
            default = 6379,
            minimum = 1,
            maximum = 65535,
            doc = "Service port.",
        ),
    ),
    resources = s.k8s(
        "core/v1",
        "ResourceRequirements",
        default = {
            "requests": {"cpu": "100m", "memory": "32Mi"},
            "limits": {"cpu": "1000m", "memory": "128Mi"},
        },
    ),
    serviceAccountName = s.string(
        optional = True,
        format = "dns-label",
        doc = (
            "ServiceAccount the pod runs as. " +
            "Unset means the namespace's `default` account."
        ),
    ),
    podAnnotations = s.map(s.string(), default = {}, doc = "Extra pod annotations."),
    podSecurityContext = s.k8s(
        "core/v1",
        "PodSecurityContext",
        default = {
            "runAsNonRoot": True,
            "runAsUser": 999,
            "runAsGroup": 999,
            "fsGroup": 999,
            "seccompProfile": {"type": "RuntimeDefault"},
        },
        doc = (
            "Pod security context. " +
            "The default runs as the image's `redis` user (999)."
        ),
    ),
    securityContext = s.k8s(
        "core/v1",
        "SecurityContext",
        default = {
            "allowPrivilegeEscalation": False,
            "capabilities": {"drop": ["ALL"]},
            "readOnlyRootFilesystem": True,
        },
        doc = "Container security context.",
    ),
    nodeSelector = s.map(s.string(), default = {}),
    tolerations = s.list(s.k8s("core/v1", "Toleration"), default = []),
    affinity = s.k8s("core/v1", "Affinity", optional = True),
)

def validate(v: Values) -> list[Any]:
    errors: list[Any] = []

    limits = v.resources.get("limits", {}) if v.resources else {}
    limit = limits.get("memory")
    if limit and v.maxMemory != "0":
        if _redis_bytes(v.maxMemory) > quantity.parse(limit).value:
            message = "%s is above the container memory limit %s" % (v.maxMemory, limit)
            errors.append(s.error(".maxMemory", message))
    return errors

def _redis_bytes(memory: str) -> int:
    """memory, in Redis units (`64mb`, `1gb`, `100`), as a number of bytes."""
    for suffix, size in _REDIS_UNITS.items():
        if memory.endswith(suffix):
            return int(memory[:-len(suffix)]) * size
    return int(memory)
