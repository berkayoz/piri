"""The Prometheus Operator ServiceMonitor, through the @monitoring library."""

load("@monitoring", "service_monitor")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("//lib/names.star", "HTTP_PORT_NAME", "http_path")

def metrics_service_monitor(ctx: Ctx) -> Any:
    """A ServiceMonitor that scrapes /metrics on the HTTP port of the Service."""
    v = ctx.values
    return service_monitor(
        fullname(ctx),
        standard_labels(ctx),
        selector_labels(ctx),
        port = HTTP_PORT_NAME,
        path = http_path(ctx, "/metrics"),
        interval = v.serviceMonitor.interval,
        namespace_selector = {"matchNames": [ctx.release.namespace]},
        extra_labels = v.serviceMonitor.additionalLabels,
    )
