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

piri doesn't contain a language server. Starlark editing comes from
`starlark-lsp`, the language server of the
[starlark-go fork](https://github.com/berkayoz/starlark-go) piri is built
on, which piri configures with files it generates:

```sh
piri project            # in a package: writes starlark-project.json and .piri/
```

- `starlark-project.json` tells `starlark-lsp` how the package's `load()`
  labels resolve (`//`, `@k8s`, `@std`, `@crd` and dependencies) and which
  names each file has predeclared (`ctx`, `Ctx`, `Values`, `T`, ...).
  `starlark-lsp` runs `piri project` again when `piri.yaml`, `piri.lock`,
  the schema or the CRDs change.
- Interface files (`.stari`) declare piri's types: `@k8s` and `@crd`
  objects and their dict forms (`ContainerDict`), with the Kubernetes
  field docs, the package's `Values`, and `ctx`.
- `.piri/schema/` holds the values JSON Schemas. Values files use them
  through [yaml-language-server](https://github.com/redhat-developer/yaml-language-server)
  with a modeline, as the scaffold's `tests/values/*.yaml` do:
  `# yaml-language-server: $schema=../../.piri/schema/values.schema.json`.
  Use `values.partial.schema.json` for layers and `release.schema.json` for
  Release files.
- `piri lint -o sarif` reports lint findings as SARIF, for editors' linter
  integrations and code scanning.

`starlark-lsp check` reports type errors from the command line, like
`piri lint`'s.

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
