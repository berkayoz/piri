# piri

piri is a Kubernetes package manager in which packages are written in
[Starlark](https://github.com/bazelbuild/starlark) and render to typed,
validated objects instead of templated YAML.

```python
load("@k8s//apps/v1", "Deployment")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")

def main(ctx):
    v = ctx.values
    return [Deployment(
        metadata = {"name": fullname(ctx), "labels": standard_labels(ctx)},
        spec = {
            "replicas": v.replicas,
            "selector": {"matchLabels": selector_labels(ctx)},
            "template": {
                "metadata": {"labels": standard_labels(ctx)},
                "spec": {"containers": [{"name": "web", "image": v.image}]},
            },
        },
    )]
```

A misspelled field fails at the call site with a suggestion, values are
validated against the package schema with the file and line that set them,
and rendering is hermetic and byte-for-byte deterministic.

## Status

**M0 (render core)** and **M1 (testing and local dependencies)** are
implemented. See [CHANGELOG.md](CHANGELOG.md) for what was built and how it
differs from the design, and [docs/12-roadmap.md](docs/12-roadmap.md) for the plan.
piri renders and tests packages, with `path:` dependencies, CRD types and
built-in policy rules, for use with `kubectl apply`, Flux or Argo CD (as a
[Config Management Plugin](deploy/argocd)). It does not talk to clusters or
registries yet: OCI distribution, apply and releases are later milestones.

## Usage

```sh
make build                       # -> bin/piri
bin/piri init myapp              # scaffold a package
bin/piri render myapp --set replicas=3 -n prod
bin/piri render myapp -o inventory
bin/piri lint myapp              # renders defaults + every tests/values/*.yaml case, runs policy
bin/piri test myapp              # snapshot cases + tests/*_test.star, on Kubernetes 1.34-1.37
bin/piri test myapp --update-snapshots
bin/piri fmt myapp
```

The same pipeline is available as a Go library:

```go
r := piri.NewRenderer(piri.WithKubeVersion("1.34"))
res, err := r.Render(ctx, piri.RenderRequest{
    Package: "./myapp",
    Values:  []piri.ValuesSource{piri.File("prod.yaml"), piri.Set("replicas=3")},
    Release: piri.ReleaseInfo{Name: "myapp", Namespace: "web"},
})
```

Examples:

- [examples/webapp](examples/webapp): a web app with a natively written Redis,
  a migration phase and a generated secret, with snapshot cases and Starlark tests.
- [examples/monitoring](examples/monitoring): a library with typed
  `ServiceMonitor` objects from a bundled CRD (`@crd`).
- Ports of popular Helm charts: [podinfo](examples/podinfo) (with a
  [redis](examples/redis) application dependency),
  [metrics-server](examples/metrics-server) and [cert-manager](examples/cert-manager).

## Development

```sh
make check          # gofmt, piri fmt, go vet, go test
make update-golden  # accept changes to examples/webapp render output
make gen-types      # regenerate the Kubernetes type bundle (needs network)
```

Design documents live in [docs/](docs/README.md).
