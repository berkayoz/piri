"""Optional Prometheus Operator ServiceMonitor, through the @monitoring library."""

load("@crd//monitoring.coreos.com/v1", "ServiceMonitor")
load("@monitoring", "service_monitor")
load("//lib/meta.star", "app_selector", "fullname", "object_labels")

def _relabel(configs: list[Any]) -> list[dict[str, Any]]:
    # Values objects list every field; unset optional ones are None.
    return [
        {key: value for key, value in config.to_dict().items() if value != None}
        for config in configs
    ]

def metrics_service_monitor(ctx: Ctx, port: str) -> ServiceMonitor:
    service_monitor_values = ctx.values.serviceMonitor
    monitor = service_monitor(
        fullname(ctx),
        object_labels(ctx),
        app_selector(ctx),
        port = port,
        path = "/metrics",
        scheme = "https",
        tls_config = {"insecureSkipVerify": True},
        interval = service_monitor_values.interval,
        scrape_timeout = service_monitor_values.scrapeTimeout,
        namespace_selector = {"matchNames": [ctx.release.namespace]},
        extra_labels = service_monitor_values.additionalLabels,
    )
    monitor.spec.jobLabel = "app.kubernetes.io/instance"

    metric_relabelings = _relabel(service_monitor_values.metricRelabelings)
    relabelings = _relabel(service_monitor_values.relabelings)
    endpoint = monitor.spec.endpoints[0]

    # Field types don't include None, so empty lists are skipped instead.
    if metric_relabelings:
        endpoint["metricRelabelings"] = metric_relabelings
    if relabelings:
        endpoint["relabelings"] = relabelings
    return monitor
