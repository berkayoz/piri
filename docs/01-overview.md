# 01 — Overview

## Problem

Helm is the default way to package and install Kubernetes applications. Its main design weakness is that it uses **text templating** (Go `text/template`) to produce a **structured format** (YAML). That causes:

- Indentation and quoting bugs (`nindent`, `toYaml | indent`, `quote`), which are the most common chart defects.
- Unreadable `_helpers.tpl` files, because there are no real functions, modules or data structures.
- No validation of output objects until the API server rejects them at apply time.
- Hooks implemented as annotations on otherwise ordinary objects, with surprising ordering, deletion and retry semantics.
- Mutating a chart's output without forking it requires a `--post-renderer` executable outside the tool.
- `lookup` and `rand*` functions make rendering non-deterministic, which breaks GitOps diffing.

## Goals

1. **Structured rendering.** Packages build Kubernetes objects as data and piri serializes them. No text templating anywhere in the pipeline.
2. **Typed objects.** Object constructors are generated from the Kubernetes OpenAPI spec (and CRD schemas), so a misspelled field fails when the package is evaluated, not when it is applied.
3. **Hermetic, deterministic rendering.** Same package + same values + same kube profile → byte-identical output. No network, clock, randomness or cluster lookups during render.
4. **Safe third-party code.** Evaluating an untrusted package cannot read arbitrary files, make network calls, or run forever.
5. **Simple for consumers.** People installing a package write YAML values, never Starlark (unless they choose to write a transform).
6. **First-class escape hatches.** Post-render transforms (patches or Starlark functions) are part of the release definition, not an external plugin.
7. **Trustworthy apply.** Server-side apply, a precise inventory, correct pruning, readiness waiting, and explicit lifecycle phases.
8. **Ecosystem bridge.** Existing Helm charts can be used as dependencies, and existing Helm releases can be adopted.
9. **GitOps-friendly.** `piri render` is a pure function that Argo CD / Flux can call, and the Go library can be embedded in controllers.

## Non-goals (v1)

- **A new language.** We use Starlark as-is with a fixed set of dialect options. No custom syntax.
- **A type system in the language.** Typing comes from generated constructors and the values schema, not from Starlark itself.
- **A cluster-side controller.** v1 is a CLI plus a Go library. A controller is on the roadmap.
- **Replacing GitOps tools.** piri renders and applies. Argo CD / Flux remain the right tools for continuous reconciliation.
- **Translating Helm templates into Starlark.** Helm charts are rendered by the Helm engine and consumed as objects.
- **Running arbitrary programs at install time** (Helm's `--post-renderer` binaries, exec plugins). Extension is through Starlark.

## Design principles

1. **Data in, data out.** Every stage of the pipeline takes and returns structured objects.
2. **Purity by default, effects at the edges.** Rendering is pure. Anything that touches the cluster happens in the apply stage and is visible in the plan.
3. **Static metadata is static.** Anything a registry, UI or dependency resolver needs (name, version, dependencies, values schema) can be read **without evaluating Starlark**.
4. **Explicit over magic.** No global values shared across dependencies, no implicit hook annotations, no namespace injection that `piri render` doesn't show.
5. **Fail early, fail loudly.** Unknown fields, schema violations and policy errors stop the pipeline with a precise location (file:line for Starlark, JSON path for values).
6. **Plan before apply.** Every mutating command can show the exact diff first, and `--dry-run=server` is supported throughout.

## Prior art

| Tool | Language | What we take | Where we differ |
|------|----------|--------------|-----------------|
| **Helm** | Go templates | Release concept, OCI distribution, values files, ecosystem | Structured rendering, typed objects, explicit phases, SSA, built-in transforms |
| **Carvel ytt** | Starlark inside YAML | Starlark sandbox, overlays | Pure Starlark files instead of YAML annotations; typed constructors; release management built in |
| **Carvel kapp** | — | Inventory-based apply, change groups, waiting | Integrated with the renderer; phases are defined by the package |
| **Skycfg (Stripe)** | Starlark | Typed objects from Go/protobuf types | OpenAPI-sourced types (so CRDs work too); package and release model |
| **Isopod (Cruise)** | Starlark | Starlark for Kubernetes objects | Package distribution, values schema, hermetic render |
| **Tilt** | Starlark | Familiar Starlark UX | Production deployment rather than the inner dev loop |
| **CUE / Timoni** | CUE | Schema-first validation, OCI modules | Python-like language instead of unification |
| **Jsonnet / Tanka** | Jsonnet | Library-based composition | More familiar language; package manager built in |
| **KCL** | KCL | Kubernetes-focused config language | No new language to learn |
| **cdk8s** | TS / Python / Go | Typed constructs from OpenAPI | Sandboxed and hermetic; packages are not arbitrary programs |
| **Kustomize** | YAML patches | Strategic merge / JSON patches | Patches are one transform type among several, applied after render |

Our position: **Starlark packages that render purely to typed objects, OpenAPI as the type source, post-render transforms as a first-class feature, server-side apply with a proper inventory, and consumption of existing Helm charts.**

## Glossary

| Term | Meaning |
|------|---------|
| **Package** | A versioned directory of Starlark code plus `piri.yaml` and defaults, distributed as an OCI artifact. The equivalent of a Helm chart. |
| **Application package** | A package with a `main(ctx)` entrypoint that renders objects. |
| **Library package** | A package that only exports Starlark functions for others to `load()`. It cannot be installed. |
| **Values** | User-supplied configuration (YAML/JSON), validated against the package schema. |
| **Release** | A named installation of a package into a cluster namespace, with a history of revisions. |
| **Revision** | One applied state of a release: package digest + values + transforms + rendered inventory. |
| **Render** | Pure evaluation: package + values + context → list of objects. |
| **Transform** | A post-render modification supplied by the person installing the package (patch or Starlark function). |
| **Phase** | A named, ordered group of objects applied together, optionally waited on and cleaned up. Replaces Helm hooks. |
| **Inventory** | The exact set of objects owned by a release revision, used for diff, prune and uninstall. |
| **Kube profile** | The Kubernetes version and set of available API resources that type constructors and the render context are built against. |
