load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "ConfigMap", "Container", "Service", "ServiceAccount")
load("@std//checksum", "config_hash")
load("@std//images", image_ref = "format")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("@std//probes", http_probe = "http")
load("@std//security", "restricted_container_security_context", "restricted_pod_security_context")
load("//lib/redis.star", "redis_auth_secret_name", "redis_service_name")

def web_container(ctx):
    v = ctx.values
    env = [{"name": k, "value": val} for k, val in sorted(v.env.items())]
    if v.redis.enabled:
        env.append({"name": "REDIS_ADDR", "value": "%s:6379" % redis_service_name(ctx)})
        env.append({
            "name": "REDIS_PASSWORD",
            "valueFrom": {"secretKeyRef": {"name": redis_auth_secret_name(ctx), "key": "password"}},
        })
    return Container(
        name = "web",
        image = image_ref(v.image.repository, tag = v.image.tag or ctx.package.app_version),
        imagePullPolicy = v.image.pullPolicy,
        ports = [{"name": "http", "containerPort": 8080}],
        env = env,
        readinessProbe = http_probe("/healthz", "http", period = 5),
        livenessProbe = http_probe("/healthz", "http", initial_delay = 10),
        resources = v.resources,
        securityContext = restricted_container_security_context(),
        volumeMounts = [
            {"name": "config", "mountPath": "/etc/webapp", "readOnly": True},
            {"name": "tmp", "mountPath": "/tmp"},
        ],
    )

def web(ctx):
    v = ctx.values
    name = fullname(ctx)
    labels = standard_labels(ctx, component = "web")
    selector = selector_labels(ctx, component = "web")

    config = ConfigMap(
        metadata = {"name": name + "-config", "labels": labels},
        data = {"webapp.toml": ctx.files.read("files/webapp.toml")},
    )
    sa = ServiceAccount(
        metadata = {"name": name, "labels": labels},
        automountServiceAccountToken = False,
    )

    annotations = dict(v.podAnnotations)
    annotations["checksum/config"] = config_hash(config)

    deploy = Deployment(
        metadata = {"name": name, "labels": labels},
        spec = {
            "replicas": v.replicas,
            "selector": {"matchLabels": selector},
            "template": {
                "metadata": {"labels": labels, "annotations": annotations},
                "spec": {
                    "serviceAccountName": sa.metadata.name,
                    "securityContext": restricted_pod_security_context(run_as_user = 10001),
                    "containers": [web_container(ctx)],
                    "volumes": [
                        {"name": "config", "configMap": {"name": config.metadata.name}},
                        {"name": "tmp", "emptyDir": {}},
                    ],
                },
            },
        },
    )

    svc = Service(
        metadata = {"name": name, "labels": labels},
        spec = {
            "selector": selector,
            "ports": [{"name": "http", "port": 80, "targetPort": "http"}],
        },
    )
    return [sa, config, deploy, svc]
