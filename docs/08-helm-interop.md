# 08 — Helm Interop

Helm's real advantage is its ecosystem: thousands of charts and many existing releases. piri bridges it in three ways:

1. **Helm charts as dependencies** of piri packages.
2. **Installing a Helm chart directly** as a piri release, gaining transforms, SSA, phases and pruning.
3. **Migrating existing Helm releases** to piri without downtime.

piri doesn't translate Helm templates into Starlark. Charts are rendered by the real Helm template engine, linked as a Go library (`helm.sh/helm/v3/pkg/engine`, or v4 once that's stable), and their output is parsed into objects. From then on, chart output is ordinary piri data.

## Helm charts as dependencies

```yaml
# piri.yaml
spec:
  dependencies:
    - name: postgresql
      helm:
        repo: oci://registry-1.docker.io/bitnamicharts   # or https://... classic repo
        chart: postgresql
      version: 15.x
```

```python
# main.star
def main(ctx):
    pg = ctx.deps.postgresql.render(values = {
        "auth": {"database": "app", "existingSecret": fullname(ctx) + "-db"},
        "primary": {"persistence": {"size": ctx.values.db.size}},
    })
    pg = pg.filter(lambda o: o.kind != "NetworkPolicy")
    return [app_objects(ctx), pg]
```

The dependency interface is the same as for piri packages (`render()` returns a `RenderResult`), so the parent's code doesn't care which kind of dependency it is.

### How a chart is rendered

| Helm concept | piri behavior |
|--------------|---------------|
| `.Values` | Chart `values.yaml` defaults, merged with values passed to `render()`. Validated with the chart's `values.schema.json` if it has one |
| `.Release.Name` / `.Namespace` | From `render(name=)` (default `<parent>-<alias>`) and the release namespace |
| `.Release.Revision` | Always `1`; `.Release.IsInstall` always true, `.IsUpgrade` false. Using the real values would make output depend on history, and piri warns if a chart's output depends on them |
| `.Capabilities` | From the kube profile (version + API resources) |
| `lookup` | **Always returns empty**, and piri warns once per chart that calls it |
| `.Files`, subcharts, `tpl`, `include` | Supported natively by the Helm engine |
| `crds/` directory | Objects go into the `crds` phase |
| `NOTES.txt` | Available as `res.notes` |

Output is parsed into objects. Objects of known kinds are typed and validated during Normalize like any other object.

### Helm hooks → phases

Objects with `helm.sh/hook` annotations are moved into phases scoped to the dependency:

| Hook | Phase | `order` | `when` |
|------|-------|---------|--------|
| `pre-install`, `pre-upgrade` | `<alias>-pre` | -50 | install / upgrade as annotated |
| `post-install`, `post-upgrade` | `<alias>-post` | 50 | install / upgrade as annotated |
| `pre-rollback` / `post-rollback` | `<alias>-pre` / `<alias>-post` | ±50 | rollback |
| `pre-delete` | `<alias>-pre-delete` | -50 | uninstall |
| `post-delete` | — | — | **Not supported**; warning. Nothing is left to wait on after deletion |
| `test` | — | — | Dropped; `piri test-release` can run them later ([12](12-roadmap.md)) |

- `helm.sh/hook-weight` becomes sub-ordering within the phase, applied as sequential waves by weight.
- `helm.sh/hook-delete-policy` maps to `cleanup`: `hook-succeeded` → `on_success`, `before-hook-creation` → `before_next`, `hook-failed` → `always` (closest match; warning). With no policy, the closest match is `before_next`.
- Hook objects are ephemeral ([07](07-releases-and-apply.md#persistent-vs-ephemeral-objects)), like in Helm.
- Hook annotations are removed from the output, so a later `helm` can't misinterpret them.

### Non-deterministic charts

Many charts call `randAlphaNum` and similar functions in Secret templates, so the output changes on every render. piri handles this:

1. Each Helm dependency is rendered **twice**.
2. Leaf values that differ between the two renders are marked non-deterministic.
3. For `Secret` objects, those keys are turned into **generated secret keys** ([07](07-releases-and-apply.md#generated-secrets)): created once and preserved afterwards. This is what chart authors intended with the `lookup` + `rand` pattern.
4. Non-deterministic values anywhere else (for example a random annotation) are an error, unless the dependency sets `helm.allowNondeterministic: true`. In that case piri keeps the first render and warns.

The double render costs extra time. Results are cached by `(chart digest, values, profile)`.

## Installing a Helm chart directly

```
piri apply mydb oci://registry-1.docker.io/bitnamicharts/postgresql --version 15.5.38 -f db-values.yaml
```

piri detects the Helm chart media type and wraps the chart in an implicit package:

```python
def main(ctx):
    return ctx.deps.chart.render(values = ctx.values.to_dict(), name = ctx.release.name)
```

The values schema is the chart's `values.schema.json` if present, otherwise `s.any()`. This gives existing charts piri's transforms, policy, SSA, pruning, phases, inventory and diff, with no changes to the chart.

## Migrating Helm releases

```
piri migrate helm <release> -n <namespace> [--package <piri package or chart ref>] [--remove-helm-history]
```

Steps:

1. Read the latest `deployed` Helm release Secret (`sh.helm.release.v1.<release>.v<n>`), and from it the chart, values and manifest.
2. Build an inventory from the Helm manifest. Hook objects are ignored.
3. Render the target:
   - by default, the same chart and values through the direct-chart wrapper, so the migration is a no-op;
   - with `--package`, the new piri package with converted values. Only values the user supplies are used; the Helm values aren't mapped automatically.
4. Show the plan. For a same-chart migration, the plan should show **only metadata changes** (piri labels and annotations). piri warns if it shows anything else.
5. Apply with **force-conflicts on the fields piri renders**. This takes field ownership from the `helm` manager (Helm 3 uses client-side apply; Helm 4 uses SSA with its own manager). Objects in the Helm inventory that piri doesn't render are listed and kept, not pruned, during migration.
6. Write piri revision 1 with `operation: migrate`, which records the Helm release name and revision.
7. With `--remove-helm-history`, delete the Helm release Secrets so `helm upgrade` can no longer touch these objects. Without it, piri warns that both tools now think they own the release.

A typical path to a native package: `piri migrate helm` (no-op) → change the release's `package` to the native piri package → `piri diff` → `piri apply`. Objects with the same identity are updated in place, and objects that disappear are pruned.

## Compatibility limits

- No Helm plugins, no `--post-renderer` executables. Use transforms.
- Chart `lookup` returns empty, so charts that depend on it for correctness (not just "create once" secrets) may need values overrides or transforms.
- Library charts (`type: library`) can only be used through the application charts that depend on them.
- Helm's `.Release.Revision`-based behavior (rare) isn't reproduced.
