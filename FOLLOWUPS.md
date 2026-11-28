# Follow-ups

Open decisions, risks and to-dos, grouped by the milestone in which they were recorded. `CHANGELOG.md` records what was built in each milestone. This file records what's still open. Each new milestone gets its own `## Mx` section, and IDs are per milestone (e.g. `M0-B1`).

To mark an item done, move it to that milestone's **Done** list with the date and outcome. Don't delete it.

Each item has a **status**: `decide` (a choice to confirm or change), `fix` (known defect or risk), `todo` (planned work), `check` (something to verify).

## M2: Distribution

Recorded 2026-11-28, after M2 was implemented. `CHANGELOG.md` (M2) lists what was built and the divergences from `docs/`.

### A. Design choices made during M2 (confirm or change)

#### A1. The name and `piri.dev` domain are provisional (`decide`, before publishing for real)
- **Decision (user, 2026-11-28):** keep `piri` / `piri.dev` for M2 and mark it provisional (docs/12 open question 1 said "must be fixed before M2").
- **What it affects:** OCI media types and the `dev.piri.schema.kube-version` annotation (`pkg/registry/artifact.go`), `apiVersion: piri.dev/v1alpha1` of `piri.yaml`, `TrustPolicy`, `Policy`, `KubeProfile`, the `piri.dev/*` object annotations, and the module path.
- **Then:** fix it before anything is published outside tests. A rename means re-pushing every published package, since piri won't read the old media types.

#### A2. `values.schema.json` conversion rules (`decide`)
- An object with `properties` and no `additionalProperties` is **closed**, following docs/05 "Strictness" rather than JSON Schema's open default. It stays open if allOf, anyOf, oneOf, if/then/else, dependentSchemas, patternProperties or unevaluatedProperties are present. `{"type": "object"}` with no properties is free-form. This matters for Helm charts' schemas in M4.
- A non-required object property is built from its defaults, like an `s.object`, unless it has `x-piri-optional: true`. Inside `x-piri-k8s-type` values, absent objects stay absent. Other non-required properties without a default are optional (None).

#### A3. The exported schema depends on the Kubernetes version (`decide`)
- `s.k8s`/`s.crd` types come from the bundle of one minor. `push` exports for the package's `defaultProfile`, else the newest bundled minor, and records it as `dev.piri.schema.kube-version` on the schema layer. `lint --against` notes when two exports used different minors.
- **Options:** export one schema per supported minor; or reference Kubernetes types by name instead of embedding them.

#### A4. Signature verification is opt-in per command (`decide`)
- `--verify` (render, lint, test, pull, deps), `piri verify` and `piri.WithVerify` check signatures. A trust policy rule that requires a signature doesn't make a plain `render` of an unsigned package fail. This follows docs/11, which lists `piri verify`, `verify: true` and `--verify`.
- **Option:** verify automatically whenever a trust policy file exists and a rule requiring a signature matches.

#### A5. Trust policy globs (`decide`)
- `*` matches any run of characters, `/` included, in `match`, `issuer` and `subject`, so `oci://ghcr.io/acme/*` covers nested repositories, as the docs/11 examples read.
- **Risk:** a subject pattern like `https://github.com/acme/*` also matches workflows in any acme repository. Users must pin the part that matters.
- **Option:** `*` within a path segment and `**` across.

#### A6. Key signatures go to the public Rekor by default (`decide`)
- Same as cosign: `--key` signing uploads to Rekor unless `--tlog-upload=false`. This publishes the signature and public key in a public log. Key rules verify without a log entry unless `transparencyLog: true`.
- **Option:** default to no upload for key signatures.

#### A7. `deps update` re-resolves everything (`decide`)
- Every constraint goes to its highest match, as `helm dep update` does. There's no "update only X" and no keeping locked versions that still satisfy.
- **Option:** `piri deps update <alias>`, and keep satisfied versions by default (npm `install` vs `update`).

#### A8. Commands fetch locked packages that aren't cached (`decide`)
- `render`, `lint` and `test` fetch missing blobs by the digests in `piri.lock`, so `deps build` is optional. Fetches are pinned and verified, so output stays reproducible, but those commands can touch the network.
- **Option:** an `--offline` flag, or fail with "run piri deps build".

