load("@monitoring", "missing_api_warning", MONITORING_API = "API")
load("//lib/apiservice.star", "api_service")
load("//lib/meta.star", "fullname")
load("//lib/nanny.star", "nanny")
load("//lib/rbac.star", "rbac", "service_account")
load("//lib/servicemonitor.star", "metrics_service_monitor")
load("//lib/tls.star", "cert_manager")
load(
    "//lib/workload.star",
    "PORT_NAME",
    "deployment",
    "pod_disruption_budget",
    "service",
)

def main(ctx: Ctx) -> list[Any]:
    v = ctx.values
    svc = service(ctx)
    objs: list[Any] = [
        svc,
        deployment(ctx),
    ]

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
        if ctx.kube.has(MONITORING_API):
            objs.append(metrics_service_monitor(ctx, PORT_NAME))
        else:
            warn(missing_api_warning("serviceMonitor.enabled"))

    return objs

def notes(ctx: Ctx) -> str:
    v = ctx.values
    installed = "Metrics Server %s is installed as %s/%s." % (
        ctx.package.app_version,
        ctx.release.namespace,
        fullname(ctx),
    )
    check = (
        "Check it with: kubectl get apiservice v1beta1.metrics.k8s.io && " +
        "kubectl top nodes"
    )
    register = (
        "apiService.create is false: register v1beta1.metrics.k8s.io yourself, " +
        "or HPA and kubectl top won't use it."
    )
    lines = [
        installed,
        check if v.apiService.create else register,
    ]
    return "\n".join(lines)
