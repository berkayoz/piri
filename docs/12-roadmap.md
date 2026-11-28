# 12 — Roadmap & Open Questions

## Milestones

The evaluator is the easy part. Most of the work, and most of the trust, is in apply, release tracking and lifecycle. We ship **render-only** first, because it's already useful with `kubectl apply`, Argo CD or Flux, and it lets the package format settle before release semantics are locked in.

### M0: Render core
- `go.starlark.net` embedding, dialect options, `load()` resolution for `//` and `@std`
- `ctx` (values, release, package, kube, files)
- OpenAPI → `@k8s` constructor generator for 1 kube minor; typed values with unknown-field errors
- Schema DSL, values merge, strict validation, provenance in errors
- Normalize + canonical YAML output
- `piri init`, `render`, `lint` (single version), `fmt`
- **Exit criterion:** a non-trivial package (web app + Redis written natively) renders byte-identically across runs and machines.

### M1: Testing & local dependencies
- `piri test`: values snapshot cases, `*_test.star`, `t` API
- `path:` dependencies, `ctx.deps.*.render()`, library `load()`s
- Multi-version kube profiles and the lint/test matrix
- `@crd` types from bundled CRDs
- Argo CD Config Management Plugin
- **Exit criterion:** three real-world packages ported from popular Helm charts, with tests.

### M2: Distribution
- OCI push/pull, media types, reproducible packaging
- `piri.lock`, version resolution, content-addressed cache
- `piri show`, JSON Schema export, `lint --against`
- Signing and verification with cosign (piri has no signing code; `deps list -o refs` feeds `cosign verify`)
- **Exit criterion:** packages are consumable from GHCR with verified signatures.

### M3: Releases & apply
- Kube profile discovery, SSA apply, server dry-run diff
- Release storage, locking, history
- Waves, kstatus waiting, pruning, rollback, uninstall
- Lifecycle phases, generated secrets, adoption
- Release files, transforms, policy configuration
- **Exit criterion:** upgrade/rollback/uninstall test suite passes on kind against 4 kube minors, including failure injection (killed process mid-apply, webhook down, immutable field change).

### M4: Helm bridge
- Helm charts as dependencies, hooks → phases, double-render non-determinism detection
- Direct chart install
- `piri migrate helm`
- **Exit criterion:** the top 20 Artifact Hub charts install through piri with a no-op diff against a Helm install of the same chart.

### M5: Beyond the CLI (post-1.0)
- Language server: completion and hover docs for `@k8s` fields, `ctx`, schema, and values files
- `piri test-release` (live smoke tests on a cluster)
- Optional controller (a `Release` CRD reconciled in-cluster), or deeper Flux/Argo integration
- Package discovery / Artifact Hub integration

## Open questions

| # | Question | Current leaning | Notes |
|---|----------|-----------------|-------|
| 1 | Final name and API group domain (`piri.dev` is a placeholder) | — | Affects annotations, media types, API versions; must be fixed before M2 |
| 2 | Release store: Secrets vs a `Release` CRD | Secrets for v1 | A CRD gives better `kubectl` UX and status, but needs cluster-admin to install. Could be added as an optional backend |
| 3 | Any controlled cluster lookup during render? | No | Covered by `ctx.kube.has()` + generated secrets. Revisit if real packages can't avoid it; it would be an opt-in, recorded input (`--allow-lookup`) whose results are stored in the revision |
| 4 | Field naming in constructors: camelCase vs snake_case | camelCase | Matches API docs and YAML; Starlark-style snake_case would be nicer to read but needs translation everywhere |
| 5 | Memory limits for untrusted renders | Subprocess + rlimit for servers; best effort in CLI | Could contribute an allocation counter upstream to go.starlark.net |
| 6 | Should `schema.star` defaults be the only default source? | Yes | Some authors will want `values.yaml`; `piri show values` generates one. Re-evaluate after porting charts in M1 |
| 7 | Multi-cluster / multi-release orchestration (`piri apply` of many Release files with ordering) | Out of scope for v1 | Many users want it ("helmfile"); a `piri apply -f dir/` with dependencies between releases is a candidate for M5 |
| 8 | How long to support each kube minor in `@k8s` | Last 4 minors at piri release time | Older profiles could be downloadable instead of embedded, to keep the binary small |
| 9 | Should packages be able to declare required policy (e.g. "must run with PIRI001=error")? | No | Policy belongs to the consumer; revisit if registries want quality badges |
| 10 | Helm 4 engine vs v3 | Track v3 until v4 is widely used | Engine is behind `pkg/helmcompat` so it can be swapped |
| 11 | Allow transforms to come from OCI (shared org transforms)? | Probably yes, as library packages exposing `transform` | Needs the same signing/verification path |
