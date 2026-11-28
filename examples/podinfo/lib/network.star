"""Service and Ingress."""

load("@k8s//core/v1", "Service")
load("@k8s//networking.k8s.io/v1", "Ingress")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")

def _labels(ctx, extra):
    labels = standard_labels(ctx)
    labels.update(extra)
    return labels

def service(ctx):
    v = ctx.values
    svc = v.service
    http = {"name": "http", "port": svc.externalPort, "targetPort": "http", "protocol": "TCP"}
    if svc.type == "NodePort" and svc.nodePort:
        http["nodePort"] = svc.nodePort
    ports = [http]
    if v.tls.enabled:
        ports.append({"name": "https", "port": v.tls.port, "targetPort": "https", "protocol": "TCP"})
    if svc.grpcPort:
        ports.append({"name": "grpc", "port": svc.grpcPort, "targetPort": "grpc", "protocol": "TCP"})

    spec = {
        "type": svc.type,
        "ports": ports,
        "selector": selector_labels(ctx),
    }
    if svc.trafficDistribution:
        spec["trafficDistribution"] = svc.trafficDistribution
    if svc.externalTrafficPolicy and svc.type == "LoadBalancer":
        spec["externalTrafficPolicy"] = svc.externalTrafficPolicy

    metadata = {"name": fullname(ctx), "labels": _labels(ctx, svc.additionalLabels)}
    if svc.annotations:
        metadata["annotations"] = svc.annotations
    return Service(metadata = metadata, spec = spec)

def ingress(ctx, service_name):
    v = ctx.values
    ing = v.ingress
    backend = {"service": {"name": service_name, "port": {"number": v.service.externalPort}}}
    spec = {
        "rules": [
            {
                "host": h.host,
                "http": {"paths": [
                    {"path": p.path, "pathType": p.pathType, "backend": backend}
                    for p in h.paths
                ]},
            }
            for h in ing.hosts
        ],
    }
    if ing.className:
        spec["ingressClassName"] = ing.className
    if ing.tls:
        tls = []
        for t in ing.tls:
            entry = {"hosts": list(t.hosts)}
            if t.secretName:
                entry["secretName"] = t.secretName
            tls.append(entry)
        spec["tls"] = tls

    metadata = {"name": fullname(ctx), "labels": _labels(ctx, ing.additionalLabels)}
    if ing.annotations:
        metadata["annotations"] = ing.annotations
    return Ingress(metadata = metadata, spec = spec)
