# monitoring

A piri **library** package with typed `ServiceMonitor` objects. It ships the
Prometheus Operator's ServiceMonitor CRD (v0.95.0) under `spec.crds.typesOnly`,
so packages that depend on it can `load("@crd//monitoring.coreos.com/v1", "ServiceMonitor")`
and get the same call-site checking as `@k8s` types. Nothing is installed.

```yaml
# piri.yaml of a package that uses it
spec:
  dependencies:
    - name: monitoring
      path: ../monitoring
```

```python
load("@monitoring", "API", "service_monitor")

def main(ctx):
    objs = [...]
    if ctx.values.metrics.serviceMonitor and ctx.kube.has(API):
        objs.append(service_monitor(name, labels, selector, port = "http-metrics"))
    return objs
```

The CRD file is `monitoring.coreos.com_servicemonitors.yaml` from
prometheus-operator v0.95.0 (Apache-2.0).
