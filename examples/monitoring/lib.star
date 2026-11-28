"""ServiceMonitor helpers for packages that expose Prometheus metrics.

The ServiceMonitor CRD (prometheus-operator v0.95.0) ships in typesOnly, so
packages that depend on this library get typed @crd constructors without
installing the CRD. Render ServiceMonitors only when the cluster serves the
API: ctx.kube.has(API).
"""

load("@crd//monitoring.coreos.com/v1", "ServiceMonitor")

API = "monitoring.coreos.com/v1/ServiceMonitor"

# The typed constructor of one scrape endpoint (spec.endpoints[]), for
# packages that build endpoints themselves.
Endpoint = ServiceMonitor.type("spec.endpoints[]")

def service_monitor(name, labels, selector, port, path = None, interval = None, scrape_timeout = None, scheme = None, tls_config = None, namespace_selector = None, extra_labels = None):
    """A ServiceMonitor that scrapes the named port of the Services matching selector."""
    endpoint = Endpoint(port = port)
    if path:
        endpoint["path"] = path
    if interval:
        endpoint["interval"] = interval
    if scrape_timeout:
        endpoint["scrapeTimeout"] = scrape_timeout
    if scheme:
        endpoint["scheme"] = scheme
    if tls_config:
        endpoint["tlsConfig"] = tls_config
    all_labels = dict(labels)
    if extra_labels:
        all_labels.update(extra_labels)
    spec = {
        "selector": {"matchLabels": selector},
        "endpoints": [endpoint],
    }
    if namespace_selector:
        spec["namespaceSelector"] = namespace_selector
    return ServiceMonitor(metadata = {"name": name, "labels": all_labels}, spec = spec)
