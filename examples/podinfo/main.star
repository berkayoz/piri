load("@monitoring", "missing_api_warning", MONITORING_API = "API")
load("@std//names", "fullname")
load(
    "//lib/certificate.star",
    "MISSING_CERTIFICATE_API",
    "certificate",
    CERTIFICATE_API = "API",
)
load("//lib/deployment.star", "deployment")
load("//lib/names.star", "service_account_name")
load("//lib/network.star", "ingress", "service")
load("//lib/scaling.star", "hpa", "pdb", "wants_pdb")
load("//lib/serviceaccount.star", "service_account")
load("//lib/servicemonitor.star", "metrics_service_monitor")

def _redis(ctx: Ctx) -> tuple[RenderResult, str]:
    """Renders the redis dependency; returns (result, cache server address)."""
    v = ctx.values
    values = v.redis.config.to_dict()
    if v.serviceAccount.enabled and values.get("serviceAccountName") == None:
        # As in the chart, Redis runs as podinfo's ServiceAccount.
        values["serviceAccountName"] = service_account_name(ctx)

    res = ctx.deps.redis.render(values = values)
    svc = res.find(kind = "Service")
    return res, "tcp://%s:%d" % (svc.metadata.name, svc.spec.ports[0].port)

def main(ctx: Ctx) -> list[Any]:
    v = ctx.values
    objs: list[Any] = []

    cache_server: str | None = None
    if v.redis.enabled:
        res, cache_server = _redis(ctx)
        objs.append(res)

    if v.serviceAccount.enabled:
        objs.append(service_account(ctx))

    deploy = deployment(ctx, cache_server)
    objs.append(deploy)

    if v.service.enabled:
        svc = service(ctx)
        objs.append(svc)

        # validate() requires service.enabled for the Ingress.
        if v.ingress.enabled:
            objs.append(ingress(ctx, svc))

    if v.hpa.enabled:
        objs.append(hpa(ctx, deploy))
    if wants_pdb(ctx):
        objs.append(pdb(ctx))

    if v.serviceMonitor.enabled:
        if ctx.kube.has(MONITORING_API):
            objs.append(metrics_service_monitor(ctx))
        else:
            warn(missing_api_warning("serviceMonitor.enabled"))

    if v.certificate.create:
        if ctx.kube.has(CERTIFICATE_API):
            objs.append(certificate(ctx))
        else:
            warn(MISSING_CERTIFICATE_API)

    return objs

def notes(ctx: Ctx) -> str:
    v = ctx.values
    name = fullname(ctx)
    namespace = ctx.release.namespace

    if v.ingress.enabled:
        scheme = "https" if v.ingress.tls else "http"
        lines = ["Get the application URL:"]
        for host in v.ingress.hosts:
            for path in host.paths:
                lines.append("  %s://%s%s" % (scheme, host.host, path.path))
        return "\n".join(lines)

    if v.service.enabled and v.service.type == "NodePort":
        port = "jsonpath='{.spec.ports[0].nodePort}'"
        address = "jsonpath='{.items[0].status.addresses[0].address}'"
        get_port = "kubectl get -n %s -o %s services %s" % (namespace, port, name)
        lines = [
            "Get the application URL:",
            "  export NODE_PORT=$(%s)" % get_port,
            "  export NODE_IP=$(kubectl get nodes -o %s)" % address,
            "  echo http://$NODE_IP:$NODE_PORT",
        ]
        return "\n".join(lines)

    if v.service.enabled and v.service.type == "LoadBalancer":
        address = "jsonpath='{.status.loadBalancer.ingress[0].ip}'"
        watch = "kubectl get svc -w -n %s %s" % (namespace, name)
        get_ip = "kubectl get svc -n %s %s -o %s" % (namespace, name, address)
        wait = "the LoadBalancer IP can take a few minutes; watch with '%s'" % watch
        lines = [
            "Get the application URL (%s):" % wait,
            "  export SERVICE_IP=$(%s)" % get_ip,
            "  echo http://$SERVICE_IP:%d" % v.service.externalPort,
        ]
        return "\n".join(lines)

    port_forward = "kubectl -n %s port-forward deploy/%s 8080:%d" % (
        namespace,
        name,
        v.service.httpPort,
    )
    lines = [
        "Visit http://127.0.0.1:8080 to use your application:",
        "  " + port_forward,
    ]
    return "\n".join(lines)
