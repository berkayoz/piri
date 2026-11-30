# cert-manager

[cert-manager](https://cert-manager.io) as a native piri package: the controller,
the webhook and the CA injector, with their RBAC, admission webhook configurations,
the startupapicheck Job and, optionally, the CRDs, PodDisruptionBudgets,
NetworkPolicies and a ServiceMonitor.

It is ported from the official Helm chart (`deploy/charts/cert-manager` in
github.com/cert-manager/cert-manager, Apache-2.0) at **v1.21.3**, the package's
`appVersion`. The Starlark is written from scratch; no template text is copied.
Value names follow the chart, so most chart values files work unchanged.

```sh
piri render examples/cert-manager -n cert-manager
piri render examples/cert-manager -n cert-manager --set crds.enabled=true
piri render examples/cert-manager -n cert-manager \
  --set prometheus.servicemonitor.enabled=true \
  --api-versions monitoring.coreos.com/v1/ServiceMonitor
piri test examples/cert-manager
```

With the defaults, release `cert-manager` in namespace `cert-manager` renders the same
objects as `helm template cert-manager ... -n cert-manager` of the chart, apart from
the differences listed below. That was checked object by object for the
`default`, `ha`, `crds-enabled` and `customized` cases in `tests/values/`.

## Layout

| Path | Contents |
|------|----------|
| `schema.star` | Values schema and cross-field `validate()` |
| `main.star` | Assembles the components, the `crds` and `startupapicheck` phases, and `notes()` |
| `lib/names.star` | Names, labels and image references shared by the components |
| `lib/component.star` | The ServiceAccount, config ConfigMap, pod spec, Deployment, PDB and NetworkPolicy helpers shared by the components |
| `lib/rbac.star` | Role/ClusterRole (+binding) constructors |
| `lib/controller.star`, `lib/webhook.star`, `lib/cainjector.star`, `lib/startupapicheck.star` | One module per component |
| `lib/controller_rbac.star` | The controller's RBAC |
| `lib/crds.star` | The CRDs, when enabled |
| `lib/servicemonitor.star` | The ServiceMonitor (typed through the `monitoring` library, `../monitoring`) |
| `files/cert-manager.crds.yaml` | `cert-manager.crds.yaml` from the v1.21.3 release, unchanged (1 MB) |
| `files/NOTES.txt` | The text `notes()` prints after an install (the chart's `NOTES.txt`) |

## Values

`schema.star` documents every value (`doc=`); `piri show values` (planned) will print it as a commented values file. The main values:

| Value | Default | Description |
|-------|---------|-------------|
| `global.imagePullSecrets`, `global.nodeSelector`, `global.commonLabels`, `global.priorityClassName`, `global.runtimeClassName`, `global.revisionHistoryLimit`, `global.hostUsers` | empty | Settings for every component |
| `global.rbac.create` / `global.rbac.aggregateClusterRoles` | `true` / `true` | RBAC objects; aggregation of the view/edit roles into the built-in roles |
| `global.logLevel` | `2` | `--v` of every component |
| `global.leaderElection.namespace` (+ `leaseDuration`, `renewDeadline`, `retryPeriod`) | `kube-system` | Where the Leases and their Roles live (see [Namespaces](#namespaces)) |
| `crds.enabled` / `crds.keep` | `false` / `true` | Install the CRDs; keep them (see [CRDs](#crds)) |
| `installCRDs` | `false` | Deprecated alias of `crds.enabled` (warns) |
| `imageRegistry` / `imageNamespace` | `quay.io` / `jetstack` | Image prefix; `<component>.image.{name,repository,tag,digest,pullPolicy}` per component. Tags default to the appVersion |
| `fullnameOverride` | unset | Base name instead of `<release>-cert-manager` |
| controller (top level): `replicaCount`, `strategy`, `image`, `serviceAccount`, `config`, `featureGates`, `extraArgs`, `extraEnv`, `extraContainers`, `resources`, `securityContext`, `containerSecurityContext`, `volumes`, `volumeMounts`, `podLabels`, `podAnnotations`, `deploymentAnnotations`, `service*`, `nodeSelector`, `affinity`, `tolerations`, `topologySpreadConstraints`, `podDnsPolicy`, `podDnsConfig`, `hostAliases`, `livenessProbe`, `podDisruptionBudget`, `networkPolicy`, `enableServiceLinks`, `runtimeClassName` | as in the chart | Pod and container settings |
| controller flags: `clusterResourceNamespace`, `maxConcurrentChallenges`, `enableCertificateOwnerRef`, `dns01RecursiveNameservers[Only]`, `disableAutoApproval`, `approveSignerNames`, `ingressShim.*`, `http_proxy`/`https_proxy`/`no_proxy` | as in the chart | Controller arguments and environment |
| `webhook.*` | as in the chart | The same pod settings, plus `timeoutSeconds`, `securePort`, `hostNetwork`, `serviceType`, `loadBalancerIP`, `url.host`, `{validating,mutating}WebhookConfiguration.namespaceSelector`, `*WebhookConfigurationAnnotations`, `livenessProbe`, `readinessProbe`, `enableClientVerification`, `clientCAFile`, `apiserverClientCertSubjects` |
| `cainjector.*` | `enabled: true` | The same pod settings |
| `startupapicheck.*` | `enabled: true` | `timeout`, `backoffLimit`, `ttlSecondsAfterFinished`, `jobAnnotations`, `extraArgs`, `rbac.annotations`, `serviceAccount`, pod settings |
| `acmesolver.image`, `acmesolver.runtimeClassName` | | The HTTP01 solver pods the controller creates |
| `prometheus.enabled` | `true` | Metrics Services and ports; `prometheus.io/*` pod annotations unless a ServiceMonitor is rendered |
| `prometheus.servicemonitor.*` | `enabled: false` | `namespace`, `prometheusInstance`, `path`, `targetPort`, `interval`, `scrapeTimeout`, `labels`, `annotations`, `honorLabels` |

Unlike Helm, unknown keys are errors, and values are type-checked (Kubernetes
types such as `affinity`, `tolerations` or `resources` against the OpenAPI schema).
`validate()` rejects what the chart rejects (`installCRDs` together with
`crds.enabled`, or with `crds.keep: false`), plus `minAvailable` together with
`maxUnavailable` in a PodDisruptionBudget, an empty image name without a
`repository`, and `webhook.hostNetwork` with the default `securePort` 10250 (the
kubelet's port; the chart only warns about it in a comment).

## CRDs

piri's own model is `spec.crds.install`: CRDs that are always installed in the
`crds` phase. The chart installs the CRDs only when `crds.enabled` is set (off by
default, because many users install them separately). So that the package can do
both, the CRDs are **not** listed in `spec.crds.install`. They ship as the
release's `cert-manager.crds.yaml` under `files/`, and `lib/crds.star` renders
them with `yaml.decode_all(ctx.files.read(...))` only when `crds.enabled` (or the
deprecated `installCRDs`) is true. CRDs outside a phase go to the built-in `crds`
phase (order -100), which runs, and waits for `Established`, before `main`.

The file's metadata is replaced with the chart's CRD labels for this release
(`app.kubernetes.io/instance` is the release name; in the release file it's
hard-coded to `cert-manager`) and `global.commonLabels`.

`crds.keep` replaces Helm's `helm.sh/resource-policy: keep`. piri already
keeps CRDs when they disappear from a render and on uninstall, unless
`--prune-crds` / `--keep-crds=false` is passed (docs/07). With `crds.keep: true` the CRDs
also get `piri.dev/prune: "false"`, which keeps them even then.

The file is 1 MB (the `ctx.files` limit is 4 MiB per file). Rendering with
the CRDs takes about 0.06 s, against 0.02 s without them.

cert-manager's own types aren't used from Starlark, so the CRDs aren't in
`spec.crds.typesOnly` either.

## Namespaces

The leader-election Roles and RoleBindings go to `global.leaderElection.namespace`,
which defaults to `kube-system` as in the chart. Policy rule PIRI007 rejects objects
outside the release namespace unless the package declares `spec.multiNamespace: true`,
so this package declares it. Defaulting the leader-election namespace to the release
namespace instead would have changed where running cert-manager installations keep
their Leases, which would make migrating a Helm release awkward. Set
`global.leaderElection.namespace` to the release namespace to keep every
namespaced object there. `prometheus.servicemonitor.namespace` also relies on
`multiNamespace`.

## startupapicheck

The chart runs the Job, its ServiceAccount and its Role/RoleBinding as Helm
`post-install` hooks with `before-hook-creation,hook-succeeded` deletion. piri has
no hooks, so they are the `startupapicheck` phase:

```python
phase("startupapicheck", objects, order = 10, when = ["install"], wait = "complete", cleanup = "on_success")
```

- `order = 10`: after `main` (0). `main` waits for its Deployments to be ready, so
  the check runs once the webhook is up, as the post-install hook does.
- `when = ["install"]`: only on install, like `post-install`.
- `wait = "complete"`: the install fails if the check fails (`on_failure` is `abort`).
- `cleanup = "on_success"`: deleted on success (`hook-succeeded`). Phase objects
  are replaced on each run, which is what `before-hook-creation` does.

The chart's `helm.sh/hook*` defaults for `startupapicheck.jobAnnotations`,
`.rbac.annotations` and `.serviceAccount.annotations` are empty here.

## ServiceMonitor

The ServiceMonitor is typed through the `monitoring` library (`../monitoring`,
which ships the Prometheus Operator CRD in `typesOnly`). It is rendered only when
`prometheus.servicemonitor.enabled` is set **and** the cluster serves
`monitoring.coreos.com/v1/ServiceMonitor` (`ctx.kube.has(API)`; offline, pass
`--api-versions monitoring.coreos.com/v1/ServiceMonitor`). If the flag is set but
the API is missing, the render warns, and the pods keep their `prometheus.io`
annotations. The chart would render the ServiceMonitor anyway and fail at install.

It uses the `@crd//monitoring.coreos.com/v1` constructor directly rather than the
library's `service_monitor()` helper. The chart's ServiceMonitor selects the three
Services with `matchExpressions` and scrapes by `targetPort`, because the webhook
Service names its metrics port `metrics`, not `http-metrics`. The helper only
supports `matchLabels` and `port`.

## Differences from the Helm chart

- **Labels**: no `helm.sh/chart` label, and `app.kubernetes.io/managed-by` is `piri`
  (added by piri). The `app`, `app.kubernetes.io/name` (`cert-manager`, `webhook`,
  `cainjector`, `startupapicheck`), `instance`, `component` and `version` labels and every
  selector are the chart's, so the Deployments' immutable selectors match an existing
  Helm install.
- **Hooks → phases**: startupapicheck is a phase (see above); its `helm.sh/hook`
  annotations are gone.
- **CRDs**: rendered from `files/` into the `crds` phase; `crds.keep` maps to
  `piri.dev/prune: "false"` (see above).
- **ServiceMonitor** only when the API is served (see above).
- **Not ported**:
  - `podSecurityPolicy` and the PSP objects (PSP was removed in Kubernetes 1.25, and
    this package needs 1.34 or newer).
  - `prometheus.podmonitor` (the `monitoring` library has no PodMonitor type). With
    no PodMonitor, the metrics Services are always rendered when `prometheus.enabled`.
  - `prometheus.servicemonitor.endpointAdditionalProperties` (free-form; use a
    release transform).
  - `extraObjects` (piri consumers add objects with release transforms).
  - `namespace` (deploy into another namespace than the release's): the release
    namespace is used. `nameOverride` (only `fullnameOverride` is supported), the
    deprecated per-component `image.registry`, `creator` and the umbrella-chart
    `enabled` key.
  - Helm `tpl` evaluation of ServiceAccount annotation keys and values.
- **Small differences**: names longer than 63 characters are shortened with a hash
  suffix (`@std//names`) instead of being cut. Values with Helm-only types (a
  `logLevel` of `""` to omit `--v`) aren't accepted. `--acme-http01-solver-runtime-class-name`
  isn't quoted (the chart puts quotes inside the argument). The rendered `config.yaml`
  ConfigMaps hold the same YAML, indented differently.

## Lint warnings

`piri lint` reports no errors. Its warnings are expected:

- **PIRI002** (no resource requests or memory limit) on every container with the
  defaults: the chart leaves `resources` empty on purpose. cert-manager's memory use
  grows with the number of Certificates and Secrets in the cluster, so there's no
  good default. The `ha` and `customized` cases set resources and don't warn.
- **PIRI004** (no readiness probe) on the controller and cainjector, as in the chart.
  Both are leader-elected controllers that serve no traffic apart from metrics. The
  cainjector has no health endpoint, and the controller's `/livez` is for liveness.
- **PIRI003** (hostNetwork) in the `customized` case, which sets `webhook.hostNetwork`.
- **The ServiceMonitor warning** in the `customized` case, which enables it on a profile
  without the monitoring API. The `servicemonitor` case adds the API with
  `# piri:test api-versions=...` and renders it.
- **`s.any()`** for `config`, `webhook.config` and `cainjector.config`: these are
  cert-manager's versioned component configuration files (`ControllerConfiguration`
  and so on), passed through as in the chart and validated by the components at
  startup.

## Tests

`tests/values/` holds the snapshot cases: `default`, `crds-enabled`, `servicemonitor`, `ha`,
`customized`, and the expect-error cases `installcrds-conflict` and `pdb-conflict`.
`tests/main_test.star` covers the phase order and options of startupapicheck, CRDs
toggled by values, the webhook configurations pointing at the webhook Service and its CA
Secret, the leader-election namespace, RBAC and approval toggles, PDBs, the ServiceMonitor
with and without the API, config files, images, validation errors and policy. Everything
runs against Kubernetes 1.34 to 1.37.
