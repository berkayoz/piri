# podinfo

[podinfo](https://github.com/stefanprodan/podinfo) is a small Go web application
used to demo and test Kubernetes deployments. This package is a native piri port of
the **podinfo Helm chart 6.17.0** (`charts/podinfo`, appVersion 6.17.0, Apache-2.0):
the objects are built with typed `@k8s`/`@crd` constructors, not text templates.

```sh
piri render examples/podinfo
piri render examples/podinfo --set redis.enabled=true
piri render examples/podinfo --set serviceMonitor.enabled=true \
  --api-versions monitoring.coreos.com/v1/ServiceMonitor
piri test examples/podinfo
```

## Objects

| Object | When |
|--------|------|
| Deployment | always |
| Service | `service.enabled` (default) |
| ServiceAccount | `serviceAccount.enabled` |
| Ingress | `ingress.enabled` |
| HorizontalPodAutoscaler (autoscaling/v2) | `hpa.enabled`; the Deployment then has no `replicas` |
| PodDisruptionBudget | `podDisruptionBudget.minAvailable` or `.maxUnavailable` set and `replicaCount > 1` |
| ServiceMonitor | `serviceMonitor.enabled` and the cluster serves `monitoring.coreos.com/v1/ServiceMonitor` |
| cert-manager Certificate | `certificate.create` and the cluster serves `cert-manager.io/v1/Certificate` |
| Redis ConfigMap, Deployment, Service | `redis.enabled`, rendered by the [`redis`](../redis) package |

When `serviceMonitor.enabled` or `certificate.create` is set but the kube profile
doesn't serve the API, nothing is rendered and a warning says so. Offline profiles
only list built-in APIs, so pass `--api-versions` (or render against the cluster's
API list, e.g. with the Argo CD plugin).

## Dependencies

- [`redis`](../redis) (`path: ../redis`): an application package with the chart's
  Redis cache. With `redis.enabled`, podinfo renders it with
  `ctx.deps.redis.render(values = redis.config)`, so its release name is
  `<release>-redis`, and passes `--cache-server=tcp://<redis Service>:<port>`, read
  from the rendered Service. All of the redis package's values can be set under
  `redis.config` (see its README). With `serviceAccount.enabled`, Redis runs as
  podinfo's ServiceAccount, as in the chart, unless `redis.config.serviceAccountName` is set.
- [`monitoring`](../monitoring) (`path: ../monitoring`): a library with the typed
  `ServiceMonitor`.
- `crds/certificates.cert-manager.io.yaml`: the cert-manager v1.21.3 `Certificate`
  CRD, under `spec.crds.typesOnly` (types for `@crd//cert-manager.io/v1`, never installed).

## Values

Names follow the chart's `values.yaml`. Every value is documented in `schema.star`
(`doc=`), and unknown keys are errors.

| Value | Default | Description |
|-------|---------|-------------|
| `replicaCount` | `1` | Pods; the HPA's `minReplicas` with `hpa.enabled` |
| `logLevel` | `info` | `debug`, `info`, `warn`, `error`, `fatal`, `panic` |
| `host`, `backend`, `backends`, `prefix` | unset, unset, `[]`, `/` | Bind address, `/echo` backend(s), HTTP path prefix |
| `image.repository` / `.tag` / `.pullPolicy` / `.pullSecrets` | `ghcr.io/stefanprodan/podinfo` / appVersion / `IfNotPresent` / `[]` | Image |
| `ui.color` / `.message` / `.logo` | `#34577c` / `""` / `""` | UI settings (env vars) |
| `faults.delay` / `.error` / `.unhealthy` / `.unready` | `false` | Fault injection |
| `service.*` | ClusterIP; http 9898, metrics 9797, grpc 9999 | `enabled`, `type`, ports (`metricsPort`/`grpcPort` 0 disables), `nodePort`, `hostPort`, `trafficDistribution`, `externalTrafficPolicy`, `annotations`, `additionalLabels` |
| `h2c.enabled`, `config.path`, `config.name` | `false`, `""`, `""` | podinfo flags |
| `extraArgs`, `extraEnvs` | `[]` | Extra command-line flags, extra `EnvVar`s |
| `tls.*` | disabled, port 9899, `/data/cert` | HTTPS from a Secret (`secretName`, default `<fullname>-tls`), `hostPort` |
| `spiffe.*` | disabled | SPIFFE mTLS on the TLS port (CSI socket, authorized IDs, backend mTLS) |
| `certificate.*` | disabled | cert-manager Certificate for the TLS Secret (`issuerRef`, `dnsNames`) |
| `hpa.*` | disabled, max 10 | `cpu` (%), `memory`, `requests` (per-pod targets) |
| `cache` | unset | External Redis (`tcp://host:port`) |
| `redis.enabled`, `redis.config` | `false`, `{}` | Bundled Redis and its values |
| `serviceAccount.enabled` / `.name` / `.imagePullSecrets` | `false` / fullname / `[]` | ServiceAccount |
| `securityContext`, `podSecurityContext` | unset | Container and pod security contexts |
| `ingress.*` | disabled, host `podinfo.local` | `className`, `hosts[].paths[]`, `tls[]`, `annotations`, `additionalLabels` |
| `serviceMonitor.*` | disabled, `15s` | `interval`, `additionalLabels` |
| `resources` | requests `1m`/`16Mi`, limit `128Mi` memory | Container resources |
| `nodeSelector`, `tolerations`, `affinity`, `priorityClassName`, `podAnnotations`, `topologySpreadConstraints` | empty | Scheduling and pod metadata |
| `podDisruptionBudget.minAvailable` / `.maxUnavailable` | unset | Int or percentage |
| `probes.readiness`, `probes.liveness`, `probes.startup` | chart values; startup off (`enable`) | Probe timings |

`validate()` rejects: `spiffe.enabled` without `tls.enabled`, `spiffe.backendMTLS`
without `spiffe.enabled`, `spiffe.backendIDs` without `spiffe.backendMTLS` (the chart
`fail`s on these too); `cache` together with `redis.enabled`; `ingress.enabled` with no
hosts or without the Service; `serviceMonitor.enabled` without the Service;
`hpa.enabled` with `replicaCount` 0 or `maxReplicas < replicaCount`; both PDB fields
set; and two of the HTTP, metrics, gRPC and TLS ports being equal.

## Differences from the Helm chart

Not ported:

- **Helm hooks** (`hooks.*`): Jobs that sleep and exit, for testing Helm's hook
  machinery. piri has lifecycle phases instead, and porting test Jobs that only exercise
  Helm hook semantics (rollback and delete hooks have no piri equivalent yet) adds nothing.
- **Helm tests** (`templates/tests/*`, `faults.testFail`, `faults.testTimeout`): piri
  has no `helm test` equivalent yet (`piri test-release` is on the roadmap); the
  package's own tests are `tests/`.
- **Gateway API routes** (`httpRoute.*`, `grpcRoute.*`): Gateway API kinds are CRDs that
  piri doesn't bundle, and no library package ships their types yet. They can be added
  like the Certificate (types-only CRD, rendered when `ctx.kube.has()` is true).
- **`nameOverride`, `fullnameOverride`, `namespaceOverride`** (used by the chart's helpers,
  not in its `values.yaml`): names come from `@std//names.fullname` (same rule as the
  chart: `<release>-podinfo`, or the release name if it contains `podinfo`), and
  everything is in the release namespace (policy PIRI007).
- **`redis.repository`, `redis.tag`, `redis.imagePullSecrets`** moved to
  `redis.config.image.repository`, `.tag` and `.pullSecrets` (the redis package's values).

Behavior changes:

- **Labels**: the `app.kubernetes.io/*` set from `@std//labels` (`name: podinfo`,
  `instance: <release>`, `version`), plus piri's ownership labels. The chart selects on
  `app.kubernetes.io/name: <fullname>` and sets `helm.sh/chart`; Redis objects use
  `app: <fullname>-redis` in the chart.
- **Memory limit by default** (`128Mi`): the chart sets requests only, which policy
  PIRI002 flags. Values that set part of `resources` merge over the default.
- **`service.nodePort` has no default**: the chart's `31198` applies to every NodePort
  release, so two releases collide. Unset lets Kubernetes pick; set it to get the chart's behavior.
- **ServiceMonitor and Certificate need the API**: the chart renders them whenever
  enabled. Here they are skipped with a warning when the profile lacks the API.
- **`serviceAccount.name` without `enabled`** runs the pods as that existing
  account; the chart ignores the name unless `enabled`.
- **`topologySpreadConstraints` without a `labelSelector`** get podinfo's selector
  labels; the chart passes them through, which spreads nothing.
- **Redis**: a separate package (see its README for its own differences: a restricted
  security context and a `maxMemory` value).
- **Ingress**: `className` unset omits `ingressClassName` (the chart renders an empty value);
  TLS entries without `secretName` omit it.
- **NOTES**: the ClusterIP hint port-forwards to the container's `httpPort`; the chart
  uses `service.externalPort`, which is wrong when the two differ.
- `--cache-server` is the redis package's real Service name and port, so it follows
  `redis.config.service.port`.

## Known piri limitations hit by this port

- `@crd` types come only from CRDs the package (or a direct dependency) ships, so
  typed cert-manager `Certificate` objects need a copy of the CRD in
  `crds/` (`typesOnly`, never installed).

