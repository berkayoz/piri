"""ServiceMonitor helpers for packages that expose Prometheus metrics.

The ServiceMonitor CRD (prometheus-operator v0.95.0) ships in typesOnly, so
packages that depend on this library get typed @crd constructors without
installing the CRD. Render ServiceMonitors only when the cluster serves the
API: ctx.kube.has(API).
"""

load("@crd//monitoring.coreos.com/v1", "ServiceMonitor")

API = "monitoring.coreos.com/v1/ServiceMonitor"

_MISSING_API = (
    "{value} is set, but the cluster doesn't serve {api}; " +
    "no ServiceMonitor is rendered (pass --api-versions {api})"
)

def missing_api_warning(value: str) -> str:
    """The warning for when value asks for a ServiceMonitor the cluster can't serve.

    Pass it to warn(): warn(missing_api_warning("serviceMonitor.enabled")).
    """
    return _MISSING_API.format(value = value, api = API)

# The typed constructor of one scrape endpoint (spec.endpoints[]), for
# packages that build endpoints themselves.
Endpoint = ServiceMonitor.type("spec.endpoints[]")

# Label and annotation maps have Any keys: an empty values map has the run-time
# type dict[Never, Never], whose key type matches only Any.
def service_monitor(
        name: str,
        labels: dict[str, str],
        selector: dict[str, str],
        port: str,
        path: str | None = None,
        interval: str | None = None,
        scrape_timeout: str | None = None,
        scheme: str | None = None,
        tls_config: Mapping[str, Any] | None = None,
        namespace_selector: Mapping[str, Any] | None = None,
        extra_labels: Mapping[Any, str] | None = None) -> ServiceMonitor:
    """A ServiceMonitor that scrapes the named port of the Services matching
    selector."""
    endpoint = Endpoint(
        port = port,
        path = path,
        interval = interval,
        scrapeTimeout = scrape_timeout,
        scheme = scheme,
        tlsConfig = tls_config,
    )

    if extra_labels != None:
        labels = labels | extra_labels

    return ServiceMonitor(
        metadata = {"name": name, "labels": labels},
        spec = {
            "selector": {"matchLabels": selector},
            "namespaceSelector": namespace_selector,
            "endpoints": [endpoint],
        },
    )
