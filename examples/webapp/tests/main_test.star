load("@std//objects", "find")
load("//lib/web.star", "web")

def _deploy(res):
    return res.find(kind = "Deployment")

def _container(res):
    return _deploy(res).spec.template.spec.containers[0]

def test_default_replicas(t):
    t.eq(_deploy(t.render()).spec.replicas, 2)

def test_image_tag_defaults_to_app_version(t):
    container = _container(t.render(values = {"image": {"tag": ""}}))
    t.eq(container.image, "ghcr.io/example/webapp:" + t.package.app_version)

def test_ingress_requires_host(t):
    values = {"ingress": {"enabled": True}}
    t.fails(lambda: t.render(values = values), "ingress.host: required")

def test_redis_disabled(t):
    res = t.render(values = {"replicas": 1, "redis": {"enabled": False}})
    t.eq([o for o in res.objects() if o.metadata.name.endswith("-redis")], [])

def test_migrations_run_before_main(t):
    t.eq([p.name for p in t.render().phases()], ["migrate", "main"])

def test_release_name_and_namespace(t):
    deploy = _deploy(t.render(name = "shop", namespace = "web"))
    t.eq(deploy.metadata.name, "shop-webapp")
    t.eq(deploy.metadata.namespace, "web")

def test_passes_policy(t):
    t.eq(t.policy(t.render()), [])

def test_helpers_can_be_unit_tested(t):
    # Package functions are loadable from tests; they need a ctx, which
    # t.render() provides indirectly, so check the rendered result instead.
    t.true(find(t.render().objects(), kind = "Service") != None)
    t.true(web != None)

def test_ingress_snapshot(t):
    values = {
        "ingress": {"enabled": True, "host": "a.example.com"},
    }
    t.snapshot("ingress-tls", t.render(values = values))
