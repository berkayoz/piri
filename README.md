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

**M0 (render core)**, **M1 (testing and local dependencies)**, **M2
(distribution)** and **M3 (releases and apply)** are implemented. See [CHANGELOG.md](CHANGELOG.md) for what was
built and how it differs from the design, and
[docs/12-roadmap.md](docs/12-roadmap.md) for the plan. piri renders, tests,
packages and publishes packages (signed with cosign), with `path:` and OCI dependencies,
CRD types, policy rules and release transforms. Rendered output works with
`kubectl apply`, Flux or Argo CD, and `piri apply` installs, upgrades, rolls
back and uninstalls releases itself, with phases, waits, pruning, generated
secrets and a revision history in the cluster. The Helm bridge of docs/08 (M4) is
postponed; its implementation is on the `helm-bridge` branch.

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
bin/piri schema export myapp     # values schema as JSON Schema 2020-12
```

Distribution (OCI registries):

```sh
bin/piri login ghcr.io -u USER --password-stdin
bin/piri deps update myapp       # resolve ref: dependencies, write piri.lock
bin/piri package myapp           # reproducible myapp-1.4.0.piri.tgz
bin/piri push myapp oci://ghcr.io/acme                   # lint, push; prints ...@sha256:<digest>
bin/piri lint myapp --against oci://ghcr.io/acme/myapp:1.3.0   # breaking schema changes
bin/piri show values oci://ghcr.io/acme/myapp:1.4.0      # commented values.yaml, no code run
bin/piri render oci://ghcr.io/acme/myapp --version ^1.4 -f prod.yaml
bin/piri deps list myapp -o refs  # pinned references of every OCI dependency
```

Releases (cluster):

```sh
bin/piri diff myapp ./myapp -f prod.yaml -n web        # server-side dry-run plan
bin/piri apply myapp ./myapp -f prod.yaml -n web --create-namespace
bin/piri apply -f release.yaml                         # kind: Release file in Git
bin/piri status myapp -n web --drift
bin/piri history myapp -n web
bin/piri rollback myapp 3 -n web
bin/piri uninstall myapp -n web
hack/e2e-kind.sh                                       # apply suite on kind, Kubernetes 1.34-1.37
```

piri doesn't sign or verify; like OCI Helm charts, packages are signed and
verified with [cosign](https://github.com/sigstore/cosign), by digest:

```sh
cosign sign ghcr.io/acme/myapp@sha256:...
cosign verify ghcr.io/acme/myapp@sha256:... --certificate-oidc-issuer ... --certificate-identity-regexp ...
```

A signature covers the package's embedded `piri.lock`, which pins every
dependency by digest, so verifying a published package covers its whole tree.

The same pipeline is available as a Go library:

```go
r := piri.NewRenderer(piri.WithCache(dir), piri.WithKubeVersion("1.34"))
res, err := r.Render(ctx, piri.RenderRequest{
    Package: "oci://ghcr.io/acme/myapp:1.4.0", // or a directory or .piri.tgz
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

[hack/publish-examples.sh](hack/publish-examples.sh) publishes all of them to
a registry (turning `path:` into `ref:` dependencies) and signs them with
cosign, and [hack/verify-examples.sh](hack/verify-examples.sh) verifies them
with cosign and renders the verified digests; the `publish-examples` workflow
runs both against GHCR with keyless signing.

## Development

```sh
make check          # gofmt, piri fmt, go vet, go test
make update-golden  # accept changes to examples/webapp render output
make gen-types      # regenerate the Kubernetes type bundle (needs network)
```

Design documents live in [docs/](docs/README.md).
