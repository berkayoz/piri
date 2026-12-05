# 05 — Values & Schema

People installing a package configure it with **values**: plain YAML or JSON. Package authors define a **schema** that declares, documents, defaults and validates those values. Consumers never have to write Starlark.

## Sources and precedence

From lowest to highest precedence:

1. **Schema defaults** from the package's `schema.star` (or `default` keywords in `values.schema.json`).
2. **Values passed by a parent package**, when rendered as a dependency (`ctx.deps.x.render(values = ...)`).
3. **Release values files**, in order: `spec.valuesFiles` in a Release file, then each `-f/--values` flag.
4. **Inline release values**: `spec.values` in a Release file.
5. **Command-line overrides**, in order: `--set key=value` (type-inferred), `--set-string`, `--set-json key='{"a":1}'`, `--set-file key=path`.

There are no separate defaults in a `values.yaml`. The schema is the single source of truth for defaults. `piri show values <pkg>` generates a commented `values.yaml` from the schema, so consumers can still start from a familiar file.

### Merge semantics

- Maps merge recursively.
- Lists are **replaced**, never concatenated.
- `null` **removes** a key from every lower layer, defaults included:
  - on a schema field (an `s.object` field, or a whole `s.k8s`, `s.map` or scalar field) it resets the field to its schema default, e.g. `resources: null`;
  - on a key inside a map value (an `s.map` entry, a key inside an `s.k8s` or `s.any` value) it deletes the key, even when the key comes from the default, e.g. `resources.limits.cpu: null` removes a default CPU limit. A map left empty stays as `{}`.

  `None` in values passed from Starlark (`ctx.deps.x.render(values = ...)`) works the same way. Defaults are the lowest layer, so values that set part of a map default merge over it.
- `--set` paths use dot notation with escaping: `--set 'podAnnotations.prometheus\.io/scrape=true'`. List indexes (`a[0]`) are supported. Type inference: `true`/`false` → bool, integers → int, everything else → string. Use `--set-string` to force a string.

### Strictness

**Unknown keys are an error** by default, wherever the schema doesn't explicitly allow additional properties. Helm silently ignores typos like `replicaCount` vs `replicas`, and piri rejects them with a hint:

```
error[values]: unknown key ".replicaCount" (from prod.yaml:3)
  = hint: did you mean ".replicas"?
```

## Schema DSL: `schema.star`

`schema.star` MUST define a global `schema` and MAY define `validate(values)`. The file is evaluated in the same sandbox, but can only load `@std//schema`, `@k8s`, `@crd`, and dependency schemas. It can't load package code, so the schema stays independent of rendering logic.

```python
# schema.star
load("@std//schema", "s")

schema = s.object(
    replicas = s.int(default = 1, minimum = 0, doc = "Number of web pods."),
    image = s.object(
        repo = s.string(default = "ghcr.io/acme/myapp"),
        tag = s.string(default = "", doc = "Image tag. Empty means appVersion."),
        pullPolicy = s.enum("Always", "IfNotPresent", "Never", default = "IfNotPresent"),
    ),
    env = s.map(s.string(), default = {}, doc = "Extra environment variables."),
    resources = s.k8s("core/v1", "ResourceRequirements", default = {
        "requests": {"cpu": "100m", "memory": "128Mi"},
        "limits": {"memory": "256Mi"},
    }),
    podAnnotations = s.map(s.string(), default = {}),
    ingress = s.object(
        enabled = s.bool(default = False),
        className = s.string(optional = True),
        host = s.string(format = "hostname", optional = True),
        tls = s.bool(default = True),
    ),
    adminPassword = s.string(optional = True, sensitive = True,
                             doc = "If unset, a password is generated on install."),
    redis = s.object(
        enabled = s.bool(default = True),
        config = s.dep("redis", default = {"auth": {"enabled": True}}),
    ),
)

def validate(v):
    errors = []
    if v.ingress.enabled and not v.ingress.host:
        errors.append(s.error(".ingress.host", "required when ingress.enabled is true"))
    return errors
```

### Types

