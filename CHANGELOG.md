# Changelog

Implementation notes per milestone. The design lives in `docs/`. Where the code differs from the design, this file records how and why. `docs/` isn't updated to match. Open decisions and to-dos are tracked in `FOLLOWUPS.md`.

## M1: Testing & local dependencies (unreleased)

### Added

- **Kubernetes 1.34, 1.35, 1.36 and 1.37 are bundled; 1.31 was removed** (user decision: bundle the minors in upstream support). `piri lint` renders every case against each bundled minor within `spec.kube.versions`. Without `--kube-version` and `defaultProfile`, renders use the newest minor. `make gen-types` regenerates all four (`KUBE_TAGS`). Bundles are generated from the `.0` tag of each minor. `examples/webapp` and the `piri init` scaffold now declare `>=1.34.0 <1.38.0` with `defaultProfile: "1.34"`.

- **`path:` dependencies** (`pkg/resolve`, docs/03 "Dependencies"). Each package resolves its own dependencies, so two versions of a library can sit side by side. Version constraints on path dependencies are checked against the dependency's `metadata.version` (pre-releases only match constraints that name one). Cycles and trees deeper than 16 (docs/04 "Dependency depth") are errors. `ref:` (OCI) and `helm:` dependencies fail with "planned for M2"/"planned for M4".
- **Library loads**: `load("@<alias>//lib/x.star", ...)` and the `@<alias>` shorthand for `@<alias>//lib.star`. Inside a dependency, `//` means the dependency's root and `@x` its own dependencies; a package can't reach transitive dependencies' files.
- **`ctx.deps.<alias>.render(values =, name =)`** (docs/06 "Rendering dependencies"). The dependency gets its own `ctx` (package metadata, `files/`, deps), release name `<parent release>-<alias>` unless `name` is given, and the parent's namespace. Values are validated against the dependency's schema; errors name the call site (`values passed to ctx.deps.redis.render() at main.star:31:20`) and the dependency. Renders are memoized by (dependency, name, values). The result is a `RenderResult` with `objects()`, `phases()`, `filter(fn)`, `map(fn)`, `find(kind =, name =, namespace =)` and `notes`. Returning it from `main` merges its phases by name. Every object from a dependency gets `piri.dev/source: <alias>@<version>`, and `# Source:` comments name the dependency (`# Source: redis@1.2.0 main.star:9:20`).
- **`s.dep(alias, default =)`** embeds an application dependency's schema. Precedence: dependency defaults < `s.dep` default < user values (the `s.object(default=)` rule from M0).
- **`@crd//<group>/<version>` constructors and `s.crd(groupversion, kind)`** (docs/04 "@crd", docs/05), built from the `openAPIV3Schema` of every served version of the CRDs in `crds.install`/`crds.typesOnly` of the package and its direct dependencies (`pkg/k8s/crd`). They use the same runtime as `@k8s` (unknown fields at the call site with hints, list/dict checks, required fields in Normalize); `metadata` is `ObjectMeta`. Untyped dicts of CRD kinds are validated in Normalize too. Two packages may ship the same CRD; different schemas for one group/version/kind are an error.
- **Fields win over methods, with a fallback** (user decision on M0-A5). `@std//objects` gains `get(o, key, default)`, `copy(o)`, `merge(o, patch)` and `to_dict(o)`, which work even when a CRD field shadows the method, and its own helpers no longer call `o.get`. `piri lint` warns about CRD fields named `get`, `copy`, `merge` or `to_dict`.
- **Diagnostics name the dependency**: locations in dependency files print as `redis@1.2.0 main.star:2:5`, and the call stack continues into the parent (`called from main.star:2:34 in main`). Duplicate frames from nested loads are no longer printed twice.

