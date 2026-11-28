# 04 — Starlark Runtime

piri embeds [`go.starlark.net`](https://github.com/google/starlark-go). This document defines the dialect, module resolution, the entrypoint contract, the `ctx` object and the built-in modules.

## Dialect

piri uses one fixed set of `syntax.FileOptions` for every package. Packages can't change them.

| Option | Value | Reason |
|--------|-------|--------|
| `Set` | on | `set()` is useful for de-duplication |
| `While` | **off** | Guarantees termination |
| `Recursion` | **off** | Guarantees termination |
| `TopLevelControl` | on | Allows top-level `if`/`for` when building constant tables |
| `GlobalReassign` | off | Module globals are assigned once |
| `LoadBindsGlobally` | off | `load()` bindings are file-local, so loads aren't re-exported |

Standard Starlark rules apply. In particular, **`load()` statements MUST be at the top level of a file**, and module globals are frozen once the module finishes loading. To include something conditionally, load it at the top of the file and call it inside the `if`, as the example below does.

## Module resolution

`load()` labels use one scheme, `@<repo>//<path>`, plus a shorthand for the current package:

| Label | Resolves to |
|-------|-------------|
| `//lib/deployment.star` | File in the **current package**, relative to its root |
| `@k8s//apps/v1`, `@k8s//networking.k8s.io/v1` | Generated constructors for a built-in Kubernetes API group/version |
| `@crd//monitoring.coreos.com/v1` | Generated constructors for CRDs declared in `crds.install`/`crds.typesOnly` of this package or a direct dependency |
| `@std//labels` | piri standard library module |
| `@<alias>//lib/x.star` | File in **dependency** `<alias>` (library or application) |
| `@<alias>` | Shorthand for the dependency's root `lib.star` (its public API by convention) |

`@k8s` and `@crd` paths are both **API group/version, as written in `apiVersion`**, so built-in and custom types are found the same way: `@k8s//rbac.authorization.k8s.io/v1` for `apiVersion: rbac.authorization.k8s.io/v1`, `@crd//cert-manager.io/v1` for `apiVersion: cert-manager.io/v1`. Two `@k8s` paths are special because they have no group name: `@k8s//core/v1` for the core group (whose `apiVersion` is a bare `v1`), and `@k8s//meta/v1` for the shared apimachinery types (`ObjectMeta`, `LabelSelector`), which belong to no group. The same paths are used by `s.k8s(groupversion, type)` in schemas.

Rules:

- Relative labels (`lib/x.star`, `../x.star`) are rejected. Always use `//`, so a file's meaning doesn't depend on where it's loaded from.
- A label can't escape the package root (`//../x.star` is an error).
- Load cycles are an error, with the cycle printed.
- Each `(package digest, path)` is compiled once and cached. Module globals are frozen, so sharing them is safe.

## Entrypoint contract

The entrypoint file MUST define `main(ctx)`. It MAY define `notes(ctx)`, which returns a string shown after a successful apply (the equivalent of Helm's `NOTES.txt`).

`main` returns a **list**. Each element can be:

| Element | Meaning |
|---------|---------|
| Typed object (from `@k8s`/`@crd` constructors) | One Kubernetes object |
| `dict` with `apiVersion` and `kind` | One untyped object (validated against OpenAPI during Normalize if the kind is known) |
| `list` | Flattened recursively |
| `None` | Skipped, so `x if cond else None` works |
| `phase(...)` | A lifecycle phase with its own objects ([07](07-releases-and-apply.md#lifecycle-phases)) |
| `RenderResult` from `ctx.deps.x.render()` | Its objects and phases are merged in |

Objects that aren't inside a `phase(...)` go into the default `main` phase.

## Example

```python
# main.star
load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Service", "ConfigMap")
load("@std//labels", "standard_labels", "selector_labels")
load("@std//names", "fullname")
load("@std//checksum", "config_hash")
load("//lib/workload.star", "web_container")
load("//lib/ingress.star", "ingress")

def main(ctx):
    v = ctx.values
    name = fullname(ctx)
    labels = standard_labels(ctx, component = "web")
    selector = selector_labels(ctx, component = "web")

    config = ConfigMap(
        metadata = {"name": name + "-config", "labels": labels},
        data = {"nginx.conf": ctx.files.read("files/nginx.conf")},
    )

    deploy = Deployment(
        metadata = {"name": name, "labels": labels},
        spec = {
            "replicas": v.replicas,
            "selector": {"matchLabels": selector},
            "template": {
                "metadata": {
                    "labels": labels,
                    "annotations": {"checksum/config": config_hash(config)},
                },
                "spec": {"containers": [web_container(ctx)]},
            },
        },
    )

    svc = Service(
        metadata = {"name": name, "labels": labels},
        spec = {
            "selector": selector,
            "ports": [{"name": "http", "port": 80, "targetPort": "http"}],
        },
    )

    return [
        config,
        deploy,
        svc,
        ingress(ctx, name) if v.ingress.enabled else None,
        ctx.deps.redis.render(values = v.redis.config) if v.redis.enabled else None,
    ]

def notes(ctx):
    if ctx.values.ingress.enabled:
        return "Visit https://%s" % ctx.values.ingress.host
    return "Run: kubectl port-forward svc/%s 8080:80 -n %s" % (fullname(ctx), ctx.release.namespace)
```

```python
# lib/workload.star
load("@k8s//core/v1", "Container")

def web_container(ctx):
    v = ctx.values
    return Container(
        name = "web",
        image = "%s:%s" % (v.image.repo, v.image.tag or ctx.package.app_version),
        imagePullPolicy = v.image.pullPolicy,
        ports = [{"name": "http", "containerPort": 8080}],
        env = [{"name": k, "value": val} for k, val in sorted(v.env.items())],
        resources = v.resources,
    )
```

## `ctx` reference

`ctx` is a frozen value. Everything on it is a pure input, so it all goes into the render cache key.

| Field | Type | Description |
|-------|------|-------------|
| `ctx.values` | frozen struct | Validated, defaulted values ([05](05-values-and-schema.md)). Attribute access (`v.image.tag`); `.get(key, default)`; `.to_dict()` |
| `ctx.release.name` | string | Release name |
| `ctx.release.namespace` | string | Release namespace |
| `ctx.package.name` / `.version` / `.app_version` | string | From `piri.yaml` |
| `ctx.kube.version` | struct | `.major`, `.minor`, `.patch`, `.string`; from the kube profile |
| `ctx.kube.has(api)` | function | `ctx.kube.has("monitoring.coreos.com/v1/ServiceMonitor")` → bool, from the profile's API resource list |
| `ctx.files.read(path)` | function | Read a file under `files/` as a string. Other paths are an error |
| `ctx.files.read_bytes(path)` | function | Same, as bytes |
| `ctx.files.glob(pattern)` | function | Sorted list of matching paths under `files/` |
| `ctx.deps.<alias>.render(values = {}, name = None)` | function | Render an application dependency ([06](06-rendering-and-transforms.md#rendering-dependencies)) |

### Deliberately absent

| Not provided | Reason |
|-------------|--------|
| Release revision / operation (install vs upgrade) | Would make output differ between install and upgrade, which causes churn in GitOps. Operation-specific behavior belongs in phase `when=` filters, which the applier evaluates |
| Cluster lookups (Helm `lookup`) | Breaks purity. Use `ctx.kube.has()` for capability checks, and generated secrets for "create once" data. See [12](12-roadmap.md#open-questions) |
| Time, randomness, environment variables, network, arbitrary file access | Determinism and sandboxing |

## Built-in modules

### Universe additions

These are available in every file without `load()`:

| Name | Description |
|------|-------------|
| `struct(**kwargs)` | Immutable record (from `starlarkstruct`) |
| `json.encode/decode/indent` | From `starlarkjson` |
| `yaml.encode(x)` / `yaml.decode(s)` / `yaml.decode_all(s)` | Canonical YAML (sorted keys) |
| `base64.encode/decode` | Standard encoding; `url = True` for URL-safe |
| `hash.sha256(s)` / `hash.fnv32(s)` | Hex digests, for checksums and name suffixes |
| `semver.parse(s)` / `semver.compare(a, b)` / `semver.matches(v, constraint)` | Version handling |
| `quantity.parse(s)` | Kubernetes resource quantities with arithmetic and comparison |
| `duration.parse(s)` | Go-style durations, as seconds |
| `warn(msg)` | Adds a render warning (shown, but doesn't fail) |
| `fail(msg)` | Standard Starlark. Aborts the render with a stack trace |
| `print(...)` | Goes to stderr only with `--debug`, prefixed `[pkg@ver file:line]` |

### `@k8s`: generated constructors

`internal/gen` generates one Starlark module per API group/version from the Kubernetes OpenAPI v3 spec, for each supported Kubernetes minor version (the last 4 minors at release time). Every **schema** gets a constructor, not just every kind: `Deployment`, `DeploymentSpec`, `Container`, `ObjectMeta`, `Probe`, and so on.

Behavior:

- **Field names are the API's camelCase names** (`imagePullPolicy`, not `image_pull_policy`). Package code then matches the Kubernetes docs, `kubectl explain` output and existing YAML, with nothing to translate.
- Top-level kinds set `apiVersion` and `kind` automatically.
- **Unknown fields fail immediately** at the call site, with a "did you mean" hint.
- **Nested dicts and lists are coerced** into typed values when assigned. `spec = {"replicas": 3}` is validated exactly like `DeploymentSpec(replicas = 3)`, so authors can write natural literals and still get checking.
- Scalar types are checked: string, integer, boolean, number, `int-or-string`, `Quantity` (string or number, parsed), `Time` (string, RFC 3339), enums where the spec has them.
- `x-kubernetes-preserve-unknown-fields` and `additionalProperties` are respected.
- **Required fields are checked during Normalize**, not at construction, so objects can be built up incrementally.
- Values are **mutable until frozen**: `deploy.spec.replicas = 5` and `deploy.metadata.labels["x"] = "y"` work, and the same checks apply on assignment. The value is frozen when `main` returns it.
- **Assignment copies.** A typed object owns its fields' values, whether they were given as dicts, lists or typed objects, so a `Container` reused in two Deployments gives two independent containers, and changing the original variable afterwards changes neither. This is unlike plain Starlark, where values are references, and matches how dicts are already converted on assignment: Kubernetes objects are data trees, and the output has no notion of two fields being the same object. To change an object after attaching it, go through the path (`deploy.spec.template.spec.containers[0].image = ...`), which returns the stored value. Plain Starlark values outside typed objects keep reference semantics.
- Methods: `.to_dict()`, `.copy()` (deep, unfrozen), `.merge(dict)` (recursive merge with the same validation).
- Fields that don't exist in the **selected kube profile's version** are unknown. `piri lint` evaluates a package against every minor in its `kube.versions` range to catch this early.

### `@crd`: CRD constructors

Generated at load time from the `openAPIV3Schema` of CRDs listed in `crds.install` / `crds.typesOnly` of the current package or its direct dependencies. Their objects behave the same as `@k8s` objects: unknown fields fail at the call site, nested dicts and lists are coerced and checked, and required fields are checked during Normalize. `metadata` is `ObjectMeta`. A package that just wants typed `ServiceMonitor` objects can depend on a small library package that ships the CRD in `typesOnly`.

Each module exports **one constructor per kind**, unlike `@k8s`, which exports every schema. This is a limitation of CRD schemas, not a choice:

- `@k8s` names come from the Kubernetes OpenAPI spec, where every schema is a named definition (`io.k8s.api.core.v1.Container`) that other schemas reference with `$ref`.
- A CRD's `openAPIV3Schema` has no such names. Kubernetes requires it to be a [structural schema](https://kubernetes.io/docs/tasks/extend-kubernetes/custom-resources/custom-resource-definitions/#specifying-a-structural-schema): one inline tree, where `$ref` isn't allowed. Generators such as controller-gen inline every Go type when they write the CRD, so a ServiceMonitor endpoint is just "the item schema of `spec.endpoints`"; its original type name (`Endpoint`) is lost.
- Exporting names would mean inventing them from paths (`ServiceMonitorSpecEndpoints`). Such names are long, change whenever a CRD moves a field, and can collide (`spec.fooBar` and `spec.foo.bar`).

Instead, a kind constructor's `type(path)` returns the constructor of the nested object schema at a field path. `[]` selects the items of a list or the values of a map:

```python
load("@crd//monitoring.coreos.com/v1", "ServiceMonitor")

Endpoint = ServiceMonitor.type("spec.endpoints[]")

def endpoint(port):
    e = Endpoint(port = port)   # checked here, like Container(...)
    e.interval = "30s"
    return e
```

Paths are the ones `kubectl explain` shows (`servicemonitor.spec.endpoints`). A path that doesn't exist, or that doesn't end at an object schema, is an error with a hint.

### `@std`: standard library

The standard library is embedded in the piri binary and versioned with it. Helper modules are plain Starlark: packages can read them, and they follow the recommended practices. `@std//schema` and `@std//lifecycle` are native, because they build values the Go pipeline consumes (compiled schemas and phases) rather than Kubernetes objects; their arguments are documented here and in [05](05-values-and-schema.md) and [07](07-releases-and-apply.md#lifecycle-phases).

| Module | Contents |
|--------|----------|
| `@std//labels` | `standard_labels(ctx, component=)` (the `app.kubernetes.io/*` set), `selector_labels(ctx, component=)` (stable subset) |
| `@std//names` | `fullname(ctx, suffix=None)`: release-aware, truncated to 63 chars with a hash suffix when truncated; `dns_label(s)` |
| `@std//checksum` | `config_hash(*objs)` for rollout-on-config-change annotations |
| `@std//images` | `parse(ref)`, `format(repo, tag=, digest=)` |
| `@std//probes` | `http(path, port, ...)`, `tcp(port)`, `exec(cmd)` |
| `@std//security` | `restricted_pod_security_context()`, `restricted_container_security_context()` (Pod Security "restricted" profile) |
| `@std//resources` | Helpers for building and comparing resource requirements |
| `@std//secrets` | `generated(name, keys)`: Secret whose data is generated once by the applier ([07](07-releases-and-apply.md#generated-secrets)) |
| `@std//lifecycle` | `phase(name, objects, order=, when=, wait=, cleanup=)` (native) |
| `@std//schema` | Schema DSL (`s.object`, `s.string`, ...) used in `schema.star` ([05](05-values-and-schema.md)) (native) |
| `@std//objects` | `find(objs, kind=, name=)`, `ref(obj)`, `with_namespace(objs, ns)` |

## Resource limits

| Limit | Default | Override |
|-------|---------|----------|
| Execution steps per render (`Thread.SetMaxExecutionSteps`) | 50,000,000 | `--max-steps`, capped at 10× default |
| Objects per render | 10,000 | `--max-objects` |
| Serialized output size | 64 MiB | `--max-output` |
| Size of any single file read through `ctx.files` | 4 MiB | — |
| Load depth | 64 | — |
| Dependency depth | 16 | — |

When a limit is exceeded, the render fails with the Starlark stack at that point. go.starlark.net has no memory limit, so memory exhaustion is a known gap. See [11](11-security.md#known-gaps).

## Determinism guarantees

- `dict` iteration in Starlark follows insertion order, which is deterministic.
- `ctx.values` maps preserve the order of the merged source. Authors SHOULD use `sorted(...)` when the order affects output (as the `env` example does). `piri lint` warns when a list built from map iteration over values ends up in a field where order matters.
- Output serialization is canonical regardless ([06](06-rendering-and-transforms.md#normalize)).
