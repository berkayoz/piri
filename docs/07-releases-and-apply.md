# 07 — Releases & Apply

Most of the work, and most of the trust, is in this part: turning rendered objects into cluster state safely, recording what was done, and undoing it.

## Release file

A release can be fully described on the command line (`piri apply myapp oci://... -f prod.yaml`) or declared in a file that's checked into Git. The Release file is a **client-side** document, not a CRD.

```yaml
apiVersion: piri.dev/v1alpha1
kind: Release
metadata:
  name: myapp
  namespace: web
spec:
  package: oci://ghcr.io/acme/myapp:1.4.0   # or a local path, or @sha256:... digest pin
  verify: true                              # require a valid signature (see 11)
  valuesFiles: [values/common.yaml, values/prod.yaml]
  values:
    replicas: 3
  transforms: []                            # see 06
  policy: {}                                # see 06
  apply:
    timeout: 10m
    atomic: false                           # roll back automatically on failure
    forceConflicts: false
    prune: true
  history:
    max: 10
```

`piri apply -f release.yaml`. Command-line flags override the file.

## Release storage

Each **revision** is stored as a Secret in the release namespace:

```
name:   piri.release.v1.<release>.v<revision>
type:   piri.dev/release.v1
labels: piri.dev/owner=piri, piri.dev/release=<release>, piri.dev/revision=<n>, piri.dev/status=<status>
data:
  release: <gzip(JSON)>
```

The revision payload:

```jsonc
{
  "name": "myapp", "namespace": "web", "revision": 4,
  "status": "deployed",              // pending-install | pending-upgrade | pending-rollback | deployed | failed | superseded | uninstalling | uninstalled
  "operation": "upgrade",
  "package": {"ref": "oci://ghcr.io/acme/myapp:1.4.0", "digest": "sha256:...", "name": "myapp", "version": "1.4.0"},
  "values": { ... },                 // merged user values (not defaults), sensitive fields included
  "transforms": [ ... ],             // inline copies; Starlark transform sources embedded
  "policy": { ... },
  "profile": {"kubeVersion": "1.31.2", "apiResourcesDigest": "sha256:..."},
  "piriVersion": "0.6.0",
  "renderDigest": "sha256:...",      // hash of canonical rendered output
  "manifest": "<canonical rendered YAML>",
  "inventory": [
    {"group": "apps", "kind": "Deployment", "namespace": "web", "name": "myapp", "phase": "main", "hash": "sha256:..."}
  ],
  "notes": "...",
  "startedAt": "...", "finishedAt": "...",
  "error": null
}
```

