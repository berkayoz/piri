# 02 — Architecture

## Pipeline

piri is a pipeline of stages. Every stage before **Apply** is pure: it reads only its inputs and never contacts the cluster. The exception is the kube profile, which can be *discovered* from the cluster before the pipeline starts, and that discovery is recorded in the revision.

```mermaid
flowchart LR
    subgraph Pure["Pure (piri render)"]
        R[Resolve] --> L[Load]
        L --> V[Values]
        V --> E[Evaluate]
        E --> D[Dependencies]
        D --> T[Transform]
        T --> N[Normalize]
        N --> P[Policy]
    end
    subgraph Effects["Effects (piri apply)"]
        P --> PL[Plan / Diff]
        PL --> A[Apply phases]
        A --> W[Wait]
        W --> PR[Prune]
        PR --> S[Record revision]
    end
```

| Stage | Input | Output | Doc |
|-------|-------|--------|-----|
| **Resolve** | Package ref, `piri.lock` | Content-addressed package tree (root + deps) | [03](03-packages.md) |
| **Load** | Package tree | Parsed, compiled Starlark modules | [04](04-starlark-runtime.md) |
| **Values** | Defaults, values files, `--set`, schema | Validated, defaulted, frozen values | [05](05-values-and-schema.md) |
| **Evaluate** | Modules, `ctx` | `RenderResult` (phases of objects) | [04](04-starlark-runtime.md) |
| **Dependencies** | `ctx.deps.*.render()` calls | Objects from subpackages, merged into the result | [06](06-rendering-and-transforms.md) |
| **Transform** | `RenderResult`, release transforms | Modified `RenderResult` | [06](06-rendering-and-transforms.md) |
| **Normalize** | `RenderResult` | Defaults filled (namespace, labels), sorted, deduplicated | [06](06-rendering-and-transforms.md) |
| **Policy** | Objects | Pass, warnings, or errors | [06](06-rendering-and-transforms.md) |
| **Plan / Diff** | Objects, live state, previous inventory | `Plan` (creates/updates/deletes per phase) | [07](07-releases-and-apply.md) |
| **Apply / Wait / Prune** | `Plan` | Cluster changes | [07](07-releases-and-apply.md) |
| **Record** | Outcome | Revision stored in the cluster | [07](07-releases-and-apply.md) |

`piri render` runs the pure half and prints YAML. `piri apply` runs the full pipeline. `piri diff` stops after Plan.

## Core data model

These Go types are the contracts between stages. They're internal in v1 but shaped so they can be exposed as a public library API.

```go
// A fully resolved, content-addressed package.
type Package struct {
    Manifest Manifest           // parsed piri.yaml
    Digest   digest.Digest      // sha256 of the canonical package tarball
    Files    fs.FS              // read-only, in-memory
    Deps     map[string]*Package // alias -> resolved dependency
}

// Everything the evaluator needs. Hashable; the hash is the render cache key.
type RenderInput struct {
    Package    *Package
    Values     Values       // validated + defaulted
    Release    ReleaseInfo  // name, namespace, revision, operation
    Profile    KubeProfile  // kube version + API resource list
    Transforms []Transform
}

type RenderResult struct {
    Phases   []Phase   // ordered; see 07
    Notes    string    // optional post-install text from the package
    Warnings []Diagnostic
}

type Phase struct {
    Name    string
    When    []Operation // install, upgrade, rollback, uninstall
    Wait    WaitPolicy
    Cleanup CleanupPolicy
    Objects []*unstructured.Unstructured
}

type Plan struct {
    Release  ReleaseInfo
    Phases   []PhasePlan // each: creates, updates (with diffs), unchanged
    Prune    []ObjectRef // in the previous inventory, not in the new one
    Conflicts []FieldConflict
}
```

