"""The ServiceMonitor scraping the controller, webhook and cainjector."""

load(
    "@crd//monitoring.coreos.com/v1",
    "ServiceMonitor",
    "ServiceMonitorSpecEndpointsDict",
    "ServiceMonitorSpecNamespaceSelectorDict",
)
load("//lib/cainjector.star", CAINJECTOR = "COMPONENT")
load("//lib/names.star", "CONTROLLER", "app_name", "base_name", "labels")
load("//lib/webhook.star", WEBHOOK = "COMPONENT")

# The components that serve metrics through a Service.
_COMPONENTS = [CAINJECTOR, CONTROLLER, WEBHOOK]

def _selector(ctx: Ctx) -> Any:
    """Matches the metrics Services of every component of this release.

    A ServiceMonitorSpecSelectorDict. (Declaring it fails piri's run-time
    check of its nested list of dicts, until the starlark-go fork checks
    them element by element.)
    """
    return {
        "matchExpressions": [
            {
                "key": "app.kubernetes.io/name",
                "operator": "In",
                "values": [app_name(ctx, component) for component in _COMPONENTS],
            },
            {
                "key": "app.kubernetes.io/instance",
                "operator": "In",
                "values": [ctx.release.name],
            },
            {
                "key": "app.kubernetes.io/component",
                "operator": "In",
                "values": _COMPONENTS,
            },
        ],
    }

def servicemonitor(ctx: Ctx) -> ServiceMonitor:
    servicemonitor_values = ctx.values.prometheus.servicemonitor

    instance = servicemonitor_values.prometheusInstance
    instance_labels = {"prometheus": instance} if instance else {}
    extra_labels = instance_labels | servicemonitor_values.labels

    # The metrics ports are named differently on the three Services
    # (`metrics` on the webhook), so the endpoint selects the target port.
    # That and the matchExpressions selector are why this doesn't use the
    # library's service_monitor() helper (port + matchLabels only).
    endpoint: ServiceMonitorSpecEndpointsDict = {
        "targetPort": servicemonitor_values.targetPort,
        "path": servicemonitor_values.path,
        "interval": servicemonitor_values.interval,
        "scrapeTimeout": servicemonitor_values.scrapeTimeout,
        "honorLabels": servicemonitor_values.honorLabels,
    }

    # In another namespace, the ServiceMonitor selects Services in the release's.
    release_namespace: ServiceMonitorSpecNamespaceSelectorDict = {"matchNames": [ctx.release.namespace]}
    namespace_selector = release_namespace if servicemonitor_values.namespace else None

    return ServiceMonitor(
        metadata = {
            "name": base_name(ctx),
            "namespace": servicemonitor_values.namespace,
            "labels": labels(ctx, CONTROLLER, extra_labels),
            "annotations": servicemonitor_values.annotations or None,
        },
        spec = {
            "jobLabel": "app.kubernetes.io/name",
            "namespaceSelector": namespace_selector,
            "selector": _selector(ctx),
            "endpoints": [endpoint],
        },
    )