| Constructor | JSON Schema | Notes |
|-------------|-------------|-------|
| `s.string(min_len=, max_len=, pattern=, format=)` | `string` | Formats: `hostname`, `uri`, `email`, `duration`, `quantity`, `image`, `dns-label` |
| `s.int(minimum=, maximum=)` | `integer` | |
| `s.number(minimum=, maximum=)` | `number` | |
| `s.bool()` | `boolean` | |
| `s.enum(*values)` | `enum` | |
| `s.list(item, min_items=, max_items=, unique=)` | `array` | |
| `s.map(value)` | `object` + `additionalProperties` | Free-form keys |
| `s.object(**fields, additional = False)` | `object` | Closed by default |
| `s.one_of(*schemas)` | `oneOf` | |
| `s.any()` | `{}` | Escape hatch; discouraged, and `piri lint` warns |
| `s.k8s(groupversion, type)` | Embedded OpenAPI schema | Reuses Kubernetes types, e.g. resources, tolerations, affinity |
| `s.crd(groupversion, type)` | Embedded CRD schema | Same, for CRD types |
| `s.dep(alias)` | The dependency's exported schema | See below |

Common keyword arguments on every type:

- `default`: implies the value is never `None` in `ctx.values`.
- `optional = True`: no default. The value is `None` when unset.
- `doc`: a Markdown description, exported as `description` and shown in generated `values.yaml` comments.
- `sensitive = True`: see [Sensitive values](#sensitive-values).
- `deprecated = "message"`: warns when set.
- `examples = [...]`

A field with neither `default` nor `optional = True` is **required**.

### Cross-field validation

`validate(values)` receives the merged, defaulted, frozen values and returns a list of `s.error(path, message)` (or plain strings). An empty list or `None` means valid. It runs after per-field validation, so it can assume the types are correct.

### Exposing dependency values

`s.dep("redis")` embeds the dependency's exported schema at that key. Users can then set `redis.config.*` in their values with full validation, and the parent forwards it explicitly:

```python
ctx.deps.redis.render(values = v.redis.config)
```

The `default` on `s.dep` holds the parent's preferred overrides of the dependency's own defaults. The precedence is: dependency schema defaults < parent `s.dep` default < user values.

A parent that wants to hide a dependency's configuration doesn't use `s.dep`. It passes a fixed dict instead.

## Pipeline

```mermaid
flowchart LR
    A[Collect sources] --> B[Deep merge]
    B --> C[Unknown-key check]
    C --> D[Type & constraint validation]
    D --> E[Fill defaults]
    E --> F["validate(values)"]
    F --> G[Freeze → ctx.values]
```

Every value keeps **provenance**: which file and line, or which flag, set it. Errors at any step report it.

## JSON Schema export

`piri schema export` (and `piri push`, implicitly) compiles the schema to JSON Schema 2020-12. The result is stored as its own layer in the OCI artifact ([03](03-packages.md#oci-artifact-format)), so registries can render forms, editors get validation and autocomplete for `values.yaml` (through a `# yaml-language-server: $schema=` modeline that `piri show values` emits, or one naming the files `piri schema write` writes), and dependency resolution can embed `s.dep` schemas without running the dependency's Starlark.

Packages can ship `values.schema.json` instead of `schema.star`. In that case the JSON Schema is used directly, `default` keywords supply defaults, and there's no `validate()` hook.

## Sensitive values

Fields marked `sensitive = True`:

- are shown as `<redacted>` in `piri get values`, `piri history`, diffs and debug logs, unless `--show-sensitive` is passed (which requires read access to the release Secret anyway).
- emit a render warning if they flow into a ConfigMap or an annotation. This is detected by tracking sensitive string values through to the output.

Release storage is a Secret, so values at rest are protected by the same RBAC and encryption-at-rest as other Secrets. For real secrets, the recommended pattern is still an external secret operator, or a `@std//secrets.generated` Secret rather than values.

## Values in `ctx`

- `ctx.values` is a frozen struct. Nested objects are structs, maps are frozen dicts, and lists are frozen lists.
- Optional unset values are `None`. Defaulted values are never `None`.
- `ctx.values.to_dict()` returns a deep, unfrozen copy as plain dicts and lists. This is useful for passing values through to a dependency or into an object.
