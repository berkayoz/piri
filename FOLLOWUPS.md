# Follow-ups

Open decisions, risks and to-dos, grouped by the milestone in which they were recorded. `CHANGELOG.md` records what was built in each milestone. This file records what's still open. Each new milestone gets its own `## Mx` section, and IDs are per milestone (e.g. `M0-B1`).

To mark an item done, move it to that milestone's **Done** list with the date and outcome. Don't delete it.

Each item has a **status**: `decide` (a choice to confirm or change), `fix` (known defect or risk), `todo` (planned work), `check` (something to verify).

## M1: Testing & local dependencies

Recorded 2026-11-28, after M1 was implemented. `CHANGELOG.md` (M1) lists what was built and the divergences from `docs/`.

### A. Design choices made during M1 (confirm or change)

#### A1. `@crd` modules export kinds only (`decide`)
- **What:** `@crd//<group>/<version>` exports one constructor per kind (`ServiceMonitor`), unlike `@k8s`, which exports every schema. CRD sub-schemas are anonymous, so there are no natural names.
- **Option:** generate names from paths (`ServiceMonitorSpecEndpoints`), or honor a `x-piri-type-name` extension. Nested values work as dicts and are checked either way.

#### A2. Schema files may load library dependencies (`decide`)
- **What:** docs/05 lets `schema.star` load "dependency schemas". The code allows an application dependency's schema file and any file of a library dependency (so shared schema fragments can live in libraries).
- **Option:** restrict to schema files only.

#### A3. Policy runs in every render, and errors fail it (`check`)
- **What:** docs/02 puts Policy in the pure pipeline, so `piri render`, `lint`, the library API and the Argo CD plugin all run PIRI001–007; error-level rules (PIRI005, PIRI007) fail with exit code 3. Until Release files and `--policy` exist (M3), levels can only be changed through the library (`piri.WithPolicy`).
- **Risk:** a package that needs objects in `kube-system` (leader-election Roles, auth-reader RoleBindings) must set `spec.multiNamespace: true`, or renders fail. That is the documented rule, but there is no consumer-side override from the CLI yet.
- **Option:** add `piri render --policy <file>` (docs/06 mentions `--policy`) before M3.

#### A4. `t.render()` and values cases skip policy (`decide`)
- **What:** `piri test` renders without the Policy stage; `t.policy(res)` runs it. docs/10 describes `t.render` as "the full pure pipeline (including transforms and normalize)" and `t.policy` as separate, so policy isn't part of `t.render`. Values-case renders skip it too; `piri lint` reports policy.
- **Option:** fail values cases on error-level violations.

#### A5. The Argo CD plugin renders against the destination cluster (`check`)
- **What:** `piri argocd generate` uses Argo CD's `KUBE_VERSION` and `KUBE_API_VERSIONS` by default, so output depends on the cluster (like Helm in Argo CD). It's still deterministic for a given cluster, but differs from an offline `piri render` with the default profile. `cluster-apis: "false"` and `kube-version` give an offline profile.
- **Open:** a cluster on a Kubernetes minor that isn't bundled fails to render (e.g. 1.33). Option: fall back to the nearest bundled minor with a warning.

#### A6. Kubernetes bundles are generated from `.0` tags (`decide`)
- **What:** `1.34` means 1.34.0 in `ctx.kube.version`. Patch releases rarely change OpenAPI, but `ctx.kube.version.patch` is always 0 for offline renders.
- **Option:** generate from the latest patch at release time.

#### A7. Map defaults can't lose a key (`decide`)
- **What:** map defaults now merge with values (CHANGELOG M1 "Fixed"), and `null` resets a key to its default (docs/05), so a consumer can't remove one key of a map default, e.g. drop a default CPU limit. Helm's `null` deletes instead.
- **Options:** keep (authors choose defaults with this in mind); or make `null` inside a map *delete* the key and keep "reset to default" for scalars and objects. Needs a docs/05 decision.

#### A8. Third-party CRD types are vendored per package (`decide`)
- **What:** `@crd` types only come from CRDs a package or a direct dependency ships. podinfo and metrics-server each copy cert-manager's Certificate CRD (metrics-server also Issuer, ~375 KB) under `crds/` as `typesOnly`.
- **Option:** a shared `cert-manager-types` library like `examples/monitoring`, once OCI distribution (M2) makes shared libraries practical; or let a package use its own `crds.install` CRDs for consumers.