#### A9. Registry and schema details (`decide`)
- The config holds `piri.yaml` as JSON with sorted keys, under `"manifest"`, next to `"lock"`.
- Immutability compares archive digests: identical content is a no-op.
- `--plain-http` is explicit, even for localhost.
- `show values` points its modeline at `values.schema.json` by default.
- `s.one_of` exports as `anyOf`. Exported Kubernetes types have no `required`. piri formats export as `x-piri-format` plus a `pattern`. See CHANGELOG M2 items 13–15.

#### A10. Binary size grew from 9.6 MB to 38.5 MB (`decide`)
- Almost all of it is the Sigstore stack: sigstore-go with protobuf, Rekor's go-openapi client and TUF, and the OIDC flow. oras-go and the JSON Schema validator are small.
- **Options:** accept it; drop the interactive OIDC flow (go-oidc, oauth2); or put signing behind a build tag or a separate `piri-sign` binary.

### B. Risks and known limitations (fix)

#### B1. Keyless signing and public-good verification weren't run against real Sigstore (`check`)
- **Tested:** key signatures end to end, cosign interop in both directions, and keyless *policy* logic (identity globs, digest binding) against sigstore-go's VirtualSigstore.
- **Not run:**
  - Fulcio/Rekor/TSA signing and TUF trusted-root fetching: they need an OIDC token, and a test run would add entries to the public transparency log.
  - The interactive browser login (needs a display and browser).
  - `transparencyLog: true` key rules.
- **Todo:** run the `publish-examples` workflow (C1), which exercises keyless signing from GitHub Actions and verification from a fresh runner.

#### B2. Archive bytes depend on Go's gzip encoder (`check`)
- Archives are byte-identical for a given piri build. A Go release that changes `compress/flate` output would change the digest of identical sources. Re-pushing the same version would then be refused as "different content" (correct, but surprising).
- **Option:** compare and pin the uncompressed tar digest instead.
- Executable bits don't exist on Windows, so a package with 0755 files archives differently there. None of the examples have such files; CI now compares the example archives across operating systems.

#### B3. Verification always needs the registry (`check`)
- Referrers are listed on every verify, even for cached packages, so `--verify` doesn't work offline.
- At most 32 candidate referrers are examined per package.
- **Option:** cache verified bundles by subject digest.

#### B4. `values.schema.json` limits (`fix`, low)
- Recursive and remote `$ref`s are load errors. Patterns must be RE2-compatible, so lookahead is an error.

#### B5. `piri login` can store plaintext credentials (`check`)
- When no credential helper is configured, credentials go into the config file, base64-encoded, as `docker login` does (`AllowPlaintextPut`).

### C. Housekeeping (todo)

#### C1. The `publish-examples` workflow and the new CI step haven't run (`todo`)
- **Needed for the exit criterion:** push the repository to GitHub, then run `publish-examples` (workflow_dispatch or an `examples-*` tag). It publishes to `ghcr.io/<owner>/piri-examples` and verifies from a fresh runner.
- GHCR packages start private; the verify job logs in. Make them public to show anonymous consumption.
- **Done locally:** the same scripts pass against a local registry with key signatures, every example renders byte-identically from the registry, and cosign v3.1.4 verified piri's signatures.

#### C2. `pkg/resolve` has no unit tests of its own (`todo`, low)
- Resolution, locks, stale locks, transitive paths, side-by-side versions and bad digests are covered end to end in `internal/cli/oci_test.go`.

### D. Deferred (todo)

- **SLSA provenance** (`piri push --provenance`) and **`piri images`** (docs/11): not M2 roadmap items.
- **`s.dep` from the schema layer**: docs/05 says dependency schemas can be embedded "without running the dependency's Starlark". `s.dep` still evaluates the dependency's `schema.star`, though OCI dependencies now carry an exported schema.
- **M1-A8** (shared CRD type libraries) is now possible with OCI library dependencies; the examples still vendor the cert-manager CRDs.
- **M3:** package digests in release revisions, `verify: true` in Release files. **M4:** Helm chart dependencies and their provenance.

### E. Documentation (todo, docs left unchanged on purpose)

