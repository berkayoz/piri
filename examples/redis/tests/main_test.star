load("//lib/redis.star", "redis_conf")

def _container(res):
    return res.find(kind = "Deployment").spec.template.spec.containers[0]

def test_objects(t):
    res = t.render()
    t.eq(sorted(["%s/%s" % (o.kind, o.metadata.name) for o in res.objects()]), [
        "ConfigMap/redis",
        "Deployment/redis",
        "Service/redis",
    ])

def test_name_follows_release(t):
    res = t.render(name = "podinfo-redis", namespace = "apps")
    svc = res.find(kind = "Service")
    t.eq(svc.metadata.name, "podinfo-redis")
    t.eq(svc.metadata.namespace, "apps")
    t.eq(res.find(kind = "Deployment").spec.template.spec.volumes[1].configMap.name, "podinfo-redis")

def test_image_tag_defaults_to_app_version(t):
    t.eq(_container(t.render()).image, "docker.io/redis:" + t.package.app_version)

def test_config(t):
    conf = t.render(values = {
        "maxMemory": "32mb",
        "maxMemoryPolicy": "volatile-ttl",
        "extraConfig": ["timeout 300"],
    }).find(kind = "ConfigMap").data["redis.conf"]
    t.contains(conf, "maxmemory 32mb\n")
    t.contains(conf, "maxmemory-policy volatile-ttl\n")
    t.contains(conf, "save \"\"\n")
    t.true(conf.endswith("timeout 300\n"))

def test_config_change_rolls_pods(t):
    def checksum(values):
        return t.render(values = values).find(kind = "Deployment").spec.template.metadata.annotations["checksum/config"]

    t.ne(checksum({}), checksum({"maxMemory": "32mb"}))
    t.eq(checksum({}), checksum({"podAnnotations": {"a": "b"}}))

def test_service_port(t):
    svc = t.render(values = {"service": {"port": 6380}}).find(kind = "Service")
    t.eq(svc.spec.ports[0].port, 6380)
    t.eq(svc.spec.ports[0].targetPort, "redis")

def test_service_account(t):
    t.eq(t.render().find(kind = "Deployment").spec.template.spec.get("serviceAccountName"), None)
    pod = t.render(values = {"serviceAccountName": "podinfo"}).find(kind = "Deployment").spec.template.spec
    t.eq(pod.serviceAccountName, "podinfo")

def test_maxmemory_must_fit_limit(t):
    t.fails(lambda: t.render(values = {"maxMemory": "200mb"}), "above the container memory limit")

    # 128mb (Redis units, 1024-based) is exactly the 128Mi limit.
    t.eq(_container(t.render(values = {"maxMemory": "128mb"})).resources.limits["memory"], "128Mi")

def test_redis_conf_helper(t):
    v = struct(maxMemory = "1mb", maxMemoryPolicy = "noeviction", extraConfig = [])
    t.eq(redis_conf(v), "maxmemory 1mb\nmaxmemory-policy noeviction\nsave \"\"\nappendonly no\ndir /data\n")

def test_passes_policy(t):
    t.eq(t.policy(t.render()), [])