#### A9. `global` values need `getattr` (`decide`)
- **What:** Helm's `global` is a Starlark reserved word, so cert-manager's port reads `getattr(ctx.values, "global")`. Options: document it in docs/05, or let lint suggest another name for new packages.

#### A10. `@monitoring` helper coverage (`todo`, low)
- `service_monitor()` has no `targetPort`, `matchExpressions` or `honorLabels`, and there is no PodMonitor type; cert-manager builds its ServiceMonitor with the `@crd` constructor directly and skips `prometheus.podmonitor`.

### B. Risks and known limitations (fix)

#### B1. Argo CD plugin not tried on a real Argo CD (`check`)
- `deploy/argocd` follows the CMP sidecar documentation, and `piri argocd generate` is tested with a simulated environment. It hasn't run in an Argo CD installation (no cluster here). **Todo:** install it on kind with Argo CD and sync `examples/webapp`.

#### B2. Phases are flattened in Argo CD (`decide`)
- Argo CD applies the plugin output in one sync, so phase order, waits and cleanup don't happen (M0-B1 decision: not emulated). The README in `deploy/argocd` says so.
- **Option (from M0-B1):** an opt-in plugin parameter that maps phase `order` to `argocd.argoproj.io/sync-wave` and `cleanup` to hook delete policies.

#### B3. Values files in the Argo CD plugin are confined by path, not by handle (`check`)
- `values-files` must resolve inside the repository checkout, but a symlink inside the repository could point outside. Argo CD rejects out-of-bounds symlinks in repositories by default; piri relies on that.

### C. Housekeeping (todo)

#### C1. The CI workflow changed and still hasn't run (`todo`)
- It now lints and tests every example and compares renders of all application examples across operating systems (M0-B6 still applies: no remote yet).

### D. Deferred from the M1 design (todo)

- **M2:** OCI dependencies (`ref:`), `piri.lock` and `piri deps`; dependencies currently resolve only `path:`.
- **M3:** `t.render(transforms =)` (fails with "planned for M3"), policy configuration from Release files and `--policy`, Starlark policy functions.
- **M4:** Helm chart dependencies (`helm:`).

### E. Documentation (todo, docs left unchanged on purpose)

- `docs/02`: `pkg/resolve`, `pkg/policy`, `pkg/testing` (package name `testing`), the Argo CD command; `Diagnose` returns lists.
- `docs/04`: `@crd` kind-only exports (A1), `@std//objects` method functions, `ctx.deps.<library>` behavior.
- `docs/05`: what schema files may load (A2).
- `docs/09`: `piri test` takes no values flags; `piri argocd discover|generate`; exit code 3 from `render`.
- `docs/10`: `t.render` and cases skip policy (A4); snapshot paths `tests/snapshots/<file>/<name>.yaml` use the test file name without `.star` (`main_test`).
- `docs/12`: M1 status; bundled minors are 1.34–1.37.

### Done

## M0: Render core

Recorded 2026-11-28, after M0 was implemented. Reviewed against `docs/` the same day; choices that broke the docs were fixed (see **Done**).

### A. Design choices made during M0 (confirm or change)

#### A1. Kubernetes types are a data bundle, not generated Go code (`decide`)
- **What:** `internal/gen/k8stypes` compiles the OpenAPI v3 spec into `pkg/k8s/kubedata/<minor>.json.gz`, and `pkg/k8s/typed` builds the `@k8s` constructors from it at runtime. `docs/02` and `docs/04` describe generated Go constructors.
- **Review:** the behavior matches the docs, only the mechanism differs; the docs never promise Go-level types to library users. Kept.
- **Why:** each minor is about 21 KB instead of tens of thousands of lines of Go, adding a version is a data change, and CRDs (M1) can use the same runtime.
- **Open:** the bundle has no field descriptions, and editor hover docs and the LSP (M5) need them. Option: keep a separate optional descriptions bundle (about 10× the size), loaded only by tooling.
- **Then:** update `docs/02` and `docs/04` (see E1).

#### A2. `@k8s` module paths use Go package names (`decide`)
- **What:** `@k8s//networking/v1`, `@k8s//rbac/v1`, `@k8s//meta/v1`, not API group names (`networking.k8s.io/v1`).
- **Review:** consistent with the docs' own examples (`@k8s//core/v1`; `core` isn't a group name).
- **Open:** `@crd//` uses full group names, as docs/04 specifies (implemented in M1: `@crd//monitoring.coreos.com/v1`), so the two schemes differ. Options: keep both; accept both forms for `@k8s`; or switch `@k8s` to group names.
- **Where:** `internal/gen/k8stypes/main.go` (`moduleOf`).

