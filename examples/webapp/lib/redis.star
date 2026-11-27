"""A single-node Redis cache, written natively (no Helm chart)."""

load("@k8s//apps/v1", "StatefulSet")
load("@k8s//core/v1", "ConfigMap", "Service")
load("@std//checksum", "config_hash")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("@std//probes", exec_probe = "exec")
load("@std//secrets", "generated")
load("@std//security", "restricted_container_security_context", "restricted_pod_security_context")

def redis_service_name(ctx):
    return fullname(ctx, suffix = "redis")

def redis_auth_secret_name(ctx):
    return fullname(ctx, suffix = "redis-auth")

def redis(ctx):
    v = ctx.values.redis
    name = redis_service_name(ctx)
    labels = standard_labels(ctx, component = "redis")
    selector = selector_labels(ctx, component = "redis")

    auth = generated(
        redis_auth_secret_name(ctx),
        keys = {"password": {"length": 32, "charset": "alnum"}},
        labels = labels,
    )

    config = ConfigMap(
        metadata = {"name": name + "-config", "labels": labels},
        data = {"redis.conf": "\n".join([
            "maxmemory %s" % v.maxMemory,
            "maxmemory-policy allkeys-lru",
            "appendonly yes",
            "dir /data",
            "",
        ])},
    )

    pvc_spec = {
        "accessModes": ["ReadWriteOnce"],
        "resources": {"requests": {"storage": v.storage}},
    }
    if v.storageClassName:
        pvc_spec["storageClassName"] = v.storageClassName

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
                    "securityContext": restricted_pod_security_context(run_as_user = 999, fs_group = 999),
                    "containers": [{
                        "name": "redis",
                        "image": v.image,
                        "command": ["sh", "-c", "exec redis-server /etc/redis/redis.conf --requirepass \"$REDIS_PASSWORD\""],
                        "env": [{
                            "name": "REDIS_PASSWORD",
                            "valueFrom": {"secretKeyRef": {"name": auth.metadata.name, "key": "password"}},
                        }],
                        "ports": [{"name": "redis", "containerPort": 6379}],
                        "readinessProbe": exec_probe(["sh", "-c", "redis-cli -a \"$REDIS_PASSWORD\" ping | grep PONG"], period = 5),
                        "resources": {"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"memory": "256Mi"}},
                        "securityContext": restricted_container_security_context(),
                        "volumeMounts": [
                            {"name": "data", "mountPath": "/data"},
                            {"name": "config", "mountPath": "/etc/redis", "readOnly": True},
                        ],
                    }],
                    "volumes": [{"name": "config", "configMap": {"name": config.metadata.name}}],
                },
            },
            "volumeClaimTemplates": [{"metadata": {"name": "data"}, "spec": pvc_spec}],
        },
    )

    svc = Service(
        metadata = {"name": name, "labels": labels},
        spec = {
            "selector": selector,
            "ports": [{"name": "redis", "port": 6379, "targetPort": "redis"}],
        },
    )
    return [auth, config, sts, svc]
