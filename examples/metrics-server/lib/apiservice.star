"""The v1beta1.metrics.k8s.io APIService, which routes the resource metrics API to the Service."""

load("@k8s//apiregistration.k8s.io/v1", "APIService")
load("//lib/meta.star", "fullname", "metadata")

def api_service(ctx, service):
    """service is the Service object the API server sends metrics.k8s.io requests to."""
    v = ctx.values
    annotations = {}
    if v.tls.type == "cert-manager" and v.tls.certManager.addInjectorAnnotations:
        annotations["cert-manager.io/inject-ca-from"] = "%s/%s" % (ctx.release.namespace, fullname(ctx))
    annotations.update(v.apiService.annotations)

    port = service.spec.ports[0]
    spec = {
        "group": "metrics.k8s.io",
        "version": "v1beta1",
        "groupPriorityMinimum": 100,
        "versionPriority": 100,
        "service": {
            "name": service.metadata.name,
            "namespace": ctx.release.namespace,
            "port": port.port,
        },
    }
    if v.apiService.insecureSkipTLSVerify:
        spec["insecureSkipTLSVerify"] = True
    if v.apiService.caBundle:
        spec["caBundle"] = base64.encode(v.apiService.caBundle)
    return APIService(metadata = metadata(ctx, "v1beta1.metrics.k8s.io", annotations = annotations), spec = spec)
