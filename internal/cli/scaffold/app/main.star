load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container", "Service")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("@std//probes", http_probe = "http")

def main(ctx):
    v = ctx.values
    name = fullname(ctx)
    labels = standard_labels(ctx)
    selector = selector_labels(ctx)

    container = Container(
        name = "app",
        image = "%s:%s" % (v.image.repository, v.image.tag or ctx.package.app_version),
        ports = [{"name": "http", "containerPort": v.port}],
        readinessProbe = http_probe("/", "http"),
        resources = v.resources,
    )

    return [
        Deployment(
            metadata = {"name": name, "labels": labels},
            spec = {
                "replicas": v.replicas,
                "selector": {"matchLabels": selector},
                "template": {
                    "metadata": {"labels": labels},
                    "spec": {"containers": [container]},
                },
            },
        ),
        Service(
            metadata = {"name": name, "labels": labels},
            spec = {
                "selector": selector,
                "ports": [{"name": "http", "port": 80, "targetPort": "http"}],
            },
        ),
    ]
