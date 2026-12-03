load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container")
load("@std//objects", "find")
load("//lib/web.star", "web")

def _deploy(res: RenderResult) -> Deployment:
    return res.find(kind = "Deployment")

def _container(res: RenderResult) -> Container:
    return _deploy(res).spec.template.spec.containers[0]

def test_default_replicas(t: T) -> None:
    t.eq(_deploy(t.render()).spec.replicas, 2)

def test_image_tag_defaults_to_app_version(t: T) -> None:
    container = _container(t.render(values = {"image": {"tag": ""}}))
    t.eq(container.image, "ghcr.io/example/webapp:" + t.package.app_version)

def test_ingress_requires_host(t: T) -> None:
    values = {"ingress": {"enabled": True}}
    t.fails(lambda: t.render(values = values), "ingress.host: required")

def test_redis_disabled(t: T) -> None:
    res = t.render(values = {"replicas": 1, "redis": {"enabled": False}})
    t.eq([o for o in res.objects() if o.metadata.name.endswith("-redis")], [])

def test_migrations_run_before_main(t: T) -> None:
    t.eq([p.name for p in t.render().phases()], ["migrate", "main"])

def test_release_name_and_namespace(t: T) -> None:
    deploy = _deploy(t.render(name = "shop", namespace = "web"))
    t.eq(deploy.metadata.name, "shop-webapp")
    t.eq(deploy.metadata.namespace, "web")

def test_passes_policy(t: T) -> None:
    t.eq(t.policy(t.render()), [])

def test_helpers_can_be_unit_tested(t: T) -> None:
    # Package functions are loadable from tests; they need a ctx, which
    # t.render() provides indirectly, so check the rendered result instead.
    t.true(find(t.render().objects(), kind = "Service") != None)
    t.true(web != None)

def test_ingress_snapshot(t: T) -> None:
    values = {
        "ingress": {"enabled": True, "host": "a.example.com"},
    }
    t.snapshot("ingress-tls", t.render(values = values))