#### A4. Typed sub-objects are shared by reference (`decide`)
- **What:** the same unfrozen `Container` passed to two objects is shared, so later mutation changes both (Python semantics). Frozen values are deep-copied. Lists and maps are copied on assignment; the objects inside them are shared.
- **Option:** copy on assignment instead, which is safer but surprises Python users. Either way, document it. Not covered by the docs.

#### A7. Schema DSL rules not in `docs/05` (`decide`)
- In `s.object(...)`, a schema-valued argument is a field and anything else is an option (so fields can be called `doc` or `optional`).
- Defaults are validated against their own schema when `schema.star` loads.
- `s.k8s(...)` values are plain dicts in `ctx.values`, not typed objects.
- `--set a=007` stays a string (as in Helm); values files warn about unquoted leading-zero numbers, which YAML reads as octal.
- Values objects (`s.object`) iterate their fields in sorted order; only maps keep source order.
- **Docs tension:** `docs/05` says "a field with neither `default` nor `optional = True` is required". Read literally, every nested `s.object` would be required, including `image` in the docs' own example. The code builds such objects from their defaults, which is clearly the intent. Clarify the docs.
- **Then:** document these in `docs/05` (E1).

#### A8. `ctx.kube.has()` default API set is GA only (`decide`)
- **What:** offline profiles exclude every alpha and beta API, although real clusters serve some betas by default (1.31: `flowcontrol.apiserver.k8s.io/v1beta3`).
- **Risk:** packages can silently drop features in offline renders that a discovered profile (M3) would include, which shows up as surprise diffs in GitOps.
- **Option:** record default-enabled betas per minor in the generator. `--profile` files can list the exact API set meanwhile.

#### A9. Kinds with no scope information don't get a namespace (`decide`)
- **What:** for kinds that are neither built in nor declared by a package CRD (`spec.crds.install`/`typesOnly`), piri leaves `metadata.namespace` alone and warns (`--strict-kinds` makes it an error). With `kubectl apply -n x`, such objects land in whatever namespace kubectl picks. Matches the warning `docs/06` describes.
- **Options:** a per-package `scopes:` hint in `piri.yaml`, or require a `--profile` file listing the kind.

#### A10. `piri.dev/package` label removed from `standard_labels` (`decide`)
- **Why:** it sits in pod templates and would restart pods on every package version bump. The label was never in the docs, so removing it restored the documented label set.
- **Option:** offer it as a separate `package_labels(ctx)` for top-level metadata only.

#### A14. Extras beyond M0 scope (`decide`)
- `phase()` in render output, `@std//objects.filter`, `-o json|inventory|dir=`, formatting checks in `lint`, `quantity.parse()`, the resource limits, `--profile`, the library API and `Result.InputDigest`. Keep them, and document them in `docs/04`, `docs/06` and `docs/09` (E1).

#### A15. Rendered objects aren't `unstructured.Unstructured` (`decide`, before M3)
- **What:** `docs/02` types `Phase.Objects` as `[]*unstructured.Unstructured`. The code uses `render.Object` (`Data map[string]any` plus phase and source), which is the same data shape.
- **Why:** adopting the type pulls in `k8s.io/apimachinery` with no M0 consumer. M3's applier needs client-go anyway: switch then, or convert with `&unstructured.Unstructured{Object: o.Data}`.

#### A17. Dict positions via an AST rewrite (`check`)
- **What:** to give dict objects a `file:line`, the loader rewrites dict literals that contain a literal `"kind"` key into `__piri_at({...})` calls before compiling (`pkg/eval/dictpos.go`). `__piri_at` is predeclared but unlisted.
- **Risks:** a go.starlark.net AST change could break the reflection-based rewrite (tests would catch it); each such literal costs one extra call step; dicts built with `dict()` or comprehensions get no position.

### B. Risks and known limitations (fix)

