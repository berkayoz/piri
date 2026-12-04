# Writing piri packages: style guide

How to write a piri package that people can read, review and change. It is
based on the packages in `examples/`.

The guide has four goals, and when two rules conflict, these decide:

1. **Readable.** A reviewer who knows Kubernetes but not your package can
   follow `main.star` and see what gets rendered. A user can understand every
   value from `piri show values`.
2. **Simple.** Choose the plain construct over the clever one. Write objects
   in the shape of the YAML they render.
3. **One source of truth.** Every name, port, path and label has one
   definition. Everything else refers to that definition.
4. **Short lines.** Use newlines and whitespace so that each line says one
   thing.

## Contents

- [Package layout](#package-layout)
- [Formatting](#formatting)
- [Naming](#naming)
- [Don't duplicate values](#dont-duplicate-values)
- [Building objects](#building-objects)
- [The values schema](#the-values-schema)
- [main and notes](#main-and-notes)
- [Types](#types)
- [Tests](#tests)
- [Comments and docstrings](#comments-and-docstrings)
- [Checklist](#checklist)

## Package layout

```text
mypkg/
├── piri.yaml
├── schema.star          # the values schema and validate()
├── main.star            # main() and notes(): the table of contents
├── lib/
│   ├── names.star       # names and labels shared by several files
│   ├── deployment.star  # one file per concern: workload, network, rbac, ...
│   └── network.star
├── files/               # config files and long text, read with ctx.files.read()
├── crds/
└── tests/
    ├── main_test.star
    └── values/          # snapshot cases, one file per scenario
```

- **`main.star` is a table of contents.** It reads as a list of components and
  the conditions under which each one is rendered. Objects are built in
  `lib/`, not in `main.star`.
- **Make one `lib/` file per concern**, and name it after what it renders
  (`deployment.star`, `network.star`, `rbac.star`, `tls.star`). If a file
  passes about 300 lines, split it. `schema.star` is the exception: it is a
  flat list of fields and can be longer.
- **Put shared names in one module** (`lib/names.star`). Use it for names,
  labels and other small helpers that several files need. Objects that several
  components share go in their own file (for example `lib/component.star`),
  not in `names.star`.
- **Keep long text in `files/`** and read it with `ctx.files.read()`. This
  applies to config files, scripts, notes and CRD bundles. A string of more
  than about 10 lines, including a triple-quoted one, doesn't belong in
  Starlark.

## Formatting

Run `piri fmt` before committing. It is buildifier's formatter
(`github.com/bazelbuild/buildtools`), built into piri. It fixes indentation,
spacing, trailing commas and the order of `load` statements and their
arguments. **It does not break long lines,** so line breaking is up to you.

### Line length: 88 columns

Keep lines to 88 columns or fewer. That fits two files side by side, and a
review tool without wrapping. A longer line almost always has more than one
idea in it. The only exception is a URL that can't be split.

### How to split a line

Follow these steps, in order:

1. **If it fits on one line, write it on one line.**
   `{"name": "http", "port": 80, "targetPort": "http"}` stays as it is.
2. **Otherwise, split at the last opening bracket.** The head (`name = f(`,
   `"spec": {`) stays on the first line. The contents move to an indented
   block, and the closing bracket goes on its own line, lined up with the
   start of the head.
3. **Inside the brackets, put each element on its own line.** `piri fmt` adds
   the trailing comma.
4. **Repeat** for any element that is still too long.

```starlark
# No
nodePort = s.int(optional = True, minimum = 30000, maximum = 32767, doc = "Fixed port."),

# Yes
nodePort = s.int(
    optional = True,
    minimum = 30000,
    maximum = 32767,
    doc = "Fixed port.",
),
```

**Line breaks decide the layout, not commas.** If there is a line break inside
a bracket, `piri fmt` puts every element on its own line and adds a trailing
comma. If the bracket is on one line, `piri fmt` removes a trailing comma. So
a list that grows, such as flags, rules or volumes, can be written one element
per line even when it would fit on one line, and `piri fmt` keeps it that way.

### No hugging brackets

A bracket "hugs" when it opens on the same line as another bracket or as other
arguments, and its contents then continue on the next lines. Don't do that:
each opening bracket that ends a line gets its own indented block.

```starlark
# No
"volumes": [{"name": "config", "configMap": {"name": config.metadata.name}}],

# No: hugging brackets
"volumes": [{
    "name": "config",
    "configMap": {"name": config.metadata.name},
}],
livenessProbe = s.k8s("core/v1", "Probe", default = {
    "httpGet": {"path": "/livez", "port": "https", "scheme": "HTTPS"},
}),

# Yes
"volumes": [
    {
        "name": "config",
        "configMap": {"name": config.metadata.name},
    },
],
livenessProbe = s.k8s(
    "core/v1",
    "Probe",
    default = {
        "httpGet": {"path": "/livez", "port": "https", "scheme": "HTTPS"},
    },
),
```

The extra indentation level is what lets readers see the YAML structure.

For a nested call or a bracket as the only argument (`warn(message.format(`,
`objs.append(phase(`, `mounts.append({`, `"\n".join([`, `t.eq(actual, [`),
splitting both calls would nest a whole extra block. **Name the inner value
instead:**

```starlark
# No
objs.append(phase(
    "migrate",
    [migration_job(ctx)],
    order = -10,
))

# Yes
migrate = phase(
    "migrate",
    [migration_job(ctx)],
    order = -10,
)
objs.append(migrate)
```

A split at the last bracket of a `%` format is not hugging:
`message = "%s is set by the package; use %s instead" % (` followed by one
argument per line is fine. Building the arguments first is often shorter.

Use a dict, not a list of `(key, [...])` tuples, when the first element of
each tuple is a key. `"issuers": [` splits cleanly; `("issuers", [` can't.

### Deep nesting

At 88 columns, a pod spec nested five levels deep runs out of room quickly.
When a literal gets deeper than about four levels, move the inner part into a
helper named after its field (`_volumes(ctx)`, `_container(ctx)`), as in
[Building objects](#building-objects).

### Long expressions

Wrap a long expression in parentheses and break it after its operators. Never
use a backslash to continue a line.

```starlark
can_inject = (
    v.tls.type == "cert-manager" and
    v.tls.certManager.addInjectorAnnotations
)
```

A conditional expression (`a if cond else b`) can't be split: `piri fmt` puts
it back on one line. When it is too long, name its parts:

```starlark
match_names = {"matchNames": [ctx.release.namespace]}
namespace_selector = match_names if monitor.namespace else None
```

### Long strings

Split long strings, so that every line fits. Starlark has no implicit
concatenation of string literals, so join the parts with `+`, inside
parentheses, as the value of a name or of a keyword argument:

```starlark
message = (
    "serviceMonitor.enabled is set, but the cluster doesn't serve {api}; " +
    "no ServiceMonitor is rendered (pass --api-versions {api})"
)
warn(message.format(api = MONITORING_API))
```

Don't continue a string inside a call's own brackets
(`lines.append("..." +` followed by the rest). Name it first.

Format the string only after the parts are joined. `%` and `.format()` bind
more tightly than `+`, so `"a %s " + "b %s" % (x, y)` formats only the second
part. Put the joined string in parentheses or give it a name first, as
above. Often the better fix is to name the long *pieces*, such as a jsonpath
or a shell command, so that the message itself fits on one line.

Keep `validate()` messages short enough that `err(".path", "...")` fits in
88 columns. A message that needs several lines is usually explaining
something that belongs in the field's `doc`.

Write multi-line text such as config files, notes and shell commands as a
named list of lines, one element per line of output, then join it:
`lines = [...]` and `"\n".join(lines)`. Text longer than about 10 lines goes
in `files/`.

A schema `doc` should fit on its own line once the call is broken one
argument per line. If it doesn't, shorten it first. If it still doesn't fit,
split it at a sentence boundary:

```starlark
doc = (
    "ServiceAccount the pod runs as. " +
    "Unset means the namespace's `default` account."
),
```

### Function signatures

`piri fmt` doesn't split a long `def`. Split it yourself, one parameter per
line. `piri fmt` then indents the parameters 8 spaces and puts `):` after the
last one:

```starlark
def role_and_binding(
        ctx: Ctx,
        name: str,
        rules: list[Any],
        namespace: str | None = None) -> list[Any]:
```

Don't use a mutable default (`volumes = []`). Use `None`, and write
`volumes or []` in the body.

### What else `piri fmt` decides

`piri fmt` rewrites these, so write them its way:

- Keyword arguments have spaces around `=`: `f(a = 1)`.
- When an expression is split, the operator (`+`, `and`) ends the line.
- No trailing comma after `*args` or `**kwargs`.

### Blank lines

- Leave one blank line between top-level definitions. `piri fmt` enforces
  this.
- Inside a function, leave a blank line between the blocks that build
  separate objects: the ConfigMap, the Deployment, the Service.
- Leave a blank line before the final `return` when the function is longer
  than about 10 lines.

### Loads

- Don't order loads by hand: `piri fmt` sorts them. Loads from `@`
  repositories come first, alphabetically (`@crd`, `@k8s`, `@monitoring`,
  `@std`), then `//lib` loads. It also sorts the symbols within each load.
- When a load has more than about four symbols, or goes past the line limit,
  put one symbol per line.
- Rename generic names when you load them, and use the same alias in every
  file: `image_ref = "format"`, `http_probe = "http"`,
  `MONITORING_API = "API"`.

## Naming

| What | Convention | Example |
|------|------------|---------|
| `ctx.values` | `v`, and only `v` | `v = ctx.values` |
| A values subsection | the field name, in snake_case | `hpa = v.hpa`, `service_account = v.serviceAccount` |
| ...when that is also the function's name | the field name + `_values` | `service_values` in `service()` |
| ...when that name gets long | a shorter specific noun, never `settings` or `config` | `budget` for `podDisruptionBudget` |
| One component's values, in shared helpers | `comp` | `pod_spec(ctx, comp, component)` |
| `ctx.values.global` (`global` is reserved) | `global_` | `global_ = getattr(ctx.values, "global")` |
| Built objects | the kind, short and lowercase | `config`, `deploy`, `svc`, `sa`, `pdb` |
| Object name and labels | `name`, `labels`, `selector` | `name = fullname(ctx)` |
| Module constants | `UPPER_SNAKE` | `PORT_NAME`, `CONFIG_DIR` |
| Private helpers and constants | leading `_` | `_ports(v)`, `_READ` |
| Builders of a field | named after the field | `_args`, `_env`, `_ports`, `_volumes` |
| Builders of an object | named after the object | `deployment(ctx)`, `service(ctx)` |

- **Don't use single-letter names**, except `v`, the loop variable of a
  short comprehension, and the test parameter `t`. In one podinfo file, `c` meant the certificate values;
  in another it meant a Container. `cert`, `container` and `hpa` cost only a
  few more characters and are much clearer.
- **Keep the names in the table for what the table says.** Object names (`sa`,
  `pdb`) are for built objects, not for values. Don't name functions `name`,
  `labels` or `selector`, and don't name a parameter after a function
  (`service`): those words are taken by the local variables above.
- **Values keep upstream's names.** In a port of a Helm chart, value names
  follow the chart, including its mix of `enabled` and `create`. In a new
  package, use lowerCamelCase, as Kubernetes does, and name every on/off
  switch `enabled`.

## Don't duplicate values

When the same literal appears twice, the two copies will eventually drift
apart. Give each value one definition, and **refer to it everywhere else**.

### Name shared literals

Any port, port name, path, suffix or label that is used in more than one
place gets a constant or a function:

```starlark
# No: 6379 appears in three places, in two files
"ports": [{"name": "redis", "containerPort": 6379}],
...
"ports": [{"name": "redis", "port": 6379, "targetPort": "redis"}],
...
env.append({"name": "REDIS_ADDR", "value": "%s:6379" % redis_service_name(ctx)})

# Yes: lib/redis.star defines it, and lib/web.star loads it
REDIS_PORT = 6379
PORT_NAME = "redis"
```

```starlark
# No: the issuer name is built twice
issuer = Issuer(metadata = metadata(ctx, name + "-issuer"), spec = self_signed)
ref = {"name": name + "-issuer", "kind": "Issuer", "group": "cert-manager.io"}

# Yes
issuer_name = name + "-issuer"
```

This includes volume names, and the ConfigMap keys that link a mount to its
volume, when the two are built in different functions. When both are in the
same literal, a repeated `"config"` is easy to see, and can stay.

Some literals don't need a constant:

- Fixed external identifiers, such as API groups (`"cert-manager.io"`), verbs
  and `kube-system`. They are clearer written out.
- Prose in a `doc` or an error message, which may mention a value that is
  defined elsewhere.
- Schema defaults. `schema.star` can't load `//lib` files, so a default that
  matches a `lib/` constant has to repeat it. Say so in a comment next to the
  default.

If a constant is used by only one function, define it next to that function.
If several files use it, define it in the module that owns the concept
(`PORT_NAME` in `workload.star`, `CERT_DIR` in `tls.star`), and load it from
there.

### Derive from objects you already built

Once an object exists, read names and ports from it instead of computing them
again. Pass the object to the function that needs it:

```starlark
"configMap": {"name": config.metadata.name}
"serviceAccountName": sa.metadata.name
"scaleTargetRef": {
    "apiVersion": deploy.apiVersion,
    "kind": deploy.kind,
    "name": deploy.metadata.name,
}
```

Parts of an object work the same way. An Ingress can take its backend from
the Service it routes to (`svc.metadata.name`, `svc.spec.ports[0].name`).
Passing `svc` into `ingress()` means the Ingress condition has to sit
inside the `if v.service.enabled:` block in `main`. That's fine when
`validate()` guarantees it; say so in a comment.

The same applies to dependencies. Read the address of the dependency's
Service from `ctx.deps.redis.render(...)`, and don't rebuild it from the
dependency's naming rules.

### Compute names and labels once per function

At the top of a function that builds several objects, write:

```starlark
name = fullname(ctx)
labels = standard_labels(ctx, component = "web")
selector = selector_labels(ctx, component = "web")
```

Then use those variables. Don't call `standard_labels(ctx)` or
`selector_labels(ctx)` again for each object.

### Put shared names in functions

When a name is needed in two files, such as a Secret that one object writes
and another mounts, give it a function in `lib/names.star`:

```starlark
def tls_secret_name(ctx: Ctx) -> str:
    """The Secret holding the TLS key pair (also the Certificate's secretName)."""
    return ctx.values.tls.secretName or fullname(ctx, suffix = "tls")
```

### Repeated schema shapes get a helper

If two schema fields have the same shape (port, probe, PDB budget, image,
ServiceAccount), write a private helper in `schema.star` and use it for
**every** field of that shape. A helper that only some of the fields use
saves little, and readers have to wonder why the others don't use it.
Don't write a helper for a shape that is used only once.

Schema constructors reject `doc = None`. A helper whose `doc` is optional
should default to `doc = ""`, which renders the same as no doc.

```starlark
_PORT_RANGE = {"minimum": 1, "maximum": 65535}

def _port(default: int, doc: str) -> Schema:
    return s.int(default = default, doc = doc, **_PORT_RANGE)

_int_or_percent = s.one_of(
    s.int(minimum = 0),
    s.string(pattern = "^[0-9]+%$"),
    optional = True,
)
```

### The exception: test expectations

Tests should spell out expected values literally
(`t.eq(svc.spec.ports[0].port, 6380)`). An expectation computed from the code
under test proves nothing. Inputs that the tests share with the package, such
as API names, should still be loaded and not retyped:

```starlark
# Not: SERVICE_MONITOR = "monitoring.coreos.com/v1/ServiceMonitor"
load("@monitoring", MONITORING_API = "API")
```

## Building objects

### Write objects in the shape of their YAML

Build an object as a single literal, top-down, the way it looks in
`kubectl get -o yaml`. Small helpers fill in the parts that are complex, such
as `_args(ctx)`, `_env(v)`, `_ports(v)` and `_volumes(ctx)`, and the literal
reads as the outline of the object:

```starlark
return Deployment(
    metadata = {"name": name, "labels": labels},
    spec = {
        "replicas": v.replicas,
        "selector": {"matchLabels": selector},
        "template": {
            "metadata": {"labels": labels, "annotations": annotations},
            "spec": {
                "serviceAccountName": sa.metadata.name,
                "containers": [_container(ctx)],
                "volumes": _volumes(ctx),
            },
        },
    },
)
```

### Optional fields: `None` is dropped, empty is not

Dict fields set to `None` are left out of the output at any depth. Empty
`{}`, `[]` and `""` are kept, so `nodeSelector: {}` appears in the output.
Use these rules for optional fields:

| Value | Write | Why |
|-------|-------|-----|
| `optional = True` field | `v.affinity` | Already `None` when unset |
| Map, list or string that can be empty | `v.nodeSelector or None` | Leaves out `{}`, `[]` and `""` |
| Bool or int where `False`/`0` is valid | `v.hostUsers` (optional) | `or None` would drop `False` and `0` |
| Depends on a condition | `x if cond else None` | Keeps the field in the literal |

"Can be empty" means an empty default, or an optional field that a user may
set to `{}` or `""` on purpose. `or None` works directly on values maps and
lists; you don't need `dict(...)` or `list(...)` first.

Two things are not dropped:

- **A dict whose fields are all `None` renders as `{}`.** `{"limits": None}`
  gives `resources: {}`. Make the whole dict `None` instead:
  `{"limits": limits} if limits else None`.
- **`None` as a list element is an error** ("None is not allowed in lists").
  To leave out list elements, use `append` or a comprehension with `if`.

The object literal then lists every field it can have, and has no `if`
chains after it:

```starlark
# No
pod = {"containers": [...], "volumes": [...]}
if v.serviceAccountName:
    pod["serviceAccountName"] = v.serviceAccountName
if v.nodeSelector:
    pod["nodeSelector"] = v.nodeSelector
if v.affinity:
    pod["affinity"] = v.affinity

# Also no: a loop that hides which fields exist
optional = {"nodeSelector": v.nodeSelector, "affinity": v.affinity}
for k, val in optional.items():
    if val:
        pod[k] = val

# Yes
pod = {
    "serviceAccountName": v.serviceAccountName,
    "nodeSelector": v.nodeSelector or None,
    "affinity": v.affinity,
    "containers": [_container(ctx)],
    "volumes": _volumes(ctx),
}
```

Use `if` blocks when a whole group of fields depends on one condition, such
as TLS mounts and arguments. Use them as well when the logic needs more than
one expression.

### Merging dicts

To merge two dicts into a new one, use `|`: `labels | v.podLabels`. The right
side wins. It works on values maps and Kubernetes-typed values too
(`v.tmpVolume | {"name": "tmp"}`), so you rarely need `dict(...)` to copy. Use `dict(...)` and `update` only when a dict is built up in
several steps.

### Field order

The output is serialized in canonical order, so field order only matters to
the reader. Use the order the Kubernetes documentation uses:

- Objects: `metadata`, then `spec`.
- Containers: `name`, `image`, `imagePullPolicy`, `command`, `args`, `env`,
  `ports`, probes, `resources`, `securityContext`, `volumeMounts`.

### Pass values through

If a value is a whole Kubernetes type (`s.k8s("core/v1", "Affinity")`), pass
it through unchanged. Don't copy it field by field. Map a value field by
field only when the package needs to change it.

### Command lines

Build arguments in an `_args(ctx)` helper. Start with a list literal of the
flags that are always set. Append the conditional flags in the same order as
the upstream documentation or chart. Put the user's `extraArgs` last. If the
package sets a flag itself, reject it in `extraArgs` from `validate()` (see
metrics-server's `MANAGED_FLAGS`).

## The values schema

The schema is the package's user interface. `piri show values` shows it,
and editors use it to complete values files.

### One field per line, `doc` last

```starlark
service = s.object(
    doc = "The Service in front of the pods.",
    enabled = s.bool(default = True, doc = "Create the Service."),
    type = s.enum("ClusterIP", "NodePort", "LoadBalancer", default = "ClusterIP"),
    port = _port(80, "Service port."),
),
```

- Order the arguments like this: positional type arguments, then `default`
  or `optional`, then constraints (`minimum`, `pattern`, `format`), then
  `doc`. The `doc` of an object goes first, before its fields.
- `*args` and `**kwargs` come after every keyword argument, `doc` included;
  Starlark requires it.
- When a field doesn't fit on one line, split it one argument per line (see
  [Formatting](#formatting)).
- When an enum has more than about four members, or the same members are
  used twice, define them as a constant and split the call one argument per
  line:

  ```starlark
  maxMemoryPolicy = s.enum(
      default = "allkeys-lru",
      doc = "Redis `maxmemory-policy` (what to evict when maxMemory is reached).",
      *_MEMORY_POLICIES
  ),
  ```

### Write `doc` for the user

Each field that isn't obvious from its name and type gets a `doc`. A good doc:

- Says what the field does, not how the package uses it internally.
- Gives the unit (`"Milliseconds."`, `"Percent."`).
- Says what *unset* or *empty* means (`"Empty means the package appVersion."`).
- Names the flag, environment variable or config key that it sets, in
  backticks (`` "(`--metric-resolution`)" ``).
- Names the values it depends on (`"Needs `metrics.enabled`."`).
- Is one or two sentences, and ends with a period.

The `doc` is the single definition of what a value means. A `README` should
point to `piri show values` instead of copying each doc into a table that
will drift. It can still explain concepts and how this package differs from
upstream.

### Defaults are real values

Defaults should work as they are: a `piri render` with no values must pass
`piri lint`. Use an `optional = True` field (`None`) for "not set". Use an
empty-string default only when upstream treats `""` as a meaningful value.

### `validate(v)`

- Return a list of `s.error(".path", message)`. The path starts with a
  dot and points at the value the user should change.
- The message says what is wrong **and what to do**:
  `"must be at least 10s (metrics-server refuses shorter resolutions)"`,
  `"requires tls.enabled"`.
- Write one `if` per rule. When the function has more than a few rules,
  define a local `err(path, msg)` helper.
- Put cross-field rules in `validate()`. Put single-field rules in the
  schema (`minimum`, `pattern`, `format`).

## main and notes

```starlark
def main(ctx: Ctx) -> list[Any]:
    v = ctx.values
    sa = service_account(ctx)
    deploy = deployment(ctx, sa)
    objs: list[Any] = [sa, deploy]

    if v.service.enabled:
        svc = service(ctx)
        objs.append(svc)

        # validate() requires service.enabled for the Ingress.
        if v.ingress.enabled:
            objs.append(ingress(ctx, svc))

    if v.hpa.enabled:
        objs.append(hpa(ctx, deploy))

    if v.serviceMonitor.enabled:
        if ctx.kube.has(MONITORING_API):
            objs.append(service_monitor(ctx))
        else:
            warn(missing_api_warning("serviceMonitor.enabled"))

    return objs
```

- `main` contains one line per component, and each component's condition
  is in plain view. Objects travel as arguments: build an object once, and
  pass it to the functions that need its name, ports or labels.
- A **component** that is several objects, such as a Redis cache (ConfigMap,
  Deployment, Service) or one of cert-manager's controllers, is built by one
  function that returns a list. `main` adds it with `extend`, and a package
  that is a single component can just `return redis(ctx)`.
- Whether a component is rendered at all is decided in `main`. Inside a
  component, its function may decide its own optional parts (its
  ServiceAccount, its PodDisruptionBudget) from its own values. Say so in
  the docstring of the helper: `"""..., or None when serviceAccount.create is
  false."""`.
- Wrap a dependency or a lifecycle phase in a small private function in
  `main.star`, or in its own `lib/` file, and give it a comment that says why.
- When an optional API is missing, call `warn()`, and include in the message
  the value that asked for it and how to fix the problem. For a
  ServiceMonitor, `@monitoring`'s `missing_api_warning(value)` builds the
  message. For another API, define the message as a constant next to the API
  name, in the file that builds the object (`MISSING_CERTIFICATE_API` next to
  `API` in `lib/certificate.star`).
- `notes(ctx)` returns short, copy-pasteable instructions. Build them as a
  list of lines. Longer text goes in `files/`.

## Types

piri checks Starlark types: annotations before a file runs, and calls to
annotated functions while it runs. Constructor arguments and the fields of
objects are checked even in unannotated code, so `Container(imagee = ...)`
fails at `piri lint` even in a branch that the default values never take.
Annotating a function turns on full checking inside it.

- **Annotate every `def`**: each parameter and the result.
  `def main(ctx: Ctx) -> list[Any]:`, `def notes(ctx: Ctx) -> str:`,
  `def validate(v: Values) -> list[Any]:`, `def test_x(t: T) -> None:`.
- **Use the names piri gives you.** `Ctx` is the package's ctx and `Values`
  its values (`ctx.values`); `T` is the test helper and `RenderResult` what
  `t.render()` returns; `Quantity` is what `quantity.parse()` returns. A
  constructor is also a type: `-> Container`, `-> list[Deployment | Service]`.
  `@std//lifecycle` exports `Phase`, `@std//images` exports `ImageRef`.
- **Prefer the precise type to `Any`**: `-> Deployment`, not `-> Any`, and
  `Mapping[str, str]` for labels. Schema helpers return `Schema`, which
  `@std//schema` exports. Name a part of a type by its path: a values
  subsection is `Values["hpa"]` (`Values["probes.liveness"]`, `[]` for list
  items and map values), and a nested type of a kind
  `ServiceMonitor["spec.endpoints[]"]`. When a helper takes several
  subsections, give their union a name in the module that defines the
  helper: `type Image = Values["image"] | Values["webhook.image"]`. Use
  `Any` for lists that mix objects of different kinds (`main`'s result).
- **Annotate collections that mix types**: `objs: list[Any] = []`. A
  variable's type comes from its first value, or for `[]` and `{}` from what
  the function first puts in them: `env = []` then
  `env.append({"name": ...})` is a list of dicts, and `objs = [sa, deploy]`
  is a list of ServiceAccounts and Deployments, which a Service can't join.
- **Optional values are `T | None`.** A value with `optional = True` and no
  default may be `None`, and a typed function must handle that: `if tag:`,
  `if v.image.tag != None:` and `tag or default` tell the checker that the
  value isn't `None`. Narrowing a field (`v.image.tag`) lasts until the next
  call or assignment to a field.
- **A parameter typed with a kind takes objects of that kind**, not dicts:
  `def _port(c: Container)` needs a `Container`. Fields, constructor
  arguments and `append` take dicts as well, and `None` to unset a field
  (`container.ports = None`).
- **Reading a field of an object gives the field's type**, even though an
  unset field reads as `None`. Set a field before you read through it
  (`deploy.spec.template.spec.containers`).
- **Give module constants their type** when it isn't obvious from the
  value: `_MANAGED_FLAGS: list[str] = [...]`.

## Tests

- Start the test file with accessor helpers: `_deploy(res)`, `_container(res)`,
  `_inventory(res)`. Tests then read as assertions, not as navigation
  through objects.
- Each test checks one behavior, and its name says which one
  (`test_hpa_replaces_replicas`).
- Name the inputs and the expected values: `values = {...}`,
  `expected = [...]`. Then `t.render(values = values)` and
  `t.eq(actual, expected)` each fit on one line, without hugging brackets.
  Never write a whole render and assertion on one line:

  ```starlark
  # No
  t.fails(lambda: t.render(values = {"tls": {"enabled": True}}), "requires tls")

  # Yes
  values = {
      "tls": {"enabled": True},
      "spiffe": {"enabled": True, "backendIDs": ["spiffe://x/y"]},
  }
  t.fails(lambda: t.render(values = values), "requires spiffe.backendMTLS")
  ```

- Every package has a policy test (`t.policy(...)`, asserting no violations
  or exactly the expected ones), a snapshot case for its defaults, and a
  snapshot case for each major feature flag (`tests/values/*.yaml`).
- Test each `validate()` rule with `t.fails`, matching part of the message.

## Comments and docstrings

- Begin every `lib/` file with a docstring that lists the objects it renders:
  `"""Service and Ingress."""`.
- A public function gets a docstring when its name doesn't say everything,
  especially when it can return `None`, `[]` or a tuple.
- A docstring starts with a sentence that summarises. If it doesn't fit on one
  line, continue on the next lines.
- Put comments on their own line, above the code they explain. Comments
  explain *why*, not *what*:

  ```starlark
  # One pod with an emptyDir: never run two side by side.
  "strategy": {"type": "Recreate"},

  # With an HPA, the HPA owns the replica count.
  "replicas": None if v.hpa.enabled else v.replicaCount,
  ```

- In a port, mark each place that keeps an upstream quirk on purpose:
  `# DNS01 (duplicated above, as in the chart).`

## Checklist

Before you push a package:

- [ ] `piri fmt`, `piri lint` and `piri test` pass.
- [ ] Every `def` has annotated parameters and a result type.
- [ ] No line is longer than 88 columns:
      `find . -name '*.star' | xargs awk 'length > 88 {print FILENAME ":" FNR}'`
      (`piri lint` doesn't check this).
- [ ] No bracket hugs another bracket or other arguments.
- [ ] `main.star` reads as a list of components and their conditions.
- [ ] Every port, port name, path and shared name is defined once.
- [ ] Optional fields use `None`, not `if` chains.
- [ ] No single-letter names, other than `v`, `t` and comprehension variables.
- [ ] Every value that isn't obvious has a `doc` that says what unset means.
- [ ] Every `lib/` file has a docstring.
