"""The Ingress in front of the web Service."""

load("@k8s//core/v1", "Service")
load("@k8s//networking.k8s.io/v1", "Ingress")

def ingress(ctx: Ctx, svc: Service) -> Ingress:
    """An Ingress that routes ingress.host to the first port of the Service svc."""
    v = ctx.values
    name = svc.metadata.name
    backend = {
        "service": {
            "name": name,
            "port": {"name": svc.spec.ports[0].name},
        },
    }
    tls = [{"hosts": [v.ingress.host], "secretName": name + "-tls"}]

    return Ingress(
        metadata = {"name": name, "labels": svc.metadata.labels},
        spec = {
            "ingressClassName": v.ingress.className,
            "rules": [
                {
                    "host": v.ingress.host,
                    "http": {
                        "paths": [
                            {"path": "/", "pathType": "Prefix", "backend": backend},
                        ],
                    },
                },
            ],
            "tls": tls if v.ingress.tls else None,
        },
    )
