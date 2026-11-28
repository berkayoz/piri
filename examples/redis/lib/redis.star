"""An in-memory Redis cache: ConfigMap, Deployment and Service."""

load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "ConfigMap", "Service")
load("@std//checksum", "config_hash")
load("@std//images", image_ref = "format")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("@std//probes", exec_probe = "exec", tcp_probe = "tcp")

def redis_conf(v):
    """The redis.conf contents: a bounded cache with no persistence."""
    lines = [
        "maxmemory %s" % v.maxMemory,
        "maxmemory-policy %s" % v.maxMemoryPolicy,
        "save \"\"",
        "appendonly no",
        "dir /data",
    ]
    lines.extend(v.extraConfig)
    return "\n".join(lines) + "\n"

def redis(ctx):
    v = ctx.values
    name = fullname(ctx)
    labels = standard_labels(ctx)
    selector = selector_labels(ctx)

    config = ConfigMap(
        metadata = {"name": name, "labels": labels},
        data = {"redis.conf": redis_conf(v)},
    )

    annotations = dict(v.podAnnotations)
    annotations["checksum/config"] = config_hash(config)

    pod = {
        "automountServiceAccountToken": False,
        "securityContext": v.podSecurityContext,
        "containers": [{
            "name": "redis",
            "image": image_ref(v.image.repository, tag = v.image.tag or ctx.package.app_version),
            "imagePullPolicy": v.image.pullPolicy,
            "command": ["redis-server", "/redis-master/redis.conf"],
            "ports": [{"name": "redis", "containerPort": 6379, "protocol": "TCP"}],
            "livenessProbe": tcp_probe("redis", initial_delay = 5, timeout = 5),
            "readinessProbe": exec_probe(["redis-cli", "ping"], initial_delay = 5, timeout = 5),
            "resources": v.resources,
            "securityContext": v.securityContext,
            "volumeMounts": [
                {"name": "data", "mountPath": "/data"},
                {"name": "config", "mountPath": "/redis-master", "readOnly": True},
            ],
        }],
        "volumes": [
            {"name": "data", "emptyDir": {}},
            {"name": "config", "configMap": {
                "name": config.metadata.name,
                "items": [{"key": "redis.conf", "path": "redis.conf"}],
            }},
        ],
    }
    if v.serviceAccountName:
        pod["serviceAccountName"] = v.serviceAccountName
    if v.image.pullSecrets:
        pod["imagePullSecrets"] = v.image.pullSecrets
    if v.nodeSelector:
        pod["nodeSelector"] = v.nodeSelector
    if v.tolerations:
        pod["tolerations"] = v.tolerations
    if v.affinity:
        pod["affinity"] = v.affinity

    deploy = Deployment(
        metadata = {"name": name, "labels": labels},
        spec = {
            # One pod with an emptyDir: never run two side by side.
            "replicas": 1,
            "strategy": {"type": "Recreate"},
            "selector": {"matchLabels": selector},
            "template": {
                "metadata": {"labels": labels, "annotations": annotations},
                "spec": pod,
            },
        },
    )

    svc = Service(
        metadata = {"name": name, "labels": labels},
        spec = {
            "type": "ClusterIP",
            "selector": selector,
            "ports": [{
                "name": "redis",
                "port": v.service.port,
                "protocol": "TCP",
                "targetPort": "redis",
                "appProtocol": "redis",
            }],
        },
    )
    return [config, deploy, svc]
