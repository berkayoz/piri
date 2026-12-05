"""Service and Ingress."""

load("@k8s//core/v1", "Service", "ServicePortDict")
load("@k8s//networking.k8s.io/v1", "Ingress", "IngressBackendDict", "IngressRuleDict", "IngressTLSDict")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("//lib/names.star", "GRPC_PORT_NAME", "HTTPS_PORT_NAME", "HTTP_PORT_NAME")

def _service_port(name: str, port: int, node_port: int | None = None) -> ServicePortDict:
    """A Service port that targets the container port of the same name."""
    return {
        "name": name,
        "port": port,
        "targetPort": name,
        "nodePort": node_port,
        "protocol": "TCP",
    }

def service(ctx: Ctx) -> Service:
    v = ctx.values
    is_node_port = v.service.type == "NodePort"
    is_load_balancer = v.service.type == "LoadBalancer"

    ports = [
        _service_port(
            HTTP_PORT_NAME,
            v.service.externalPort,
            node_port = v.service.nodePort if is_node_port else None,
        ),
    ]
    if v.tls.enabled:
        ports.append(_service_port(HTTPS_PORT_NAME, v.tls.port))
    if v.service.grpcPort:
        ports.append(_service_port(GRPC_PORT_NAME, v.service.grpcPort))

    return Service(
        metadata = {
            "name": fullname(ctx),
            "labels": standard_labels(ctx) | v.service.additionalLabels,
            "annotations": v.service.annotations or None,
        },
        spec = {
            "type": v.service.type,
            "ports": ports,
            "selector": selector_labels(ctx),
            "trafficDistribution": v.service.trafficDistribution,
            "externalTrafficPolicy": (
                v.service.externalTrafficPolicy if is_load_balancer else None
            ),
        },
    )

def ingress(ctx: Ctx, svc: Service) -> Ingress:
    """The Ingress that routes every configured host and path to svc's HTTP port."""
    v = ctx.values
    http_port = [p for p in svc.spec.ports if p.name == HTTP_PORT_NAME][0]
    backend: IngressBackendDict = {
        "service": {
            "name": svc.metadata.name,
            "port": {"number": http_port.port},
        },
    }
    rules: list[IngressRuleDict] = [
        {
            "host": host.host,
            "http": {
                "paths": [
                    {"path": path.path, "pathType": path.pathType, "backend": backend}
                    for path in host.paths
                ],
            },
        }
        for host in v.ingress.hosts
    ]
    tls: list[IngressTLSDict] = [
        {"hosts": list(entry.hosts), "secretName": entry.secretName}
        for entry in v.ingress.tls
    ]

    return Ingress(
        metadata = {
            "name": fullname(ctx),
            "labels": standard_labels(ctx) | v.ingress.additionalLabels,
            "annotations": v.ingress.annotations or None,
        },
        spec = {
            "ingressClassName": v.ingress.className,
            "rules": rules,
            "tls": tls or None,
        },
    )
