# piri

piri is a Kubernetes package manager. Packages are written in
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

- A misspelled field fails at the call site, with a suggestion.
- Values are validated against the package schema, and errors name the file
  and line that set them.
- Rendering is hermetic and byte-for-byte deterministic.
- Packages are tested with snapshot cases and Starlark tests, against
  Kubernetes 1.34–1.37.
- Packages are published to OCI registries, and dependencies are locked by
  digest.
- Rendered output works with `kubectl apply`, Flux or Argo CD. You can also
  install it with `piri apply`, which gives you phases, waits, pruning and
  rollback.

## Install

piri needs Go 1.27 or later. From a checkout:

```sh
make install    # installs piri into $(go env GOPATH)/bin
```

## Usage

Write and test a package:

```sh
piri init myapp                  # scaffold a package
piri render myapp --set replicas=3 -n prod
piri lint myapp                  # render every test case and run policy
piri test myapp                  # snapshot cases and tests/*_test.star
piri fmt myapp
```

Publish and consume it from a registry:

```sh
piri login ghcr.io -u USER --password-stdin
piri deps update myapp           # resolve dependencies, write piri.lock
piri push myapp oci://ghcr.io/acme
piri lint myapp --against oci://ghcr.io/acme/myapp:1.3.0  # breaking schema changes
piri show values oci://ghcr.io/acme/myapp:1.4.0
piri render oci://ghcr.io/acme/myapp --version ^1.4 -f prod.yaml
```

Install it into a cluster:

```sh
piri diff myapp ./myapp -f prod.yaml -n web     # server-side dry-run plan
piri apply myapp ./myapp -f prod.yaml -n web --create-namespace
piri apply -f release.yaml                      # a kind: Release file kept in Git
piri status myapp -n web --drift
piri rollback myapp 3 -n web
piri uninstall myapp -n web
```

Sign and verify packages by digest with
[cosign](https://github.com/sigstore/cosign). A package's signature also
covers its embedded `piri.lock`, so verifying the package verifies its whole
dependency tree:

```sh
cosign sign ghcr.io/acme/myapp@sha256:...
cosign verify ghcr.io/acme/myapp@sha256:... --certificate-oidc-issuer ... --certificate-identity-regexp ...
```

### Go library

```go
r := piri.NewRenderer(piri.WithCache(dir), piri.WithKubeVersion("1.34"))
res, err := r.Render(ctx, piri.RenderRequest{
    Package: "oci://ghcr.io/acme/myapp:1.4.0", // or a directory or .piri.tgz
    Values:  []piri.ValuesSource{piri.File("prod.yaml"), piri.Set("replicas=3")},
    Release: piri.ReleaseInfo{Name: "myapp", Namespace: "web"},
})
```

## Editor support

`piri-lsp` is a language server for piri packages, a separate binary from
the CLI. Install it with `make install-lsp` and configure your editor to run
`piri-lsp` over stdio for `*.star` and YAML files. It offers:

- completion and hover docs for `@k8s` and `@crd` constructors and fields,
  `ctx`, the schema DSL, `@std` and `load()` labels;
- completion, hover and validation of values files against the package's
  schema: `tests/values/*.yaml`, `values*.yaml` in a package, Release files
  with a local `spec.package` and the files they list in `spec.valuesFiles`;
- go to definition, including from a values key or `ctx.values.x` to its
  entry in `schema.star`, and from `@k8s` types and fields to generated,
  documented stubs, and go to type definition (e.g. from `spec` to
  `IngressSpec`);
- syntax errors and undefined names while you type, and `piri lint`
  findings when a file is opened or saved.
- formatting (as `piri fmt`), signature help, auto-import (completion adds
  the `load()`), quick fixes, organize loads, and document and workspace
  symbols;
- find references, rename, highlights and call hierarchy, for names across
  files and for values fields across `schema.star`, `ctx.values` uses,
  tests and values files.

## Examples

- [webapp](examples/webapp): a web app with Redis, a migration phase, a
  generated secret, snapshot cases and Starlark tests.
- [monitoring](examples/monitoring): a library of typed `ServiceMonitor`
  objects built from a bundled CRD.
- [podinfo](examples/podinfo) (which depends on [redis](examples/redis)),
  [metrics-server](examples/metrics-server) and
  [cert-manager](examples/cert-manager): ports of popular Helm charts.

## Documentation

The design documents are in [docs/](docs/README.md). The command reference
is in [docs/09-cli.md](docs/09-cli.md).

## Development

```sh
make check          # gofmt, piri fmt, go vet, go test
make update-golden  # accept changes to the examples/webapp golden output
make gen-types      # regenerate the Kubernetes type and docs bundles (needs network)
hack/e2e-kind.sh    # apply end-to-end suite on kind
```

## License

[Apache 2.0](LICENSE)
