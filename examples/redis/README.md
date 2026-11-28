# redis

A single-node, in-memory **Redis cache** (ConfigMap, Deployment, Service), written
natively in piri. It is a port of the Redis templates of the **podinfo Helm chart
6.17.0** (`charts/podinfo/templates/redis/*`, Redis 8.8.0), split out as its own
application package so [`podinfo`](../podinfo) can depend on it
(`ctx.deps.redis.render(...)`) and other packages can reuse it.

```sh
piri render examples/redis
piri render examples/redis --set maxMemory=100mb --set maxMemoryPolicy=allkeys-lfu
piri test examples/redis
```

Redis is configured as a bounded cache: `maxmemory` with an eviction policy, no RDB
snapshots, no AOF, an `emptyDir` data directory. Restarting the pod empties the cache.
The Deployment uses the `Recreate` strategy, so two pods never run side by side.
Clients connect to `tcp://<fullname>:<service.port>` without a password.

## Values

| Value | Default | Description |
|-------|---------|-------------|
| `image.repository` / `.tag` / `.pullPolicy` / `.pullSecrets` | `docker.io/redis` / appVersion (`8.8.0`) / `IfNotPresent` / `[]` | Image |
| `maxMemory` | `64mb` | `maxmemory` in Redis units; must not exceed the memory limit |
| `maxMemoryPolicy` | `allkeys-lru` | `maxmemory-policy` |
| `extraConfig` | `[]` | Extra `redis.conf` lines |
| `service.port` | `6379` | Service port |
| `resources` | requests `100m`/`32Mi`, limits `1000m`/`128Mi` | Container resources (the chart's) |
| `serviceAccountName` | unset | ServiceAccount to run as |
| `podAnnotations`, `nodeSelector`, `tolerations`, `affinity` | empty | Pod metadata and scheduling |
| `podSecurityContext`, `securityContext` | non-root (UID/GID 999), no privilege escalation, all capabilities dropped, read-only root filesystem | Security contexts |

`validate()` rejects a `maxMemory` above the container memory limit (Redis would be
OOM-killed before it starts evicting).

## Differences from the Helm chart

- **A separate package**: the chart renders Redis inline with `redis.enabled`. podinfo
  still has `redis.enabled`, and this package's values are under `redis.config`.
- **Names**: the release name is `<podinfo release>-redis` (piri's default for
  dependencies), so the objects are named `<release>-redis`; the chart uses
  `<podinfo fullname>-redis`. They are the same for the default release name `podinfo`.
- **Labels**: `app.kubernetes.io/name: redis` and `instance: <release>` instead of
  `app: <fullname>-redis`.
- **Configurable**: `maxMemory`, `maxMemoryPolicy`, `extraConfig`, `service.port`,
  `resources`, scheduling values and security contexts. The chart hard-codes
  `maxmemory 64mb`, `allkeys-lru` and the resources, which stay the defaults.
- **Security**: the chart runs `redis-server` as root (it bypasses the image's
  entrypoint, which would drop privileges). This package runs as the image's `redis`
  user (999) with a restricted security context and `automountServiceAccountToken: false`.
  The data directory is the image's `/data` (an `emptyDir`), so the root filesystem can
  be read-only; the chart mounts its `emptyDir` at `/var/lib/redis`, which Redis doesn't use.
- **Config checksum**: `checksum/config` is the hash of the rendered ConfigMap
  (`@std//checksum`), not of the template text.