- **Built-in policy rules PIRI001–PIRI007** (`pkg/policy`, docs/06 "Policy"), run as the last pure stage of every render (`piri render`, `lint`, the library API). Warnings print like other diagnostics (`warning[policy]: PIRI004 apps/Deployment default/web: containers[0] (web) has no readinessProbe`), with the object's source location. Error-level violations fail the render with exit code 3 (docs/09). `render.Request.Policy` sets rule levels (`error`/`warn`/`off`). `render.Request.SkipPolicy` and `Result.Policy(cfg)` let `piri test` run policy on demand (`t.policy`). Starlark policy functions and Release files are M3.
- **`--policy <file>`** on `piri render`, `lint` and `test` reads a shared policy file (docs/06 "Configuration and custom rules"; pulled forward from M3 at the user's request):
  ```yaml
  apiVersion: piri.dev/v1alpha1
  kind: Policy
  rules:
    PIRI007: warn
    PIRI004: off
  ```
  docs/06 shows the Release file's `spec.policy` but not the standalone file; it follows the `TrustPolicy` style of docs/11 and holds the same fields. Unknown rules, levels and fields are errors; a `starlark:` list fails with "planned for M3". `policy.Load`/`policy.Parse` are the library equivalents (with `piri.WithPolicy`). In `piri test`, it sets the levels `t.policy()` reports.

- **`@std//resources`** (docs/04): `requirements(cpu =, memory =, limit_cpu =, limit_memory =, ephemeral_storage =, ...)` (the memory limit defaults to the memory request; no default CPU limit), `merge`, `add`, `max`, `scale`, `fits(r, budget)` and `problems(r)` (requests above limits). Quantities are handled exactly with `quantity.parse()`.

- **`piri test [dir]`** (`pkg/testing`, docs/10) with `--update-snapshots`, `--run <regex>` and `--kube-versions`, plus the profile and limit flags of `lint`.
  - **Values snapshot cases**: each `tests/values/<case>.yaml` is rendered and compared with `tests/snapshots/<case>.yaml` (canonical YAML, `# Phase:` comments, no source comments). A difference fails with a unified diff. `# piri:test` directives apply (`release=`, `namespace=`, `kube=`, `expect-error=`; expect-error cases have no snapshot). Snapshots without a case fail the run, and `--update-snapshots` removes them.
  - **Starlark unit tests**: `test_*` functions of `tests/*_test.star`, run in definition order, each with a fresh step budget. They can `load()` package files. The `t` API is the one in docs/10: `t.render(values =, name =, namespace =, kube_version =, api_versions =, transforms =)`, `t.eq`/`t.ne` (with a per-path structural diff of objects and values), `t.true`, `t.contains`, `t.fails(fn, substring)`, `t.snapshot(name, value)` (`tests/snapshots/<file>/<name>.yaml`, e.g. `main_test/ingress-tls.yaml`), `t.policy(res)` (a list of `struct(rule, level, object, message)`, with `object` the reference string `"apps/Deployment ns/name"`) and `t.package`.
  - **Matrix**: every case and test runs against each bundled minor within `spec.kube.versions` (or the default profile when there is no range). Snapshots are shared; output that differs between versions fails with a diff and a hint to pin the case (`kube=`) or the render (`kube_version=`).
  - `examples/webapp` has snapshots and `tests/main_test.star`; `piri init` scaffolds `tests/main_test.star` and writes the snapshots of the scaffolded cases, so a new package passes `piri test`.

- **The Argo CD Config Management Plugin is deferred** (user decision, 2026-11-28). docs/12 lists it under M1. A `piri argocd generate|discover` command and `deploy/argocd` manifests were built, then removed: the plugin will be a separate repository built on the library API (docs/02 calls it "the first integration target" of embedding), so the piri CLI has no Argo CD-specific command. Until then, `piri render --name … -n … --kube-version … --api-versions …` is what a plugin would run.
- **Library API**: `piri.WithPolicy(cfg)`; renders through `piri.NewRenderer` run policy and resolve `path:` dependencies.
- **Chart ports (the M1 exit criterion)**: [examples/podinfo](examples/podinfo) (podinfo chart 6.17.0, with its Redis as the separate application package [examples/redis](examples/redis) rendered through `ctx.deps`, and `@monitoring`/`@crd` ServiceMonitor and Certificate types), [examples/metrics-server](examples/metrics-server) (chart 3.14.0) and [examples/cert-manager](examples/cert-manager) (v1.21.3, CRDs optional via `crds.enabled`, startupapicheck as an install-only phase, leader election in `kube-system` with `spec.multiNamespace: true`). Each has values cases with snapshots and Starlark tests across 1.34–1.37, and a README listing the differences from the chart. metrics-server and cert-manager were compared object by object with `helm template` output. Starlark note found by the cert-manager port: `global` is a reserved word, so a value named `global` is read with `getattr(ctx.values, "global")` and declared with `s.object(**{"global": ...})`.
- **Examples**: `examples/monitoring` (a library with the Prometheus Operator ServiceMonitor CRD v0.95.0 in `typesOnly` and a `service_monitor()` helper). CI lints every example, runs `piri test` on every application example, and compares their renders across Linux, macOS and Windows.

- **`@k8s` module paths are API group/version** (user decision on M0-A2, 2026-11-28; docs/04 "Module resolution" updated): `@k8s//networking.k8s.io/v1`, `@k8s//rbac.authorization.k8s.io/v1`, `@k8s//apiextensions.k8s.io/v1`, the same scheme as `@crd`. `@k8s//core/v1` (the core group) and `@k8s//meta/v1` (apimachinery types, no group) stay. `apps`, `batch`, `policy` and `autoscaling` are unchanged. The generator maps each OpenAPI package to its group from the group/version/kind of its resource types and fails if a package mixes groups. Old Go-package paths fail with a hint (`did you mean "networking.k8s.io/v1"?`). Breaking for packages that used the old paths; the examples were migrated. This replaces M0 divergence 2.

- **Typed objects copy on assignment** (user decision on M0-A4, 2026-11-28; docs/04 updated). Assigning a typed object to a field (in a constructor, `x.f = ...`, `list.append`, `merge`) stores a copy, as assigning a dict already did, and values in free-form fields (`x-kubernetes-preserve-unknown-fields`, `RawExtension`) are copied too. Reusing one `Container` in two Deployments no longer makes them change together. Reading a field still returns the stored value, so mutation through the path works. Plain Starlark values outside typed objects keep reference semantics. This replaces M0 divergence 4. No example's output changed.

### Fixed (found by the chart ports)

- **Map defaults merge with values** (docs/05: defaults are the lowest layer, maps merge recursively). Setting `resources.requests.cpu` on an `s.k8s(...)` field with a default kept only what was set; now the default's other keys (limits, memory request) stay. The same applies to `s.map` defaults and, as before, `s.object` defaults. Map key order is the default's keys, then the values' new keys.
- **`null` removes a key from every lower layer, including a map default** (user decision, 2026-11-28, Helm-compatible). Two rules:
  - `null` on a **schema field** (an `s.object` field, or a whole `s.k8s`/`s.map`/scalar field) resets it to that field's default, as before (`resources: null` gives the default resources; `replicas: null` the default replica count).
  - `null` on a **key inside a map value** (`s.map` entries, keys inside `s.k8s` and `s.any` values, keys of an `s.object(default=)` layer) deletes it, including when the key comes from the default: `resources.limits.cpu: null` drops a default CPU limit, `podAnnotations.foo: null` a default annotation. A deleted key can leave an empty map (`limits: {}`), as in Helm.
  - Works the same from values files, `--set a=null`, `--set-json`, and `None` in Starlark values (`ctx.deps.x.render(values =)`, `t.render(values =)`). A `null` for a key the schema doesn't know is ignored.
  - How: `values.Merge` keeps a nil marker instead of deleting the key, and `schema.Apply` resolves markers (field → default; map entry → delete, also from the default); `values.StripNulls` removes leftover markers. docs/05 "Merge semantics" now states the two rules (updated at the user's request).
- **RBAC object names may contain `:`**: Role, ClusterRole, RoleBinding and ClusterRoleBinding names are checked as path segments (as Kubernetes does), not DNS subdomains, so `system:metrics-server` renders.
- **"Did you mean" also suggests names that share a long prefix** (`replicaCount` → `replicas`, the docs/05 example), not only names within a small edit distance.
- **`# piri:test api-versions=a,b`**: a case directive that adds APIs to the profile (for `ctx.kube.has()` gates such as ServiceMonitors), honored by `piri test` and `piri lint`. docs/10 lists only `release`, `namespace`, `kube` and `expect-error`.
- **`piri lint` reports a finding once** with the Kubernetes versions it occurs on (`while rendering defaults @ Kubernetes 1.34, 1.35, 1.36, 1.37`), instead of once per version.

### Implementation choices that differ from or go beyond `docs/` (M1)

1. ~~`@crd` modules export one constructor per kind.~~ Decided (user, 2026-11-28) and docs/04 updated: modules export one constructor per kind, and `Kind.type(path)` returns the constructor of a nested schema (`ServiceMonitor.type("spec.endpoints[]")`; `[]` selects list items and map values). The reason is a limitation of CRDs: Kubernetes requires a CRD's `openAPIV3Schema` to be a structural schema, one inline tree with no `$ref`, so nested schemas carry no names (controller-gen inlines the Go types and drops their names). Names derived from paths would be long, change when a CRD moves a field, and could collide, so piri doesn't invent them. Kind constructors have type `constructor` (`typed.KindConstructor`); `@k8s` constructors are unchanged. `examples/monitoring` exports `Endpoint`.
2. **Schema files may load library dependencies and an application dependency's schema file** (`@redis//schema.star`). docs/05 says "dependency schemas"; libraries are included so shared schema fragments can live in a library.
3. **`spec.kube.versions` and `spec.piriVersion` are checked for every package in the tree**, not only the root.
4. **`ctx.deps.<library>` exists**; its `render()` fails with a hint to `load()` the library.
5. **`res.find()` also accepts `namespace=`.** `res.filter(fn)` passes frozen copies; `res.map(fn)` passes mutable copies and accepts an object, a dict, a list or `None`.
6. **Render-level profile copies**: CRD scopes are added to a copy of the kube profile, so a `piri.WithProfile` profile shared by concurrent renders isn't mutated (it was in M0).
7. **Policy rule details** where docs/06 is brief: PIRI001 accepts digests and treats a port colon (`localhost:5000/x`) as no tag; PIRI002 wants a memory limit and CPU and memory requests (a memory limit counts as the memory request, as Kubernetes defaults it); PIRI002/PIRI003 check init containers too, PIRI004 only regular containers; PIRI005 compares the decoded `data` and `stringData` of Secrets with ConfigMap `data`/`binaryData`; PIRI006 checks `apps` workloads' `matchLabels`; PIRI007 skips cluster-scoped objects.
8. **`piri test` details**: `t.render()` runs values, evaluation, dependencies and Normalize but not policy (`t.policy` runs it on demand), and values-case renders skip policy too (`piri lint` reports policy). `transforms =` other than an empty list fails with "planned for M3". `piri test` takes no values flags (like `lint`). Libraries can't be tested directly; test them through an application package. The runner lives in `pkg/testing` as docs/02 lays out; its package name is `testing`.
9. **`eval.Evaluator.Diagnose` returns `error`** (a `diag.List` when a dependency reported several values errors). `eval.New` returns an error (it reads CRDs).

## M0: Render core (unreleased)

### Fixed to match the design (2026-11-28)

After reviewing the M0 follow-ups against `docs/`, these choices were changed back to what the docs specify:

- **List and dict edits are checked at the call site** (`docs/04`, "Unknown fields fail immediately at the call site"). List- and map-typed fields of typed objects are now typed collections (`pkg/k8s/typed/collections.go`). `append`, `extend`, `insert`, `x[i] = v`, `d[k] = v`, `update` and `setdefault` convert and check their argument, so `containers.append({"imagee": ...})` fails on that line. They still report `type()` as `list`/`dict`, and slicing, `+` and `|` return plain values.
- **Structured diagnostics** (`docs/02`, "Errors and diagnostics"). New `pkg/diag`: every stage reports `Diagnostic{Severity, Stage, Location, Message, Hint, ...}` and prints in the rustc style of the docs, with `-->`, the source line, a caret under the offending keyword argument or dict key, `= hint:` and `called from` frames. Values errors use the docs/05 form `unknown key ".x" (from file:line)`. Warnings are diagnostics too, and `-o json` emits them structured. Errors raised inside `@std` helpers point at the package's call, with a note naming the `@std` frame.
- **Dict objects have a source position** (`docs/06`, `# Source: … <file>:<line>`). Before compiling, the loader rewrites every dict literal with a literal `"kind"` key into a call to a hidden `__piri_at` builtin that records where it was written (`pkg/eval/dictpos.go`). Dicts built with `dict()` or comprehensions still have no position.
- **`ctx.values` maps keep merged source order** (`docs/04`, "Determinism guarantees"). Values track key order per map (`values.Values.Order`): schema defaults first, then each layer's new keys in file order. `--set-json` keeps its order. **`piri lint` warns about order-dependent output**: it renders every case a second time with every values map reversed and reports the objects and fields that changed.
- **`s.object(default = {...})`** is allowed (`docs/05`, "`default` is common to every type"). The object default is the lowest layer for the whole object; values that set part of it merge over it, and field defaults fill the rest.
- **YAML merge keys (`<<`)** work in values files, with YAML precedence (explicit keys win, earlier sources win). Duplicate keys are still errors.
- **Quantities are parsed** (`docs/04`). New `pkg/k8s/quantity`: an exact parser and formatter with Kubernetes' grammar and canonical form. It is used for `Quantity` fields, untyped-dict validation and `s.string(format = "quantity")`. It also provides the **`quantity.parse()` built-in** from the docs/04 universe table, with `+ - * /`, comparisons, `.value`, `.milli_value` and `str()` in canonical form. Quantity values can be assigned to typed fields.
- **Resource limits from the docs/04 table**: `--max-steps` is capped at 10× the default; `--max-objects` (default 10,000) and `--max-output` (default 64 MiB) are enforced; load depth is limited to 64.
- **`spec.crds.install` and `spec.crds.typesOnly` are used** (`docs/03`, `docs/06`). Installed CRDs are rendered into the `crds` phase (source `crds/x.yaml`). The scopes of both kinds of CRD drive namespace defaulting, so their custom kinds are no longer "unknown". A pattern that matches no files is an error. `@crd` types themselves are still M1.
- **Sensitive values warn when they reach a ConfigMap or an annotation** (`docs/05`, "Sensitive values"). Sensitive string values, including defaults, are tracked by content through to the output (ConfigMap `data`/`binaryData`, and any `metadata.annotations`, pod templates included). The warning names the value's path, never the value. Values shorter than 4 characters are skipped.
- **`piri lint` warns about `s.any()` fields** (`docs/05`).
- **`s.crd()`** exists and fails with "planned for M1", like `s.dep()`.
- **`piri render --profile <file>`** (`docs/09`) reads a `kind: KubeProfile` file (format documented on `profile.File`): a Kubernetes version and, optionally, the exact list of served API resources with scopes. `piri kube-profile dump` (M3) will write the same format.
- **`piri fmt` formats `piri.yaml`** (`docs/09`), and `lint` checks it: canonical key order from `docs/03`, 2-space indentation, comments and scalar styles kept. It refuses to rewrite a file if the result would differ in meaning or in comments.
- **Library API** (`docs/02`, "Embedding as a library"): package `piri.dev/piri` with `piri.NewRenderer(opts...)` and `Render(ctx, piri.RenderRequest{Package, Values, Release})`, value sources `piri.File/Set/SetString/SetJSON/Values`, and cancellation through `ctx`. `Result.InputDigest` is a sha256 of every render input (piri version, package files except `tests/`, final values, release, profile), as the "render cache key" contract in `docs/02` describes.
- **Generated Secrets warn at render time**: `warning[render]: Secret <ns>/<name>: data is generated by piri apply; applied with kubectl, Argo CD or Flux the Secret is created empty`. `piri lint` doesn't report it.
- **Vendor Kubernetes versions** (`1.31.2-gke.100`, `1.30.4+k3s1`) pass `spec.kube.versions` range checks: the pre-release and build suffix is ignored for the comparison.
- **Memory watchdog removed** (2026-11-28, at the user's request). `--max-memory`, `eval.Options.MaxMemory`, `render.Request.MaxMemory` and `Evaluator.Close()` are gone. Memory limits are planned as the last piece of work, after all features (FOLLOWUPS `M0-B2`). Until then, memory exhaustion is the known gap that `docs/04` and `docs/11` describe: a package that allocates without bound can get the process OOM-killed.
- **Cross-OS determinism**: `.github/workflows/ci.yml` runs the tests on Linux, macOS and Windows, renders the example on each, and fails if any output differs. `.gitattributes` forces LF line endings. Locally, the suite (golden renders included) also passes under `GOARCH=386`, and `GOOS=windows go vet` is clean. The CI workflow has not run yet.

Kept, with a reason:

- **`--set a=007` stays a string.** Helm's `--set` does the same, and keeping it is safer than guessing. In values files, YAML reads `010` as the octal integer 8, so piri now **warns about unquoted leading-zero numbers in values files**, and quoting them gives a string.
- **Rendered objects are `render.Object` (a `map[string]any` plus metadata), not `unstructured.Unstructured`.** The data shape is the same (`Unstructured.Object` is a `map[string]any`), but adopting the type would pull in `k8s.io/apimachinery` with nothing in M0 to use it. Convert with `&unstructured.Unstructured{Object: o.Data}` when M3's applier needs it.
- **`@std//schema` and `@std//lifecycle` stay native Go; `docs/04` and `docs/02` were updated to say so** (user decision). They build values the Go pipeline consumes, so a Starlark wrapper would only duplicate their signatures. A brief `lifecycle.star` wrapper was tried and removed again.

### Added

- **CLI** (`cmd/piri`, `internal/cli`):
  - `piri init <dir> [--library] [--name]` scaffolds a package that passes `piri lint` as-is.
  - `piri render [dir]` takes `-f`, `--set`, `--set-string`, `--set-json`, `--set-file`, `--name`, `-n`, `--kube-version`, `--api-versions`, `--strict-kinds`, `--skip-kube-version-check`, `--max-steps`, `--phase`, `--no-source-comments`, and `-o yaml|json|inventory|dir=<path>`.
  - `piri lint [dir] [--strict]` checks the manifest, README presence, schema presence and Starlark formatting. It renders with the defaults and with every `tests/values/*.yaml` case, honoring each case's `# piri:test` directives (`release=`, `namespace=`, `kube=`, `expect-error=`). It renders against every bundled Kubernetes version within `spec.kube.versions`, which in M0 is only 1.31.
  - `piri fmt [paths] [--check]` uses the buildifier formatter (`github.com/bazelbuild/buildtools`).
  - `piri version`.
- **Starlark runtime** (`pkg/eval`): the fixed dialect (no `while`, no recursion, no global reassignment; sets and top-level `if`/`for` allowed), `load()` resolution for `//`, `@std//` and `@k8s//`, cycle detection, a shared step budget, `ctx` (values, release, package, kube, files), `warn()`, `print()` (shown with `--debug`), and built-ins `struct`, `json`, `yaml`, `base64`, `hash` (sha256, fnv32), `semver`, `duration`.
- **Kubernetes types** (`internal/gen/k8stypes`, `pkg/k8s/*`): a generator that turns the upstream OpenAPI v3 spec into an embedded type bundle (1.31.0: 619 types, 79 resources, 21 KB gzipped), typed Starlark constructors, plain-tree validation, and kube profiles.
- **Values & schema** (`pkg/values`, `pkg/schema`): YAML values files with line provenance, `--set` parsing with escapes and list indexes, merging (maps merge, lists replace, `null` deletes), and the `@std//schema` DSL (`s.string/int/number/bool/enum/list/map/object/one_of/any/k8s/error`). Validation reports all errors at once, each with its source. `validate(values)` runs as a hook, and `ctx.values` is a frozen struct.
- **Render pipeline** (`pkg/render`): flatten into phases, then normalize (namespace defaulting, ownership metadata, full validation, required fields, duplicate detection, wave ordering), then canonical output (`pkg/render/canon`).
- **Standard library** (`pkg/stdlib`): `labels`, `names`, `checksum`, `images`, `probes`, `security`, `secrets`, `objects` (Starlark), plus `schema` and `lifecycle` (native).
- **Example** `examples/webapp`: a web app with a native Redis StatefulSet, a generated password Secret, a `migrate` phase Job, an optional Ingress and a config-hash rollout annotation. It's the M0 exit-criterion package.
- **Tests**: golden renders of the example, each checked for byte-identical repeated renders (`pkg/render/testdata`, refresh with `make update-golden`); unit tests for each package; CLI end-to-end tests.
- **Repo**: `Makefile`, top-level `README.md`, `.gitignore` entry for `/bin/`.

### Implementation choices that differ from or go beyond `docs/`

1. **Kubernetes types are generated *data*, not generated Go code.** `docs/02` and `docs/04` describe "GENERATED constructors per kube minor". Instead, the generator writes a compact JSON bundle (schemas, GVKs, scopes), and constructors are built from it at runtime. Each minor costs about 21 KB instead of tens of thousands of lines of Go. Adding a minor is a data change, and CRD types (M1) can reuse the same runtime, since CRDs only exist at runtime anyway. The bundle has **no field descriptions**, so editor hover docs (M5) would need them added back, at roughly 10× the size.
2. ~~**`@k8s` module paths use the Go package names from `k8s.io/api`**~~ Changed in M1 to API group/version (see M1)., not API group names: `@k8s//networking/v1`, not `@k8s//networking.k8s.io/v1`; `@k8s//rbac/v1`, `@k8s//meta/v1`, `@k8s//apiextensions/v1`. These are shorter and match Go imports. In-tree there are no collisions (the generator fails the build if two types map to one export), but CRD groups (`@crd//`) will need full group names.
3. ~~In-place list and dict edits are checked later.~~ Fixed: they're checked at the call site (see above). Normalize still validates every object again in full.
4. ~~**Typed sub-objects are shared by reference, like Python.**~~ Changed in M1: assignment copies (see M1). Passing the same unfrozen `Container` into two Deployments shares it, so mutating it later changes both. Frozen values (module globals, `ctx.values`) are deep-copied on use.
5. **Fields win over methods.** Objects have `get`, `copy`, `merge` and `to_dict`. A schema field with one of those names (only possible in CRDs) shadows the method. Use `obj.get("copy")` or `obj["copy"]` instead.
6. ~~`ctx.values` maps iterate in sorted key order.~~ Fixed: source order, with the lint check (see above). Values objects (`s.object`) still list their fields in sorted order.
7. **Schema rules not spelled out in `docs/05`:**
   - In `s.object(...)`, a keyword argument whose value is a schema is a field. Anything else is an option. That's what allows fields named `doc` or `optional`.
   - A non-optional `s.object` is always present, built from its `default=` (if any) and its field defaults. An `optional = True` object is `None` until set.
   - Defaults are validated against their own schema when `schema.star` loads.
   - `s.k8s(...)` values reach package code as plain dicts, not typed objects. They're validated, and they convert when passed to a constructor.
   - `--set a=007` stays a string, because leading zeros aren't inferred as integers (as in Helm). Values files warn about unquoted leading-zero numbers.
8. ~~YAML merge keys (`<<`) are errors.~~ Fixed: merge keys work. Duplicate keys in values files are errors.
9. **The default API set for `ctx.kube.has()` is GA only.** No alpha or beta APIs, even though a real 1.31 cluster also serves a few beta APIs by default, such as `flowcontrol.apiserver.k8s.io/v1beta3`. Use `--api-versions` to add them. A discovered profile (M3) will be accurate.
10. **Unknown kinds aren't namespaced.** Without CRD types (M1), piri can't tell whether an unknown kind is namespaced, so it leaves `metadata.namespace` alone and warns. `--strict-kinds` turns the warning into an error.
11. **The `piri.dev/package` label was removed from `@std//labels.standard_labels`.** It would sit in pod templates and restart pods on every package version bump.
12. **Output format details:** `# Phase:` and `# Source:` comments go inside each YAML document, after `---`. Objects report `file:line:col` of the user code that built them, skipping `@std` frames. Dict literals with a `"kind"` key are covered; dicts built another way, and CRDs from `spec.crds.install` (which report their file), report only `pkg@version`. Strings that YAML 1.1 parsers (like `sigs.k8s.io/yaml`, used by kubectl) would read as bool, null or number are quoted, e.g. `"on"`, `"yes"`, `"007"`. Whole-number floats print as `2.0`.
13. ~~Memory watchdog (not in the design).~~ Removed; memory limits come last (see above).
14. ~~Error format.~~ Fixed: rustc-style diagnostics as in `docs/02`.
15. **Extras beyond M0 scope:** `phase()` and the `crds`/`main` phases appear in render output; `@std//objects.filter`; `-o json|inventory|dir=`; `lint` checks formatting; `quantity.parse()`; the resource limits; `--profile`; the library API.
16. **The hidden `__piri_at` builtin** is predeclared in package files (it records dict positions). It isn't listed in the universe and does nothing but return its argument.

### Deferred (designed, not implemented)

- **M1:** `@std//resources`; the dependency depth limit; policy rules (PIRI001–007, including PIRI007, which is what uses `spec.multiNamespace`); `piri test` and snapshot comparison (lint renders cases but doesn't compare snapshots); `ctx.deps`, `@<alias>//` loads and `s.dep()`, which give a clear "planned for M1" error; `@crd//` types and `s.crd()`.
- **M2:** `values.schema.json` packages (an error for now).
- Everything with a cluster, registry or Helm (M2–M4).

### Known limitations

- **Some features need `piri apply` (M3) by design.** Plain objects work with `kubectl apply`, Argo CD and Flux. Phases, waits, cleanup and generated Secret data are applier features (`docs/07`) and are only marked in the output (annotations). With `kubectl apply`:
  - all phases apply at once, so the `migrate` Job doesn't run *before* the Deployment;
  - re-applying a changed Job fails, because Job templates are immutable;
  - **`@std//secrets.generated` renders a Secret with no data**, because the data is generated at apply time. In `examples/webapp` that means Redis gets an empty password.
  The ownership labels (`piri.dev/release` and so on) are also added even though piri doesn't track the release yet.
- **No memory limit.** go.starlark.net has none, and piri doesn't add one yet (planned last, after all features). A package that builds huge strings or lists can exhaust memory and get the process OOM-killed. The execution-step limit bounds run time, not allocation.
- **Output is validated only against OpenAPI**, never against an API server. Admission rules, CEL validations and server-side defaulting aren't checked, and enum lists in the spec may lag the server.
- **Cross-OS determinism is set up in CI but hasn't run yet.** Locally it's verified on Linux amd64 and 386.
- **Sensitive-value tracking is by content**, so a sensitive value that is transformed (hashed, encoded other than base64 in `binaryData`, split) isn't detected, and an unrelated string that happens to contain it is reported.

### Housekeeping and dependencies

- `go.mod` says `go 1.27.4` because `go mod init` used the local toolchain, so every builder needs Go 1.27.4 or newer. The code needs Go ≥ 1.24 (for `os.Root`). Consider lowering the directive.
- Dependencies: `go.starlark.net` and `github.com/bazelbuild/buildtools` (pseudo-versions; neither tags releases), `github.com/spf13/cobra`, `github.com/Masterminds/semver/v3`, `gopkg.in/yaml.v3`. The original `gopkg.in/yaml.v3` repository is no longer maintained. The maintained fork is `go.yaml.in/yaml/v3`, which `sigs.k8s.io/yaml` uses; this is worth confirming and switching to.
- `make gen-types` downloads specs through the unauthenticated GitHub API (rate-limited to 60 requests/hour). It reproduces the committed bundle byte for byte.
- A git repository was initialized at the project root. Nothing is committed.
