load("@monitoring", SERVICE_MONITOR_API = "API")
load("//lib/apiservice.star", "api_service")
load("//lib/meta.star", "fullname")
load("//lib/nanny.star", "nanny")
load("//lib/rbac.star", "rbac", "service_account")
load("//lib/servicemonitor.star", "metrics_service_monitor")
load("//lib/tls.star", "cert_manager")
load("//lib/workload.star", "PORT_NAME", "deployment", "pod_disruption_budget", "service")

def main(ctx):
    v = ctx.values
    svc = service(ctx)
    objs = [svc, deployment(ctx)]

    if v.serviceAccount.create:
        objs.append(service_account(ctx))
    if v.rbac.create:
        objs.extend(rbac(ctx))
    if v.apiService.create:
        objs.append(api_service(ctx, svc))
    if v.tls.type == "cert-manager":
        objs.extend(cert_manager(ctx))
    if v.podDisruptionBudget.enabled:
        objs.append(pod_disruption_budget(ctx))
    if v.addonResizer.enabled:
        objs.extend(nanny(ctx))

    if v.serviceMonitor.enabled:
        if ctx.kube.has(SERVICE_MONITOR_API):
            objs.append(metrics_service_monitor(ctx, PORT_NAME))
        else:
            warn("serviceMonitor.enabled: the cluster doesn't serve %s, so no ServiceMonitor is rendered (pass --api-versions %s if it does)" % (SERVICE_MONITOR_API, SERVICE_MONITOR_API))
    return objs

def notes(ctx):
    v = ctx.values
    lines = [
        "Metrics Server %s is installed as %s/%s." % (ctx.package.app_version, ctx.release.namespace, fullname(ctx)),
    ]
    if v.apiService.create:
        lines.append("Check it with: kubectl get apiservice v1beta1.metrics.k8s.io && kubectl top nodes")
    else:
        lines.append("apiService.create is false: register v1beta1.metrics.k8s.io yourself, or HPA and kubectl top won't use it.")
    return "\n".join(lines)
