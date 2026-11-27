# piri Design Documents

> **piri** is a Kubernetes package manager in which packages are written in Starlark and render to typed objects instead of templated text.

These documents describe the design for v1 and record concrete decisions. Where a decision is still open, it says so and links to [Roadmap & Open Questions](12-roadmap.md).

## Reading order

| # | Document | What it covers |
|---|----------|----------------|
| 01 | [Overview](01-overview.md) | Problem statement, goals, non-goals, design principles, prior art, glossary |
| 02 | [Architecture](02-architecture.md) | Components, pipeline, core data model, Go module layout |
| 03 | [Packages](03-packages.md) | Package layout, `piri.yaml` manifest, dependencies, lockfile, OCI distribution |
| 04 | [Starlark Runtime](04-starlark-runtime.md) | Dialect, `load()` resolution, `main(ctx)` contract, `ctx` reference, built-in modules, sandbox limits |
| 05 | [Values & Schema](05-values-and-schema.md) | Values sources and precedence, schema DSL, JSON Schema export, sensitive values |
| 06 | [Rendering & Transforms](06-rendering-and-transforms.md) | Render pipeline, subpackage rendering, post-render transforms, policy |
| 07 | [Releases & Apply](07-releases-and-apply.md) | Release storage, diff, server-side apply, ordering, lifecycle phases, pruning, rollback |
| 08 | [Helm Interop](08-helm-interop.md) | Using Helm charts as dependencies, migrating existing Helm releases |
| 09 | [CLI](09-cli.md) | `piri` command reference and global flags |
| 10 | [Testing](10-testing.md) | Package unit tests, snapshot tests, `piri test` |
| 11 | [Security](11-security.md) | Threat model, sandbox guarantees, signing, secrets handling |
| 12 | [Roadmap & Open Questions](12-roadmap.md) | Milestones and unresolved decisions |

## Conventions

- **MUST / SHOULD / MAY** are used in the RFC 2119 sense when describing required behavior.
- Code blocks marked `python` are Starlark (for syntax highlighting).
- `piri.dev/...` is a placeholder API group and annotation prefix until a domain is chosen.
