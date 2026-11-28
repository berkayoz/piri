# 10 — Testing

Rendering is pure, so packages can be tested fully without a cluster. `piri test` runs two kinds of tests: **Starlark unit tests** and **values snapshot cases**.

## Values snapshot cases (no code)

Each `tests/values/<case>.yaml` is a values file. `piri test` renders the package with it and compares the output to `tests/snapshots/<case>.yaml`.

```
tests/
  values/
    default.yaml        # may be empty: renders with schema defaults
    ingress.yaml
    ha.yaml
  snapshots/
    default.yaml
    ingress.yaml
    ha.yaml
```

- A case file can set render options in a leading comment block:
  ```yaml
  # piri:test release=myapp namespace=web kube=1.30
  # piri:test expect-error="ingress.host is required"
  ingress:
    enabled: true
  ```
- `piri test --update-snapshots` rewrites the snapshots. A snapshot diff fails the test and prints a unified diff.
- Snapshots use canonical serialization without source comments, so they're stable across machines.

This gives a package meaningful test coverage with no test code at all.

## Starlark unit tests

Files matching `tests/*_test.star` define `test_*` functions. Each gets a test context `t`:

```python
# tests/main_test.star
load("@std//objects", "find")

def test_default_replicas(t):
    res = t.render()
    d = res.find(kind = "Deployment")
    t.eq(d.spec.replicas, 1)

def test_ingress_requires_host(t):
    t.fails(lambda: t.render(values = {"ingress": {"enabled": True}}),
            "ingress.host is required")

def test_image_tag_defaults_to_app_version(t):
    res = t.render(values = {"image": {"tag": ""}})
    c = res.find(kind = "Deployment").spec.template.spec.containers[0]
    t.eq(c.image, "ghcr.io/acme/myapp:" + t.package.app_version)

def test_redis_disabled(t):
    res = t.render(values = {"redis": {"enabled": False}})
    t.eq([o for o in res.objects() if o.metadata.name.endswith("-redis")], [])

def test_service_monitor_only_when_api_available(t):
    without = t.render(api_versions = [])
    with_ = t.render(api_versions = ["monitoring.coreos.com/v1/ServiceMonitor"],
                     values = {"metrics": {"serviceMonitor": True}})
    t.eq(without.find(kind = "ServiceMonitor"), None)
    t.ne(with_.find(kind = "ServiceMonitor"), None)

def test_ingress_snapshot(t):
    t.snapshot("ingress-tls", t.render(values = {"ingress": {"enabled": True, "host": "a.example.com"}}))
```

### `t` API

| Member | Description |
|--------|-------------|
| `t.render(values=, name=, namespace=, kube_version=, api_versions=, transforms=)` | Runs the full pure pipeline (including transforms and normalize) and returns a `RenderResult` |
| `t.eq(a, b, msg=)`, `t.ne`, `t.true(x)`, `t.contains(container, item)` | Assertions; on failure, print a structural diff for objects |
| `t.fails(fn, substring)` | Asserts `fn()` fails with an error containing `substring` |
| `t.snapshot(name, value)` | Compares against `tests/snapshots/<file>/<name>.yaml` |
| `t.policy(res)` | Runs policy and returns violations, to assert the package passes PIRI rules |
| `t.package` | Package metadata |

Tests can `load()` package files (`//lib/x.star`) to unit-test helper functions directly.

## Matrix

`piri test --kube-versions 1.29,1.30,1.31` (default: every minor in `kube.versions`) runs every test and case against each profile. Snapshots are shared across versions unless a case pins `kube=`. A version-specific difference fails the test with a hint to pin it.

## In CI

A typical package pipeline:

```
piri fmt --check
piri deps build
piri lint --against oci://ghcr.io/acme/myapp:$(previous version)
piri test
piri push . oci://ghcr.io/acme          # prints ...@sha256:<digest>
cosign sign ghcr.io/acme/myapp@sha256:<digest>
```

Testing against a live cluster (smoke tests after install) is done with lifecycle phases ([07](07-releases-and-apply.md#lifecycle-phases)) and a kind cluster in CI. A dedicated `piri test-release` command is on the roadmap.