#### B2. Memory limits: do this LAST, after all features (`todo`, last)
- **Decision (user, 2026-11-28):** the M0 memory watchdog was removed. Memory limiting is added at the very end, once every feature (M1–M5) is in, not before.
- **Gap until then:** go.starlark.net has no allocation limit, so a package that allocates without bound (e.g. `"x" * 10**9` in a loop) can get the process OOM-killed. The step limit bounds time, not memory. This matches the known gap in `docs/04` and `docs/11`.
- **What was learned from the removed watchdog** (a goroutine sampling `runtime/metrics` heap every 5 ms, `runtime.GC()` then `thread.Cancel` past a budget): it worked for the CLI, but it counts the whole process heap (other goroutines, other renders), forces GC process-wide, can overshoot by one allocation (go.starlark.net caps a single repeat at 1 GiB), and makes failures depend on the environment, which conflicts with the purity contract in `docs/02`.
- **Options when we get there:** a subprocess per render with `setrlimit`/cgroup limits (the `docs/12` open question 5 leaning for servers); an allocation counter contributed upstream to go.starlark.net; a best-effort heap check for the CLI only. Report a hit as a limit of the environment (`error[limits]`), not a package error.

#### B3. Validation is OpenAPI-only (`check`)
- Admission rules, CEL validations, server defaulting and newer enum values aren't checked. Consistent with the docs, which put server-side checks at apply time.
- **Todo:** a CI job that runs `kubectl apply --dry-run=server` on the example's golden output against a kind cluster.

#### B6. Cross-OS determinism (`check`)
- `.github/workflows/ci.yml` tests on Linux, macOS and Windows and compares renders of the example across them. It hasn't run yet (no remote; see C6). Locally verified on Linux amd64 and `GOARCH=386`.
- **Todo:** push and confirm the `determinism` job passes. Until then, the M0 exit criterion ("across machines") isn't demonstrated.

#### B7. Sensitive-value tracking is by content (`check`)
- `docs/05` asks for a warning when a sensitive value flows into a ConfigMap or an annotation. M0 searches the output for the value's text (values of 4+ characters; base64 in `binaryData`). Transformed values (hashed, split, encoded differently) aren't found, and an unrelated string containing the value is reported.
- **Option:** taint-tracking string values through Starlark (needs a custom string type; expensive).

### C. Housekeeping (todo)

#### C1. `go.mod` requires Go 1.27.4 (`todo`)
- `go mod init` used the local toolchain version. The code needs Go ≥ 1.24 (`os.Root`; `reflect.TypeFor` 1.22; `context.AfterFunc` 1.21). Lower the `go` directive and check the dependencies' minimum versions. CI uses `go-version-file: go.mod`.

#### C2. YAML library (`check`)
- `gopkg.in/yaml.v3` is no longer maintained as far as I know. The maintained fork is believed to be `go.yaml.in/yaml/v3` (used by `sigs.k8s.io/yaml`). Confirm and switch. Used in `pkg/values`, `pkg/manifest`, `pkg/render`, `pkg/render/canon`, `internal/cli` (`piri.yaml` formatting).

#### C3. Untagged dependencies (`check`)
- `go.starlark.net` and `github.com/bazelbuild/buildtools` are pinned to pseudo-versions (neither tags releases). Decide on an update policy, e.g. a monthly bump with golden tests as the gate. `pkg/eval/dictpos.go` relies on go.starlark.net's AST shape (A17).

#### C4. Generator uses the unauthenticated GitHub API (`todo`, low)
- `make gen-types` is limited to 60 requests/hour. Optionally support `GITHUB_TOKEN`, or download the release tarball instead.

#### C5. No `make` in the dev container (`check`)
- The `Makefile` couldn't be run here. Either add `make` to the container or offer a `go run`-based task script.

#### C6. Repo state (`todo`)
- The work is committed on `main` (conventional commits). There is no remote yet, which B6 needs.

### D. Deferred from the M0 design (todo)

- **M2:** `values.schema.json` packages (currently an error); OCI package references in the library API; `WithCache`.

### E. Documentation (todo, docs left unchanged on purpose)

#### E1. `docs/` describe the design, not the M0 code
Docs are only edited on request. Done so far: native `@std//schema`/`@std//lifecycle` (A16, 2026-11-28).
Sections to update when we choose to: `docs/02` (type system, repo layout, `render.Object` vs `unstructured` (A15), library API options), `docs/04` (`@k8s` mechanism (A1), the limits table now implemented, `objects.filter`), `docs/05` (schema rules A7, the required-field wording, leading-zero warning; `s.dep`, `s.crd` and `values.schema.json` status), `docs/09` (`--max-objects`, `--max-output`, the `KubeProfile` file format), `docs/11` (`quantity` and `__piri_at` in the universe), `docs/12` (M0 status). The divergences are listed in `CHANGELOG.md`.

#### E2. Dangling links to `initial.md` (`fix`)
- `initial.md` was removed, but `docs/README.md` and `docs/01-overview.md` still link to it.

