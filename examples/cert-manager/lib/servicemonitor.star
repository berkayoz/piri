"""The optional ServiceMonitor scraping the controller, webhook and cainjector."""

load("@crd//monitoring.coreos.com/v1", "ServiceMonitor")
load("@monitoring", MONITORING_API = "API")
load("//lib/common.star", "app_name", "base_name", "labels", "service_monitor_enabled")

def servicemonitor(ctx):
    """The ServiceMonitor, or None.

    Rendered only when prometheus.servicemonitor.enabled and the cluster
    serves monitoring.coreos.com/v1 ServiceMonitor; a warning says when the
    flag is set but the API is missing (the chart would fail to install).
    """
    p = ctx.values.prometheus
    if not (p.enabled and p.servicemonitor.enabled):
        return None
    if not service_monitor_enabled(ctx):
        warn("prometheus.servicemonitor.enabled is set but the cluster doesn't serve %s; no ServiceMonitor rendered (pass --api-versions %s)" % (MONITORING_API, MONITORING_API))
        return None
    sm = p.servicemonitor
    extra = {}
    if sm.prometheusInstance:
        extra["prometheus"] = sm.prometheusInstance
    extra.update(sm.labels)
    components = ["cainjector", "controller", "webhook"]

    # The metrics ports are named differently on the three Services
    # (`metrics` on the webhook), so the endpoint selects the target port.
    # That and the matchExpressions selector are why this doesn't use the
    # library's service_monitor() helper (port + matchLabels only).
    spec = {
        "jobLabel": "app.kubernetes.io/name",
        "selector": {"matchExpressions": [
            {"key": "app.kubernetes.io/name", "operator": "In", "values": [app_name(ctx, c) for c in components]},
            {"key": "app.kubernetes.io/instance", "operator": "In", "values": [ctx.release.name]},
            {"key": "app.kubernetes.io/component", "operator": "In", "values": components},
        ]},
        "endpoints": [{
            "targetPort": sm.targetPort,
            "path": sm.path,
            "interval": sm.interval,
            "scrapeTimeout": sm.scrapeTimeout,
            "honorLabels": sm.honorLabels,
        }],
    }
    meta = {
        "name": base_name(ctx),
        "labels": labels(ctx, "controller", extra),
        "annotations": dict(sm.annotations) or None,
    }
    if sm.namespace:
        meta["namespace"] = sm.namespace
        spec["namespaceSelector"] = {"matchNames": [ctx.release.namespace]}
    return ServiceMonitor(metadata = meta, spec = spec)
