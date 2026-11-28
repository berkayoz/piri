def test_default_replicas(t):
    res = t.render()
    t.eq(res.find(kind = "Deployment").spec.replicas, 1)

def test_image_tag_defaults_to_app_version(t):
    c = t.render().find(kind = "Deployment").spec.template.spec.containers[0]
    t.eq(c.image, "nginx:" + t.package.app_version)

def test_replicas_must_not_be_negative(t):
    t.fails(lambda: t.render(values = {"replicas": -1}), "must be >= 0")