### Done

During M1 (2026-11-28):

- **A5. Object fields take precedence over methods.** Decided (user): fields keep winning. `@std//objects` now has `get`, `copy`, `merge` and `to_dict` functions that work when a CRD field shadows the method, and `piri lint` warns about CRD fields with those names.
- **D (M1 part).** `@std//resources`, the dependency depth limit (16), policy rules PIRI001–007 (PIRI007 uses `spec.multiNamespace`), `piri test` with snapshots, `ctx.deps`/`@<alias>//` loads/`s.dep()`, and `@crd//` types/`s.crd()` are implemented (CHANGELOG M1).
- **Kube profiles for 1.31 only.** Replaced by 1.34–1.37 (user decision: the minors in upstream support).

All on 2026-11-28, after reviewing the follow-ups against `docs/`:

- **A3. In-place list and dict mutations validated late.** Fixed: typed list/map fields check `append`, `extend`, `insert`, index and key assignment, `update` and `setdefault` at the call site (`pkg/k8s/typed/collections.go`).
- **A6. `ctx.values` maps iterated in sorted order.** Fixed: maps keep merged source order (`values.Values.Order`), and `piri lint` re-renders with reversed map order and warns about every field that changes.
- **A7 (part). `s.object` rejected `default=`; YAML merge keys were errors.** Fixed: object defaults are the lowest values layer for the object; merge keys work with YAML precedence. The `--set 007` rule was kept (Helm-compatible), with a new warning for leading-zero numbers in values files.
- **A11. Error output format.** Fixed: `pkg/diag` structured diagnostics, printed as in `docs/02` (source excerpt, caret under the offending argument or key, hint, call stack); values errors in the `docs/05` form; lint output uses the same format.
- **A12 (part). Dict objects had no line number.** Fixed for dict literals with a `"kind"` key (A17).
- **B1. Rendered output isn't fully usable with plain `kubectl apply`.** Decided (user): be sensible, not everything can happen through kubectl. Plain objects render to complete, standard manifests that kubectl, Argo CD and Flux can apply. Features whose semantics live in the applier (`docs/07`: phase ordering, waits and cleanup, generated Secret data, pruning, release tracking) need `piri apply` (M3). They stay visible in the output as annotations (`piri.dev/phase`, `piri.dev/generate`) rather than being emulated. Not a defect; no `--for kubectl` mode. Added: `piri render` warns once per generated Secret that its data comes from `piri apply` (`warning[render]`, not reported by `piri lint`, since using the feature isn't a package problem). Possible later (not planned): mapping phases to Argo CD sync waves/hooks in the M1 Argo CD plugin.
- **A13. Memory watchdog.** Removed at the user's request; memory limits are scheduled last, after all features (B2).
- **B4. Quantity validation was a regex.** Fixed: `pkg/k8s/quantity` parser and canonical formatter, used for validation, plus the `quantity.parse()` built-in from `docs/04`.
- **B5. Vendor Kubernetes versions failed the range check.** Fixed: pre-release/build suffixes are ignored when checking `spec.kube.versions`.
- **D (part).** The `quantity` built-in, the objects-per-render, output-size and load-depth limits, and the 10× cap on `--max-steps` are implemented.
- **New gap: `spec.crds.install`/`typesOnly` silently ignored.** Fixed: installed CRDs render into the `crds` phase; both lists' scopes drive namespace defaulting; empty patterns are errors.
- **New gap: `sensitive = True` had no effect.** Fixed: render warning when a sensitive value appears in a ConfigMap or annotation (B7 lists the limits).
- **New gap: no lint warning for `s.any()`.** Fixed.
- **New gap: `s.crd()` missing.** Fixed: it errors with "planned for M1".
- **New gap: `render --profile` missing; `fmt` didn't format `piri.yaml`.** Fixed: `kind: KubeProfile` files; `piri fmt` and `lint` handle `piri.yaml`.
- **New gap: no library API or render cache key.** Fixed: `piri.NewRenderer(...).Render(ctx, ...)` and `Result.InputDigest`. The object type question remains as A15.
- **E3. `LICENSE`.** Confirmed: the Apache-2.0 license was committed by the user (`chore: add Apache-2.0 license`).
- **A16 / new gap: `@std//schema` and `@std//lifecycle` are native, docs said plain Starlark.** Decided (user): keep both native and adjust the docs. `docs/04` ("`@std`: standard library" and the module table) and `docs/02` (repo layout) now say helper modules are Starlark and these two are native.
