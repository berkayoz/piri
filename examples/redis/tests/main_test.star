load("//lib/redis.star", "redis_conf")

def _inventory(res):
    return sorted(["%s/%s" % (o.kind, o.metadata.name) for o in res.objects()])

def _deploy(res):
    return res.find(kind = "Deployment")

def _pod(res):
    return _deploy(res).spec.template.spec

def _container(res):
    return _pod(res).containers[0]

def _redis_conf(res):
    return res.find(kind = "ConfigMap").data["redis.conf"]

def test_objects(t):
    expected = [
        "ConfigMap/redis",
        "Deployment/redis",
        "Service/redis",
    ]
    t.eq(_inventory(t.render()), expected)

def test_name_follows_release(t):
    res = t.render(name = "podinfo-redis", namespace = "apps")
    svc = res.find(kind = "Service")
    t.eq(svc.metadata.name, "podinfo-redis")
    t.eq(svc.metadata.namespace, "apps")
    t.eq(_pod(res).volumes[1].configMap.name, "podinfo-redis")

def test_image_tag_defaults_to_app_version(t):
    t.eq(_container(t.render()).image, "docker.io/redis:" + t.package.app_version)

def test_config(t):
    values = {
        "maxMemory": "32mb",
        "maxMemoryPolicy": "volatile-ttl",
        "extraConfig": ["timeout 300"],
    }
    conf = _redis_conf(t.render(values = values))
    t.contains(conf, "maxmemory 32mb\n")
    t.contains(conf, "maxmemory-policy volatile-ttl\n")
    t.contains(conf, "save \"\"\n")
    t.true(conf.endswith("timeout 300\n"))

def test_config_change_rolls_pods(t):
    def checksum(values):
        template = _deploy(t.render(values = values)).spec.template
        return template.metadata.annotations["checksum/config"]

    t.ne(checksum({}), checksum({"maxMemory": "32mb"}))
    t.eq(checksum({}), checksum({"podAnnotations": {"a": "b"}}))

def test_service_port(t):
    svc = t.render(values = {"service": {"port": 6380}}).find(kind = "Service")
    t.eq(svc.spec.ports[0].port, 6380)
    t.eq(svc.spec.ports[0].targetPort, "redis")

def test_service_account(t):
    t.eq(_pod(t.render()).get("serviceAccountName"), None)
    pod = _pod(t.render(values = {"serviceAccountName": "podinfo"}))
    t.eq(pod.serviceAccountName, "podinfo")

def test_maxmemory_must_fit_limit(t):
    t.fails(
        lambda: t.render(values = {"maxMemory": "200mb"}),
        "above the container memory limit",
    )

    # 128mb (Redis units, 1024-based) is exactly the 128Mi limit.
    container = _container(t.render(values = {"maxMemory": "128mb"}))
    t.eq(container.resources.limits["memory"], "128Mi")

def test_redis_conf_helper(t):
    v = struct(maxMemory = "1mb", maxMemoryPolicy = "noeviction", extraConfig = [])
    lines = [
        "maxmemory 1mb",
        "maxmemory-policy noeviction",
        "save \"\"",
        "appendonly no",
        "dir /data",
    ]
    expected = "\n".join(lines) + "\n"
    t.eq(redis_conf(v), expected)

def test_passes_policy(t):
    t.eq(t.policy(t.render()), [])
