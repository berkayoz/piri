load("@k8s//core/v1", "ServiceAccount")
load("@monitoring", "service_monitor", MONITORING_API = "API")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("//lib/certificate.star", "certificate", CERTIFICATE_API = "API")
load("//lib/deployment.star", "deployment")
load("//lib/names.star", "http_path", "service_account_name")
load("//lib/network.star", "ingress", "service")
load("//lib/scaling.star", "hpa", "pdb", "wants_pdb")

def _redis(ctx):
    """Renders the redis dependency; returns (result, cache server address)."""
    v = ctx.values
    values = v.redis.config.to_dict()
    sa = service_account_name(ctx) if v.serviceAccount.enabled else None
    if sa and values.get("serviceAccountName") == None:
        # As in the chart, Redis runs as podinfo's ServiceAccount.
        values["serviceAccountName"] = sa
    res = ctx.deps.redis.render(values = values)
    svc = res.find(kind = "Service")
    return res, "tcp://%s:%d" % (svc.metadata.name, svc.spec.ports[0].port)

def main(ctx):
    v = ctx.values
    name = fullname(ctx)
    objs = []

    cache_server = None
    if v.redis.enabled:
        res, cache_server = _redis(ctx)
        objs.append(res)

    if v.serviceAccount.enabled:
        sa = ServiceAccount(metadata = {"name": service_account_name(ctx), "labels": standard_labels(ctx)})
        if v.serviceAccount.imagePullSecrets:
            sa.imagePullSecrets = v.serviceAccount.imagePullSecrets
        objs.append(sa)

    deploy = deployment(ctx, cache_server)
    objs.append(deploy)

    if v.service.enabled:
        objs.append(service(ctx))
    if v.ingress.enabled:
        objs.append(ingress(ctx, name))
    if v.hpa.enabled:
        objs.append(hpa(ctx, deploy))
    if wants_pdb(ctx):
        objs.append(pdb(ctx))

    if v.serviceMonitor.enabled:
        if ctx.kube.has(MONITORING_API):
            objs.append(service_monitor(
                name,
                standard_labels(ctx),
                selector_labels(ctx),
                port = "http",
                path = http_path(ctx, "/metrics"),
                interval = v.serviceMonitor.interval,
                namespace_selector = {"matchNames": [ctx.release.namespace]},
                extra_labels = v.serviceMonitor.additionalLabels,
            ))
        else:
            warn("serviceMonitor.enabled is set, but the cluster doesn't serve %s; no ServiceMonitor is rendered (pass --api-versions %s)" % (MONITORING_API, MONITORING_API))

    if v.certificate.create:
        if ctx.kube.has(CERTIFICATE_API):
            objs.append(certificate(ctx))
        else:
            warn("certificate.create is set, but the cluster doesn't serve %s; no Certificate is rendered (pass --api-versions %s)" % (CERTIFICATE_API, CERTIFICATE_API))

    return objs

def notes(ctx):
    v = ctx.values
    name = fullname(ctx)
    ns = ctx.release.namespace
    if v.ingress.enabled:
        scheme = "https" if v.ingress.tls else "http"
        urls = ["  %s://%s%s" % (scheme, h.host, p.path) for h in v.ingress.hosts for p in h.paths]
        return "Get the application URL:\n" + "\n".join(urls)
    if v.service.enabled and v.service.type == "NodePort":
        return "\n".join([
            "Get the application URL:",
            "  export NODE_PORT=$(kubectl get -n %s -o jsonpath='{.spec.ports[0].nodePort}' services %s)" % (ns, name),
            "  export NODE_IP=$(kubectl get nodes -o jsonpath='{.items[0].status.addresses[0].address}')",
            "  echo http://$NODE_IP:$NODE_PORT",
        ])
    if v.service.enabled and v.service.type == "LoadBalancer":
        return "\n".join([
            "Get the application URL (the LoadBalancer IP can take a few minutes; watch with 'kubectl get svc -w -n %s %s'):" % (ns, name),
            "  export SERVICE_IP=$(kubectl get svc -n %s %s -o jsonpath='{.status.loadBalancer.ingress[0].ip}')" % (ns, name),
            "  echo http://$SERVICE_IP:%d" % v.service.externalPort,
        ])
    return "\n".join([
        "Visit http://127.0.0.1:8080 to use your application:",
        "  kubectl -n %s port-forward deploy/%s 8080:%d" % (ns, name, v.service.httpPort),
    ])
