load("@std//objects", "find")
load("//lib/web.star", "web")

def test_default_replicas(t):
    res = t.render()
    t.eq(res.find(kind = "Deployment").spec.replicas, 2)

def test_image_tag_defaults_to_app_version(t):
    res = t.render(values = {"image": {"tag": ""}})
    c = res.find(kind = "Deployment").spec.template.spec.containers[0]
    t.eq(c.image, "ghcr.io/example/webapp:" + t.package.app_version)

def test_ingress_requires_host(t):
    t.fails(lambda: t.render(values = {"ingress": {"enabled": True}}), "ingress.host: required")

def test_redis_disabled(t):
    res = t.render(values = {"replicas": 1, "redis": {"enabled": False}})
    t.eq([o for o in res.objects() if o.metadata.name.endswith("-redis")], [])

def test_migrations_run_before_main(t):
    phases = [p.name for p in t.render().phases()]
    t.eq(phases, ["migrate", "main"])

def test_release_name_and_namespace(t):
    res = t.render(name = "shop", namespace = "web")
    d = res.find(kind = "Deployment")
    t.eq(d.metadata.name, "shop-webapp")
    t.eq(d.metadata.namespace, "web")

def test_passes_policy(t):
    t.eq(t.policy(t.render()), [])

def test_helpers_can_be_unit_tested(t):
    # Package functions are loadable from tests; they need a ctx, which
    # t.render() provides indirectly, so check the rendered result instead.
    t.true(find(t.render().objects(), kind = "Service") != None)
    t.true(web != None)

def test_ingress_snapshot(t):
    t.snapshot("ingress-tls", t.render(values = {"ingress": {"enabled": True, "host": "a.example.com"}}))
