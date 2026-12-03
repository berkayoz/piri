"""The Deployment and the Service in front of it."""

load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container", "Service")
load("@std//images", image_ref = "format")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("@std//probes", http_probe = "http")

PORT_NAME = "http"
SERVICE_PORT = 80

def _container(ctx: Ctx) -> Container:
    v = ctx.values
    image = image_ref(v.image.repository, tag = v.image.tag or ctx.package.app_version)
    return Container(
        name = "app",
        image = image,
        ports = [{"name": PORT_NAME, "containerPort": v.port}],
        readinessProbe = http_probe("/", PORT_NAME),
        resources = v.resources,
    )

def deployment(ctx: Ctx) -> Deployment:
    v = ctx.values
    labels = standard_labels(ctx)
    return Deployment(
        metadata = {"name": fullname(ctx), "labels": labels},
        spec = {
            "replicas": v.replicas,
            "selector": {"matchLabels": selector_labels(ctx)},
            "template": {
                "metadata": {"labels": labels},
                "spec": {"containers": [_container(ctx)]},
            },
        },
    )

def service(ctx: Ctx) -> Service:
    return Service(
        metadata = {"name": fullname(ctx), "labels": standard_labels(ctx)},
        spec = {
            "selector": selector_labels(ctx),
            "ports": [
                {"name": PORT_NAME, "port": SERVICE_PORT, "targetPort": PORT_NAME},
            ],
        },
    )
