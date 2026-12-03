"""The v1beta1.metrics.k8s.io APIService, which routes the resource metrics API to the
Service."""

load("@k8s//apiregistration.k8s.io/v1", "APIService")
load("@k8s//core/v1", "Service")
load("//lib/meta.star", "fullname", "metadata")

def api_service(ctx: Ctx, svc: Service) -> APIService:
    """svc is the Service object the API server sends metrics.k8s.io requests to."""
    v = ctx.values
    api_service_values = v.apiService

    injects_ca = (
        v.tls.type == "cert-manager" and
        v.tls.certManager.addInjectorAnnotations
    )
    certificate = "%s/%s" % (ctx.release.namespace, fullname(ctx))
    inject = {"cert-manager.io/inject-ca-from": certificate} if injects_ca else {}
    annotations = inject | api_service_values.annotations
    insecure = api_service_values.insecureSkipTLSVerify
    ca_bundle = api_service_values.caBundle

    return APIService(
        metadata = metadata(ctx, "v1beta1.metrics.k8s.io", annotations = annotations),
        spec = {
            "group": "metrics.k8s.io",
            "version": "v1beta1",
            "groupPriorityMinimum": 100,
            "versionPriority": 100,
            "service": {
                "name": svc.metadata.name,
                "namespace": ctx.release.namespace,
                "port": svc.spec.ports[0].port,
            },
            "insecureSkipTLSVerify": True if insecure else None,
            "caBundle": base64.encode(ca_bundle) if ca_bundle else None,
        },
    )
