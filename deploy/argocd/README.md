# Argo CD plugin

piri runs in Argo CD as a [Config Management Plugin](https://argo-cd.readthedocs.io/en/stable/operator-manual/config-management-plugins/)
sidecar of `argocd-repo-server`. Argo CD calls `piri argocd generate`, which is
`piri render` with its inputs taken from Argo CD:

| piri input | Source |
|------------|--------|
| Package | The Application's `source.path` (a directory with `piri.yaml`, `spec.type: application`) |
| Release name | `ARGOCD_APP_NAME`, or the `release-name` parameter |
| Namespace | `ARGOCD_APP_NAMESPACE` (the Application's destination namespace) |
| Kube profile | `KUBE_VERSION` of the destination cluster, or the `kube-version` parameter |
| `ctx.kube.has()` extras | `KUBE_API_VERSIONS` of the destination cluster, unless `cluster-apis` is `"false"` |
| Values | `values-files` (array), then `values` (inline YAML), then `set` and `set-string` (maps, applied in key order) |
| Policy rule levels | `policy-file`: a `kind: Policy` file, like `piri render --policy` (must stay inside the repository) |

Rendering is the same pure pipeline as `piri render`: the output is
byte-identical for the same commit, parameters and cluster version.

## Install

1. Build and push the sidecar image: `docker build -f deploy/argocd/Dockerfile -t <registry>/piri-argocd:<version> .`
2. Set that image in `repo-server-patch.yaml`.
3. `kubectl apply -k deploy/argocd` into the namespace Argo CD runs in
   (`argocd` by default). This creates the `piri-cmp-plugin` ConfigMap and adds
   the `piri` sidecar to `argocd-repo-server`.

Applications whose path contains an application package are detected
automatically (`piri argocd discover`). To select the plugin explicitly, set
`spec.source.plugin.name: piri-v1`. See `application-example.yaml`.

## What Argo CD does differently from `piri apply`

Argo CD applies the rendered objects itself. Plain objects behave as with
`kubectl apply`, but the features whose semantics live in piri's applier
(docs/07) do not happen:

- phases are not applied in order, and their `wait`/`cleanup` settings are ignored;
- `@std//secrets.generated` Secrets are applied without data;
- pruning and history are Argo CD's, not piri's release store.

`piri render` marks these objects (`piri.dev/phase`, `piri.dev/generate`
annotations), and `piri argocd generate` prints the same render warnings to the
repo-server log. Use `ServerSideApply=true`, as piri itself applies with
server-side apply.
