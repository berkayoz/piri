# metrics-server

[Metrics Server](https://github.com/kubernetes-sigs/metrics-server) collects CPU and
memory usage from kubelets and serves it as the `metrics.k8s.io` API, which the
Horizontal and Vertical Pod Autoscalers and `kubectl top` use.

This package is a native piri port of the upstream Helm chart
[`metrics-server` 3.14.0](https://github.com/kubernetes-sigs/metrics-server/tree/metrics-server-helm-chart-3.14.0/charts/metrics-server)
(app version 0.9.0, Apache-2.0). It's written in Starlark with typed objects: no
template text was copied. It supports Kubernetes 1.34 to 1.37.

```sh
piri render examples/metrics-server -n kube-system
piri render examples/metrics-server -n kube-system --set podDisruptionBudget.enabled=true --set podDisruptionBudget.minAvailable=1 --set replicas=2
piri render examples/metrics-server -n kube-system --set metrics.enabled=true --set serviceMonitor.enabled=true \
  --api-versions monitoring.coreos.com/v1/ServiceMonitor
piri test examples/metrics-server
```

Install it in `kube-system`, as upstream recommends. Other namespaces work too (see
[Namespaces](#namespaces)).

## What it renders

| Object | When |
|--------|------|
| ServiceAccount | `serviceAccount.create` |
| ClusterRole `system:<fullname>` (node metrics, pods, nodes, namespaces, configmaps) and its ClusterRoleBinding | `rbac.create` |
| ClusterRole `system:<fullname>-aggregated-reader` (aggregated into `admin`, `edit` and `view`) | `rbac.create` |
| ClusterRoleBinding `<fullname>:system:auth-delegator` to `system:auth-delegator` | `rbac.create` |
| RoleBinding `<fullname>-auth-reader` to `extension-apiserver-authentication-reader`, **in kube-system** | `rbac.create` |
| Service (port `https`) and Deployment | always |
| APIService `v1beta1.metrics.k8s.io`, pointing at the Service | `apiService.create` |
| cert-manager Issuer (self-signed) and Certificate | `tls.type: cert-manager` (no Issuer with `existingIssuer.enabled`) |
| PodDisruptionBudget | `podDisruptionBudget.enabled` |
| addon-resizer sidecar, its ConfigMap, ClusterRole/Binding and Role/Binding | `addonResizer.enabled` (RBAC also needs `rbac.create`) |
| ServiceMonitor (through the [`monitoring`](../monitoring) library) | `serviceMonitor.enabled` and the cluster serves `monitoring.coreos.com/v1/ServiceMonitor` |

## Values

[`schema.star`](schema.star) documents every value. Names follow the chart's `values.yaml`, except where
listed under [Differences](#differences-from-the-helm-chart).

| Value | Default | Description |
|-------|---------|-------------|
| `image.repository` / `image.tag` / `image.pullPolicy` | `registry.k8s.io/metrics-server/metrics-server` / `v` + appVersion / `IfNotPresent` | Image |
| `replicas` | `1` | Use 2 with `podDisruptionBudget` and `topologySpreadConstraints` for HA |
| `containerPort` | `10250` | `--secure-port`; must not be 10250 with `hostNetwork.enabled` |
| `kubelet.preferredAddressTypes` | `[InternalIP, ExternalIP, Hostname]` | `--kubelet-preferred-address-types` |
| `kubelet.useNodeStatusPort` | `true` | `--kubelet-use-node-status-port` |
| `kubelet.insecureTLS` | `false` | `--kubelet-insecure-tls` (kind, minikube) |
| `metricResolution` | `15s` | `--metric-resolution`, at least 10s |
| `args` | `[]` | Extra flags, after the managed ones. Managed flags are rejected here |
| `apiService.create` / `insecureSkipTLSVerify` / `caBundle` | `true` / `true` / `""` | APIService; `caBundle` is PEM, the package base64-encodes it |
| `tls.type` | `metrics-server` | `metrics-server` (self-signed by metrics-server), `cert-manager`, `existingSecret` |
| `tls.certManager.*`, `tls.existingSecret.name` | | Certificate options; the existing Secret's name |
| `metrics.enabled` | `false` | `--authorization-always-allow-paths=/metrics` |
| `serviceMonitor.*` | disabled, `1m`, `10s` | `enabled`, `additionalLabels`, `interval`, `scrapeTimeout`, `metricRelabelings`, `relabelings` |
| `podDisruptionBudget.*` | disabled | `enabled`, `minAvailable` or `maxUnavailable`, `unhealthyPodEvictionPolicy` |
| `hostNetwork.enabled` | `false` | Host network, for overlays the API server can't reach |
| `addonResizer.*` | disabled | pod_nanny sidecar image, resources and `nanny` estimator settings |
| `resources` | requests `100m` / `200Mi` | metrics-server container resources |
| `securityContext`, `podSecurityContext`, `hostUsers` | restricted, `{}`, unset | Security contexts |
| `priorityClassName` | `system-cluster-critical` | Empty for none |
| `nodeSelector`, `tolerations`, `affinity`, `topologySpreadConstraints`, `dnsConfig`, `schedulerName` | empty | Scheduling. A spread constraint without `labelSelector` gets the pod's selector labels |
| `serviceAccount.*`, `rbac.create`, `service.*` | | As in the chart |
| `nameOverride`, `fullnameOverride`, `commonLabels`, `podLabels`, `podAnnotations`, `deploymentAnnotations` | | As in the chart |
| `livenessProbe`, `readinessProbe`, `updateStrategy`, `revisionHistoryLimit`, `imagePullSecrets`, `extraVolumes`, `extraVolumeMounts`, `tmpVolume` | | As in the chart |

`validate()` rejects combinations that the chart renders but that can't work:

- a flag in `args` that the package already sets (`--secure-port`, `--metric-resolution`, ...): use the typed value;
- `metricResolution` under 10s;
- `hostNetwork.enabled` with `containerPort: 10250` (the kubelet's port), or with `hostUsers: false`;
- `apiService.caBundle` together with `insecureSkipTLSVerify: true` (the API server rejects it);
- `tls.type: cert-manager` with injector annotations and `insecureSkipTLSVerify: true` or a `caBundle`;
- `tls.type: existingSecret` without `tls.existingSecret.name`;
- an enabled PodDisruptionBudget with neither or both of `minAvailable` and `maxUnavailable`;
- `serviceMonitor.enabled` without `metrics.enabled` (the chart silently renders nothing).

## Namespaces

Every aggregated API server reads the `extension-apiserver-authentication` ConfigMap
in `kube-system`, so the RoleBinding to `extension-apiserver-authentication-reader` must
be in `kube-system` whatever the release namespace. The package declares
`spec.multiNamespace: true` so that policy rule PIRI007 allows it. That RoleBinding is
the only object outside the release namespace. Installed in `kube-system`, everything is
in the release namespace.

## Lint and policy warnings

`piri lint` reports warnings, all expected:

- **PIRI002** (no memory limit), on every case except `ha`: upstream deliberately sets
  only requests (100m CPU, 200Mi memory) because metrics-server's memory grows with the
  cluster size, and a limit gets it OOM-killed on large clusters. Set
  `resources.limits.memory` for your cluster (the `ha` case does).
- **PIRI003** (hostNetwork), in the `host-network` case: that's what the option does.
- **PIRI004** (no readiness probe) for the `metrics-server-nanny` container in the
  `addon-resizer` case: addon-resizer has no health endpoint, and the chart sets no probe.
- **`warning[eval]`** in the `metrics` case: `serviceMonitor.enabled` is set, but the
  offline profile doesn't serve the ServiceMonitor API, so the package says it skipped
  it instead of skipping it silently.

## Differences from the Helm chart

- **Typed kubelet and resolution values replace `defaultArgs`.** The chart's
  `defaultArgs` list becomes `kubelet.preferredAddressTypes`, `kubelet.useNodeStatusPort`,
  `kubelet.insecureTLS` (new) and `metricResolution`; `--cert-dir=/tmp` is always set.
  `args` still appends free-form flags, but can't repeat a managed one.
- **`tls.type: helm` is not supported.** It generates a certificate with
  `genSelfSignedCert` and reuses it through `lookup`, neither of which a pure render can
  do. Use `cert-manager` or `existingSecret`, or the default (metrics-server's own
  self-signed certificate with `insecureSkipTLSVerify`). `tls.helm.*` and
  `tls.existingSecret.lookup` are gone too; with `existingSecret`, pass the CA as
  `apiService.caBundle`. (The chart's `existingSecret` lookup never takes effect anyway:
  it assigns to a shadowed variable.)
- **cert-manager objects are typed.** The Certificate and Issuer CRDs from cert-manager
  v1.21.3 are in [`crds/`](crds) as `typesOnly` (not installed), so the objects are
  validated. They get the package labels; the chart gives the Certificate only
  `tls.certManager.labels` and the Issuer none. cert-manager must be installed.
- **No PodSecurityPolicy** (`rbac.pspEnabled`): PSP doesn't exist on Kubernetes ≥ 1.25.
- **No `namespaceOverride`**: the release namespace is the namespace (`-n`).
- **Labels**: no `helm.sh/chart`; `app.kubernetes.io/managed-by` is `piri`, plus piri's
  ownership labels and annotations. The pod template has the selector labels and
  `podLabels` only, as in the chart.
- **`topologySpreadConstraints` without a `labelSelector` get the pod's selector
  labels**; the chart renders them as given, which matches no pods.
- **Probes and the security context can't be removed** by setting them to `null`:
  in piri, `null` on a schema field resets it to its default. `null` on a key inside
  them (e.g. `livenessProbe.initialDelaySeconds: null`) removes that key.
- **`serviceMonitor` needs the ServiceMonitor API**: it's rendered only when the
  cluster (or `--api-versions`) serves `monitoring.coreos.com/v1/ServiceMonitor`, and
  the package warns when it skips it. Relabelings are typed (`action`, `sourceLabels`,
  `regex`, ...).
- **Stricter values**: unknown keys are errors, and the cross-field checks listed
  under [Values](#values) fail the render instead of producing objects the API server
  rejects or that silently do nothing.
- **addon-resizer** works as in the chart. Note that it patches the Deployment's
  resources at run time, so the next `piri apply` (or Argo CD sync) resets them, as a
  `helm upgrade` does.
- `notes()` replaces `NOTES.txt` with a short status and a check command.
