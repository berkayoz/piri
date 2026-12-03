load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container")

def _deploy(res: RenderResult) -> Deployment:
    return res.find(kind = "Deployment")

def _container(res: RenderResult) -> Container:
    return _deploy(res).spec.template.spec.containers[0]

def test_default_replicas(t: T) -> None:
    t.eq(_deploy(t.render()).spec.replicas, 1)

def test_image_tag_defaults_to_app_version(t: T) -> None:
    t.eq(_container(t.render()).image, "nginx:" + t.package.app_version)

def test_replicas_must_not_be_negative(t: T) -> None:
    t.fails(lambda: t.render(values = {"replicas": -1}), "must be >= 0")