- **Why a Secret?** It needs no CRD (so no cluster-admin to install), it's covered by existing RBAC and encryption at rest, and it's a model Helm users already know. A CRD-based store is an open question ([12](12-roadmap.md#open-questions)).
- **Size.** When the compressed payload exceeds 900 KiB, it's split into `...v<n>.part-<k>` Secrets, and the first one lists the parts.
- **History.** After a successful operation, revisions beyond `history.max` (default 10) are deleted, oldest first. The latest `deployed` revision is never deleted.
- **The full rendered manifest is stored** so that rollback and drift detection work even if the package has been deleted from the registry or piri's render behavior has changed.

## Locking

Every mutating operation takes a `coordination.k8s.io/v1` Lease named `piri-lock-<release>` in the release namespace. The holder identity is `user@host/pid` and the TTL is 2 minutes, renewed while the operation runs. A second operation fails immediately with the holder's identity. `piri unlock <release>` breaks a stale lock after asking for confirmation.

Helm leaves releases stuck in `pending-*` after a crash. In piri, if a Lease has expired and the latest revision is `pending-*`, the next operation marks that revision `failed` and continues.

## Kube profile at apply time

Before rendering, `piri apply` discovers the server version and API resources and builds a kube profile. The render is therefore the same as `piri render --profile <dumped profile>` (`piri kube-profile dump` writes that file). The profile digest is recorded in the revision, so diffs are explainable when a cluster upgrade changes the output.

## Plan & diff

```
piri diff -f release.yaml
```

1. Render (pure).
2. Load the latest `deployed` revision, if there is one.
3. For each new object, run a **server-side apply dry-run** (`dryRun=All`, field manager `piri`) to get the exact object the server would store, including defaulting and mutating webhooks.
4. Diff each dry-run result against the live object. `metadata.managedFields`, `resourceVersion`, `generation`, `uid` and `status` are stripped, and Secret values are masked.
5. Compute **prune candidates**: objects in the previous inventory but not in the new render.
6. Report **SSA conflicts** (fields owned by another manager) with the other manager's name.

The output is grouped by phase: `+` create, `~` update with a unified diff, `-` delete (prune). `piri diff --exit-code` returns 2 when there are changes, for CI. `piri apply` prints the same plan and asks for confirmation when stdin is a TTY, unless `--yes` is passed.

## Apply

### Server-side apply

- Every object is applied with SSA, field manager **`piri`**.
- Conflicts **fail** by default and list the conflicting fields and managers. `--force-conflicts` takes ownership. Common case: an HPA owns `spec.replicas`. The recommended fix is for the package to omit `replicas` when autoscaling is enabled, and piri prints a hint for this case.
- Fields piri previously applied but no longer renders are removed by SSA semantics automatically. There's no 3-way merge annotation (`last-applied-configuration`).
- Immutable-field errors (Job templates, Service `clusterIP`, StatefulSet `volumeClaimTemplates`, `selector`s) are reported with the field name. `--replace-immutable` deletes and recreates the affected object (dangerous, so it's listed explicitly in the plan).

### Ordering within a phase

Objects in a phase are applied in **waves**. A wave is applied in parallel (bounded concurrency, default 10), and the next wave starts once the current one is accepted by the API server:

| Wave | Kinds |
|------|-------|
| 0 | `CustomResourceDefinition` (then wait for `Established`) |
| 1 | `Namespace` |
| 2 | `ServiceAccount`, `Role`, `ClusterRole`, `RoleBinding`, `ClusterRoleBinding`, `PriorityClass`, `StorageClass`, `ResourceQuota`, `LimitRange`, `NetworkPolicy` |
| 3 | `ConfigMap`, `Secret`, `PersistentVolume`, `PersistentVolumeClaim` |
| 4 | `Service`, custom resources (unknown kinds) |
| 5 | `Deployment`, `StatefulSet`, `DaemonSet`, `ReplicaSet`, `Pod`, `Job`, `CronJob` |
| 6 | `Ingress`, `HorizontalPodAutoscaler`, `PodDisruptionBudget`, `APIService` |
| 7 | `MutatingWebhookConfiguration`, `ValidatingWebhookConfiguration`, `ValidatingAdmissionPolicy*` |

Webhook configurations come last so a webhook whose backing Service isn't ready yet can't block the rest of the install. Uninstall uses the reverse order.

A package author who needs a different order uses **phases**, not per-object weights.

## Lifecycle phases

Phases replace Helm hooks. A phase is a named, ordered group of objects with explicit semantics, declared in package code:

```python
load("@std//lifecycle", "phase")
load("@k8s//batch/v1", "Job")

def main(ctx):
    migrate = Job(metadata = {"name": fullname(ctx) + "-migrate"}, spec = {...})
    smoke = Job(metadata = {"name": fullname(ctx) + "-smoke"}, spec = {...})
    return [
        phase("migrate", [migrate], order = -10, when = ["install", "upgrade"],
              wait = "complete", cleanup = "on_success"),
        app_objects(ctx),                           # implicit "main" phase, order 0
        phase("smoke-test", [smoke], order = 10, when = ["install", "upgrade"],
              wait = "complete", cleanup = "before_next", on_failure = "continue"),
    ]
```

### Phase options

| Option | Values | Default | Meaning |
|--------|--------|---------|---------|
| `order` | int | `0` | Phases run in ascending order. Built-ins: `crds` = -100, `main` = 0. Ties are broken by name |
| `when` | list of `install`, `upgrade`, `rollback`, `uninstall` | `["install", "upgrade", "rollback"]` | Operations in which the phase runs. Phases with `uninstall` run *before* deletion starts |
| `wait` | `"ready"`, `"complete"`, `"none"` | `"ready"` | `ready`: kstatus `Current` for all objects. `complete`: Jobs succeeded and other objects ready |
| `timeout` | duration | release `apply.timeout` | Per-phase wait timeout |
| `cleanup` | `"never"`, `"on_success"`, `"always"`, `"before_next"` | `"never"` | When the phase's objects are deleted |
| `on_failure` | `"abort"`, `"continue"` | `"abort"` | `continue` records a warning and proceeds |

### Persistent vs ephemeral objects

- Objects in phases with `cleanup = "never"` are **persistent**. They're part of the inventory and are diffed, pruned and uninstalled normally.
- Objects in phases with any other `cleanup` are **ephemeral**. They're recorded in the revision but excluded from pruning. Each time the phase runs, any existing object with the same identity is **deleted and recreated**, which solves the immutable-Job problem without random names. `before_next` keeps the last run's object (and its logs) until the next run.

### Failure

When a phase fails (a wait times out, a Job fails, or the API rejects an object):

1. Later phases are skipped, and pruning is skipped.
2. The revision is recorded as `failed` with the error and the phase that failed.
3. With `atomic: true`, piri immediately runs a rollback to the previous `deployed` revision, and that rollback is recorded as its own revision.

## Waiting

Readiness uses **kstatus** (`sigs.k8s.io/cli-utils/pkg/kstatus`). It understands built-in workloads and any resource that follows the standard `Ready`/`observedGeneration` conventions. Progress is streamed:

```
phase main  [3/5 ready]  Deployment/myapp 2/3 replicas updated · StatefulSet/myapp-redis-master 0/1
```

An object can opt out with annotation `piri.dev/wait: "false"`. This is the only behavior-changing annotation, and it exists so that consumers can set it through a transform.

## Pruning

After every phase succeeds:

1. Prune set = persistent objects in the previous deployed inventory − objects in the new render.
2. Objects are skipped (and reported) when:
   - the live object's `piri.dev/release` label is no longer this release (someone else took it over),
   - it has annotation `piri.dev/prune: "false"`,
   - it's a `CustomResourceDefinition` or `Namespace`, unless `--prune-crds` / `--prune-namespaces`. Deleting these destroys data.
3. The rest is deleted in reverse wave order with `propagationPolicy=Background` (`--cascade=foreground` waits for dependents).

## Generated secrets

Helm charts use `randAlphaNum` plus `lookup` to generate a password once. Both break determinism. piri moves generation to the applier:

```python
load("@std//secrets", "generated")

generated(fullname(ctx) + "-auth", keys = {
    "password": {"length": 32, "charset": "alnum"},
    "token":    {"length": 64, "charset": "hex"},
})
```

This renders a Secret with **no data** and an annotation `piri.dev/generate: <json spec>`, so `piri render` stays deterministic. At apply time:

- If the Secret doesn't exist, piri generates the values with `crypto/rand` and creates it.
- If it exists, the keys that are already present are **left untouched**. Only missing keys are generated, so adding a key later works. Generated keys are excluded from the SSA patch, so they never show in diffs (`~ <generated>`).
- Uninstall deletes the Secret like any other object. `piri.dev/prune: "false"` or `keep = True` in `generated()` keeps it.

## Rollback

```
piri rollback myapp 3
```

- Creates a **new** revision (N+1) from the stored inputs and **stored manifest** of revision 3. It does **not** re-render by default. Rollback must not depend on the registry or on piri's current rendering behavior. `--rerender` re-renders revision 3's inputs instead.
- Phases run with `operation = rollback`, so `when` filters apply. A `migrate` phase limited to `["install", "upgrade"]` doesn't run on rollback.
- Prune is computed against the current revision as usual.

## Uninstall

```
piri uninstall myapp [--keep-history] [--keep-crds=true]
```

1. Run phases that include `uninstall` in `when`.
2. Delete persistent inventory objects in reverse wave order, then remaining ephemeral objects.
3. CRDs and Namespaces are kept unless `--keep-crds=false` / `--delete-namespaces`.
4. Wait for deletion (`--wait`, default on with timeout).
5. Delete release Secrets, unless `--keep-history`, in which case the latest revision is marked `uninstalled`.

## Adoption of existing objects

On install, if an object already exists and isn't labeled for this release:

- Without flags, piri **fails** and lists the objects.
- With `--adopt`, piri applies with force on its own fields, adds ownership labels, and records the object in the inventory. A later uninstall deletes it.

Helm-managed objects are a special case of adoption, covered in [08](08-helm-interop.md#migrating-helm-releases).

## Namespaces

`--create-namespace` creates the release namespace if it's missing. That namespace is **not** in the inventory and isn't deleted on uninstall. A package that needs to manage its namespace (labels, quotas) renders the `Namespace` object itself.
