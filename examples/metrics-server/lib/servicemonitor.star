"""Optional Prometheus Operator ServiceMonitor, through the @monitoring library."""

load("@monitoring", "service_monitor")
load("//lib/meta.star", "fullname", "labels", "selector")

def _relabel(configs):
    # Values objects list every field; unset optional ones are None.
    return [{k: v for k, v in c.to_dict().items() if v != None} for c in configs]

def metrics_service_monitor(ctx, port):
    sm = ctx.values.serviceMonitor
    obj = service_monitor(
        fullname(ctx),
        labels(ctx),
        selector(ctx),
        port = port,
        path = "/metrics",
        scheme = "https",
        tls_config = {"insecureSkipVerify": True},
        interval = sm.interval,
        scrape_timeout = sm.scrapeTimeout,
        namespace_selector = {"matchNames": [ctx.release.namespace]},
        extra_labels = sm.additionalLabels,
    )
    obj.spec.jobLabel = "app.kubernetes.io/instance"
    endpoint = obj.spec.endpoints[0]
    if sm.metricRelabelings:
        endpoint["metricRelabelings"] = _relabel(sm.metricRelabelings)
    if sm.relabelings:
        endpoint["relabelings"] = _relabel(sm.relabelings)
    return obj
