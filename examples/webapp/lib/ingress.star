load("@k8s//networking.k8s.io/v1", "Ingress")
load("@std//labels", "standard_labels")

def ingress(ctx, service, port_name):
    v = ctx.values.ingress
    spec = {
        "rules": [{
            "host": v.host,
            "http": {"paths": [{
                "path": "/",
                "pathType": "Prefix",
                "backend": {"service": {"name": service, "port": {"name": port_name}}},
            }]},
        }],
    }
    if v.className:
        spec["ingressClassName"] = v.className
    if v.tls:
        spec["tls"] = [{"hosts": [v.host], "secretName": service + "-tls"}]
    return Ingress(
        metadata = {"name": service, "labels": standard_labels(ctx, component = "web")},
        spec = spec,
    )