- `docs/02`: `pkg/archive`, `pkg/cache`, `pkg/lock`, `pkg/trust`, `pkg/registry/registrytest`; `render.Request.Package`/`Resolver`; library options `WithRegistryConfig`, `WithPlainHTTP`, `WithVerify`, `RenderRequest.Version`.
- `docs/03`: config shape (A9); `manifestDigest` covers path dependencies' sections; push target `<repo>/<name>`; immutability by archive digest; default exclusions (top-level `*.piri.tgz`); path dependencies of archives are errors.
- `docs/05`: `x-piri-*` keywords; `values.schema.json` conversion (A2); `anyOf` export; `values.schema.json` auto-detection.
- `docs/09`: `--plain-http`, `--trust-policy`; `--verify` on render/lint/test/pull/deps; `push --key/--identity-token/--tlog-upload/--force`; `show --schema-url`, `show manifest -o json`; `schema export --kube-version/--profile`; `pull --version`.
- `docs/11`: cosign v3 format; trust policy details (globs, `transparencyLog`, `trustedRoot`); `$COSIGN_PASSWORD`; OIDC token sources.
- `docs/12`: M2 status; open question 1 still provisional (A1).

### Done

- **M0-D (M2 part)**: `values.schema.json` packages, OCI references in the library API, `WithCache`: done (CHANGELOG M2).
- **M1-D (M2 part)**: OCI dependencies (`ref:`), `piri.lock` and `piri deps`: done.

## M1: Testing & local dependencies

Recorded 2026-11-28, after M1 was implemented. `CHANGELOG.md` (M1) lists what was built and the divergences from `docs/`.

### A. Design choices made during M1 (confirm or change)

#### A2. Schema files may load library dependencies (`decide`)
- **What:** docs/05 lets `schema.star` load "dependency schemas". The code allows an application dependency's schema file and any file of a library dependency (so shared schema fragments can live in libraries).
- **Option:** restrict to schema files only.

#### A4. `t.render()` and values cases skip policy (`decide`)
- **What:** `piri test` renders without the Policy stage; `t.policy(res)` runs it. docs/10 describes `t.render` as "the full pure pipeline (including transforms and normalize)" and `t.policy` as separate, so policy isn't part of `t.render`. Values-case renders skip it too; `piri lint` reports policy.
- **Option:** fail values cases on error-level violations.

#### A6. Kubernetes bundles are generated from `.0` tags (`decide`)
- **What:** `1.34` means 1.34.0 in `ctx.kube.version`. Patch releases rarely change OpenAPI, but `ctx.kube.version.patch` is always 0 for offline renders.
- **Option:** generate from the latest patch at release time.

#### A8. Third-party CRD types are vendored per package (`decide`)
- **What:** `@crd` types only come from CRDs a package or a direct dependency ships. podinfo and metrics-server each copy cert-manager's Certificate CRD (metrics-server also Issuer, ~375 KB) under `crds/` as `typesOnly`.
- **Option:** a shared `cert-manager-types` library like `examples/monitoring`, once OCI distribution (M2) makes shared libraries practical; or let a package use its own `crds.install` CRDs for consumers.

#### A9. `global` values need `getattr` (`decide`)
- **What:** Helm's `global` is a Starlark reserved word, so cert-manager's port reads `getattr(ctx.values, "global")`. Options: document it in docs/05, or let lint suggest another name for new packages.

#### A10. `@monitoring` helper coverage (`todo`, low)
- `service_monitor()` has no `targetPort`, `matchExpressions` or `honorLabels`, and there is no PodMonitor type; cert-manager builds its ServiceMonitor with the `@crd` constructor directly and skips `prometheus.podmonitor`.

### B. Risks and known limitations (fix)

#### B1. Argo CD plugin deferred (`todo`)
- **Decision (user, 2026-11-28):** no Argo CD command in the piri CLI. The plugin (a docs/12 M1 item) will be a **separate repository** built on the library API (`piri.NewRenderer`), done later.
- **Carry over from the removed prototype** (`piri argocd generate|discover` and `deploy/argocd`, in git history at `5cc8924`):
  - inputs: release `ARGOCD_APP_NAME`, namespace `ARGOCD_APP_NAMESPACE`, profile from `KUBE_VERSION`, `ctx.kube.has()` extras from `KUBE_API_VERSIONS`; parameters arrive as JSON in `ARGOCD_APP_PARAMETERS` (the `PARAM_*` env form loses map-key case and dots);
  - confine values and policy files to the repository checkout (and rely on Argo CD rejecting out-of-bounds symlinks);
  - a cluster on an unbundled minor fails to render; consider falling back to the nearest bundled minor with a warning;
  - phases, waits, cleanup and generated Secret data don't happen under Argo CD (M0-B1); an opt-in mapping of phase `order` to `argocd.argoproj.io/sync-wave` remains an option;
  - test on kind with a real Argo CD.