**Determinism contract:** `Render(RenderInput) -> RenderResult` MUST be a pure function. Its output serializes canonically (sorted map keys, stable object order; see [06](06-rendering-and-transforms.md#normalize)), so `sha256(RenderInput)` is a valid cache key and two renders can be compared byte for byte.

## Components

### Resolver (`pkg/resolve`)
Turns `oci://registry/org/pkg:1.2.3`, a local path, or a `piri.lock` entry into a `Package` tree. Verifies digests against the lockfile and optionally verifies signatures ([11](11-security.md)). Uses a content-addressed cache at `$XDG_CACHE_HOME/piri/blobs/sha256/...`.

### Loader (`pkg/eval/loader`)
Implements Starlark's `Thread.Load`. Maps `load()` labels to files in the package tree, built-in modules, or dependency packages. Compiles each module once per package digest and caches the compiled program.

### Evaluator (`pkg/eval`)
Embeds `go.starlark.net`. Builds the `ctx` value, calls `main(ctx)`, and converts the return value into a `RenderResult`. Enforces execution-step and output-size limits.

### Type system (`pkg/k8s/types`, generated)
Starlark constructors for every Kubernetes kind, generated from OpenAPI v3 per supported minor version. CRD types are generated on demand from CRD manifests that packages bundle or reference. See [04](04-starlark-runtime.md#the-k8s-module-generated-constructors).

### Values engine (`pkg/values`)
Merges values sources, validates them against the compiled schema, fills defaults, and produces a frozen Starlark struct.

### Transformer (`pkg/transform`)
Applies JSON patches, strategic merge patches and Starlark transform functions to a `RenderResult`.

### Policy engine (`pkg/policy`)
Runs built-in rules and user Starlark policy functions against the normalized objects.

### Planner & Applier (`pkg/apply`)
Discovery, server-side apply with field manager `piri`, 3-way diff, phase ordering, readiness via kstatus, pruning.

### Release store (`pkg/release`)
Reads and writes release revisions as Secrets in the release namespace. Takes a lease-based lock so concurrent operations on one release can't interleave.

### Registry client (`pkg/registry`)
OCI push and pull via `oras-go`, with piri media types. Uses Docker credential helpers for auth.

### Helm compatibility (`pkg/helmcompat`)
Wraps the Helm SDK's template engine to render charts as dependencies, and imports Helm release history for migration. See [08](08-helm-interop.md).

## Repository layout

```
cmd/piri/                 # CLI entrypoint (cobra)
pkg/
  resolve/                # package refs, lockfile, cache
  registry/               # OCI client, media types
  manifest/               # piri.yaml types + validation
  eval/                   # Starlark embedding, ctx, limits
    loader/
    builtins/             # json, yaml, base64, hash, strings, semver, ...
  k8s/
    types/                # GENERATED constructors per kube minor
    profile/              # kube profiles (version + API resources)
  stdlib/                 # @std Starlark helper modules (embedded .star files); schema and lifecycle are native
  values/                 # merge, schema DSL, JSON Schema export
  transform/
  policy/
  apply/                  # plan, SSA, wait, prune
  release/                # revision storage, locking, history
  helmcompat/
  testing/                # piri test runner, assertions, snapshots
internal/
  gen/                    # OpenAPI -> Starlark constructor generator
docs/
```

## Embedding as a library

The pure half is exposed as a small Go API so GitOps tools and controllers can call it without shelling out:

```go
r := piri.NewRenderer(piri.WithCache(dir), piri.WithProfile(profile))
res, err := r.Render(ctx, piri.RenderRequest{
    Package: "oci://ghcr.io/acme/myapp:1.4.0",
    Values:  []piri.ValuesSource{piri.File("prod.yaml")},
    Release: piri.ReleaseInfo{Name: "myapp", Namespace: "web"},
})
```

The first integration target is an Argo CD Config Management Plugin that runs `piri render`.

## Errors and diagnostics

All stages report errors as `Diagnostic{Severity, Stage, Location, Message, Hint}`.

- Starlark errors include the full Starlark call stack, with package-relative paths and the package name@version for frames inside dependencies.
- Values and schema errors include a JSON path (`.ingress.hosts[0].host`) and the source file that set the value.
- Unknown-field errors include a "did you mean" suggestion based on edit distance.

Example:

```
error[eval]: Deployment.spec.template.spec.containers[0]: unknown field "imagePullPolicyy"
  --> lib/deployment.star:22:9
   |
22 |         imagePullPolicyy = "IfNotPresent",
   |         ^^^^^^^^^^^^^^^^
   = hint: did you mean "imagePullPolicy"?
  called from main.star:31:20 in main
```
