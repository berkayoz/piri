# 06 — Rendering & Transforms

This document covers everything between `main(ctx)` returning and the object list being handed to the applier: dependency rendering, the consumer's post-render transforms, normalization and policy.

```mermaid
flowchart LR
    M["main(ctx)"] --> F[Flatten → phases]
    F --> T[Release transforms]
    T --> N[Normalize]
    N --> P[Policy]
    P --> O[RenderResult]
```

Dependency renders happen *inside* `main`, because they're function calls. Their results have already gone through the dependency's own Flatten step and come back as values.

## Rendering dependencies

```python
res = ctx.deps.redis.render(values = v.redis.config, name = None)
```

- `values`: a dict or values struct. It's validated against the dependency's schema with the precedence described in [05](05-values-and-schema.md#sources-and-precedence).
- `name`: the release name the dependency sees as `ctx.release.name`. It defaults to `"<parent release>-<alias>"`, so `myapp` + `redis` becomes `myapp-redis`. The namespace is always the parent's.
- The dependency gets its own `ctx`: its own package metadata, its own `files/`, and its own deps. It can't see the parent's values or files.
- `render()` is pure and memoized for identical arguments. A dependency can be rendered more than once with different `name`s, for example two Redis instances.

The return value is a `RenderResult`:

| Member | Description |
|--------|-------------|
| `res.objects()` | All objects (from every phase) as mutable typed copies |
| `res.phases()` | List of phase values |
| `res.filter(fn)` | New result keeping objects where `fn(obj)` is true |
| `res.map(fn)` | New result with `fn(obj)` applied; `fn` returns the object, a replacement, or `None` to drop it |
| `res.find(kind=, name=)` | First matching object or `None` |
| `res.notes` | The dependency's `notes(ctx)` output |

Returning `res` from `main` (or including it in the returned list) merges its phases into the parent's by name. Every object from a dependency gets the annotation `piri.dev/source: <alias>@<version>`, which transforms and diffs use.

```python
redis = ctx.deps.redis.render(values = v.redis.config)
# The parent can post-process its dependency, e.g. drop the dependency's NetworkPolicy:
redis = redis.filter(lambda o: o.kind != "NetworkPolicy")
```

## Flatten

The returned list is flattened ([04](04-starlark-runtime.md#entrypoint-contract)). Objects are grouped into phases: loose objects go into `main`, and any `CustomResourceDefinition` outside an explicit phase is moved to the built-in `crds` phase.

## Release transforms

Transforms are the **consumer's** escape hatch for changing what the author didn't expose. They're declared in the Release file ([07](07-releases-and-apply.md#release-file)), stored in each revision, and re-applied on every upgrade. That makes them persistent, unlike a one-off `kubectl patch`.

```yaml
spec:
  transforms:
    # 1. Strategic merge patch
    - patch:
        target: {kind: Deployment, name: myapp}
        merge:
          spec:
            template:
              spec:
                nodeSelector: {pool: web}

    # 2. RFC 6902 JSON patch
    - patch:
        target: {kind: Service, name: myapp}
        json:
          - {op: add, path: /metadata/annotations/service.beta.kubernetes.io~1aws-load-balancer-internal, value: "true"}

    # 3. Common metadata
    - labels: {team: payments}
      annotations: {owner: payments@example.com}
      target: {}                       # empty selector = all objects

    # 4. Starlark function
    - starlark:
        file: transforms/sidecar.star  # relative to the Release file
        function: transform            # default: transform
        args: {image: "ghcr.io/acme/log-shipper:2.1"}

    # 5. Remove objects
    - drop:
        target: {kind: PodDisruptionBudget}
```

Transforms run **in order**, after the full result (including dependencies) is assembled.

### Target selectors

All fields are optional and combined with AND:

| Field | Matches |
|-------|---------|
| `group`, `version`, `kind` | GVK (`kind` supports `*` globs) |
| `name`, `namespace` | Globs |
| `labelSelector` | Standard Kubernetes label selector string |
| `phase` | Phase name |
| `source` | Dependency alias (`redis`), or `self` for the root package |

A patch target that matches **zero objects is an error** by default, because it usually means the package changed underneath the transform. Set `optional: true` on the transform to allow it.

### Starlark transforms

```python
# transforms/sidecar.star
load("@k8s//core/v1", "Container")

def transform(objs, ctx, args):
    for o in objs:
        if o.kind in ("Deployment", "StatefulSet"):
            o.spec.template.spec.containers.append(Container(
                name = "log-shipper",
                image = args.image,
            ))
    return objs
```

- They run in the same sandbox as packages, with the same limits.
- `objs` is a mutable list of typed objects (unknown kinds come through as untyped dicts). The function returns the new list and can add, remove or replace objects.
- `ctx` here has `release`, `kube` and `values`, but no `deps` and no `files`. Transforms can `load()` `@k8s`, `@crd`, `@std`, and other files next to the transform file.

## Normalize

Normalization makes the output canonical and catches structural errors. Each step is visible in `piri render`. Nothing is added later at apply time.

1. **Namespace.** Namespaced kinds with no `metadata.namespace` get the release namespace. Cluster-scoped kinds that have a namespace set are an **error**. Scope comes from the kube profile, or from the CRD for custom kinds.
2. **Ownership metadata.** Every object gets:
   - label `app.kubernetes.io/managed-by: piri`
   - label `piri.dev/release: <name>`
   - annotation `piri.dev/release-namespace: <namespace>`
   - annotation `piri.dev/phase: <phase>`
   This is top-level object metadata only, never pod templates, so piri doesn't trigger rollouts.
3. **Typing.** Untyped dict objects of known kinds are validated against the profile's OpenAPI schema. Unknown kinds (no CRD in the profile or package) produce a warning, or an error under `--strict-kinds`.
4. **Required fields** are checked on all typed objects.
5. **Duplicates.** Two objects with the same `group/kind/namespace/name` are an **error** that names both origins (file:line, or dependency alias).
6. **Ordering.** Phases are sorted by `order`. Within a phase, objects are sorted by kind wave ([07](07-releases-and-apply.md#ordering-within-a-phase)), then namespace, then name.
7. **Canonical serialization.** Map keys are sorted, empty maps and lists the author set explicitly are kept, `null` fields are dropped, and integers stay integers. `piri render` prints `---`-separated documents and a `# Source: <pkg>@<ver> <file>:<line>` comment above each one (`--no-source-comments` removes them).

## Policy

Policy runs on the final normalized objects. Rules have stable IDs so they can be configured.

### Built-in rules

| ID | Default | Rule |
|----|---------|------|
| `PIRI001` | warn | Container image uses `:latest` or no tag |
| `PIRI002` | warn | Container without memory limit or CPU/memory requests |
| `PIRI003` | warn | Privileged container, `hostNetwork`, `hostPID` or `hostPath` volume |
| `PIRI004` | warn | Deployment/StatefulSet with no readiness probe |
| `PIRI005` | error | Secret data containing a value marked `sensitive` that also appears in a ConfigMap |
| `PIRI006` | warn | Workload selector labels not a subset of template labels |
| `PIRI007` | error | Object in a namespace other than the release namespace, unless the package declares `spec.multiNamespace: true` |

### Configuration and custom rules

The person installing the package configures policy, either in the Release file or in a shared `policy.yaml` referenced with `--policy`:

```yaml
spec:
  policy:
    rules:
      PIRI001: error
      PIRI004: off
    starlark:
      - file: policy/org.star
```

```python
# policy/org.star
def check(obj, ctx):
    if obj.kind == "Service" and obj.spec.get("type") == "LoadBalancer":
        if "team" not in obj.metadata.get("labels", {}):
            return [violation("ORG001", "error", "LoadBalancer Services need a team label")]
    return []
```

Packages can't relax the consumer's policy. A package can only declare its own expectations through lint, for example by failing its tests.

Policy is deliberately simple. Organizations that already run Kyverno or Gatekeeper keep enforcement in the cluster. piri's policy is for fast feedback before apply.

## Output formats

`piri render -o`:

- `yaml` (default): multi-document stream, phases in order, with phase boundaries marked by `# Phase: <name>` comments.
- `json`: `{"phases": [{"name": ..., "objects": [...]}], "notes": ...}`
- `dir=<path>`: one file per object, `<phase>/<NN>-<kind>-<name>.yaml`, which suits committing rendered manifests to Git.
- `inventory`: one line per object, `phase group/kind namespace/name`.