- **Library API gaps it will need:** an option for extra API versions (today only through `WithProfile(profile.New(v, apis))`), and values from an in-memory YAML string.
- **Alternative:** with Release files (M3) the plugin can be a one-line `piri render -f release.yaml ...`, configuration living in Git.

### C. Housekeeping (todo)

#### C1. The CI workflow changed and still hasn't run (`todo`)
- It now lints and tests every example and compares renders of all application examples across operating systems (M0-B6 still applies: no remote yet).

### D. Deferred from the M1 design (todo)

- ~~**M2:** OCI dependencies (`ref:`), `piri.lock` and `piri deps`.~~ Done in M2 (see M2 Done).
- **M3:** `t.render(transforms =)` (fails with "planned for M3"), policy configuration from Release files, Starlark policy functions (`starlark:` in a policy file fails with "planned for M3").
- **M4:** Helm chart dependencies (`helm:`).

### E. Documentation (todo, docs left unchanged on purpose)

- `docs/02`: `pkg/resolve`, `pkg/policy`, `pkg/testing` (package name `testing`); `Diagnose` returns lists.
- `docs/04`: `@std//objects` method functions, `ctx.deps.<library>` behavior. (`@crd` exports and `type(path)`: done.)
- `docs/05`: what schema files may load (A2). ("Merge semantics" `null` rule: done.)
- `docs/06`: the standalone `kind: Policy` file format for `--policy`.
- `docs/09`: `piri test` takes no values flags; `--policy` on `render`/`lint`/`test`; exit code 3 from `render`.
- `docs/10`: `t.render` and cases skip policy (A4); snapshot paths `tests/snapshots/<file>/<name>.yaml` use the test file name without `.star` (`main_test`).
- `docs/12`: M1 status (the Argo CD plugin moved out, B1); bundled minors are 1.34–1.37.

### Done

- **M0-A4. Typed sub-objects were shared by reference.** Decided (user): copy on assignment, consistent with how dicts are converted; docs/04 updated. Considered: references with freezing (Starlark norm), freeze on attach, an error on a second attach.
- **M0-A2. `@k8s` module paths.** Decided (user): API group/version, like `@crd` (`@k8s//networking.k8s.io/v1`), with `core/v1` and `meta/v1` as the only special cases. Generator, bundles, examples and docs/04 updated.
- **A3. No CLI override for policy levels.** Fixed: `--policy <file>` (`kind: Policy`) on `render`, `lint` and `test`. Starlark policy functions and Release files stay in M3.
- **A1. `@crd` modules exported kinds only.** Decided (user): keep one constructor per kind and add `Kind.type(path)` for nested schemas (option 2 of: keep, path-derived names, path lookup). docs/04 "@crd" updated.
- **A7. Map defaults couldn't lose a key.** Fixed (user chose option 1): `null` deletes a key inside a map value, including from the default, and still resets a schema field to its default (CHANGELOG M1 "Fixed").

## M0: Render core

Recorded 2026-11-28, after M0 was implemented. Reviewed against `docs/` the same day; choices that broke the docs were fixed (see **Done**).

### A. Design choices made during M0 (confirm or change)

#### A1. Kubernetes types are a data bundle, not generated Go code (`decide`)
- **What:** `internal/gen/k8stypes` compiles the OpenAPI v3 spec into `pkg/k8s/kubedata/<minor>.json.gz`, and `pkg/k8s/typed` builds the `@k8s` constructors from it at runtime. `docs/02` and `docs/04` describe generated Go constructors.
- **Review:** the behavior matches the docs, only the mechanism differs; the docs never promise Go-level types to library users. Kept.
- **Why:** each minor is about 21 KB instead of tens of thousands of lines of Go, adding a version is a data change, and CRDs (M1) can use the same runtime.
- **Open:** the bundle has no field descriptions, and editor hover docs and the LSP (M5) need them. Option: keep a separate optional descriptions bundle (about 10× the size), loaded only by tooling.
- **Then:** update `docs/02` and `docs/04` (see E1).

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

- ~~**M2:** `values.schema.json` packages; OCI package references in the library API; `WithCache`.~~ Done in M2 (see M2 Done).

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
