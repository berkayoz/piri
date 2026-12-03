"""The cert-manager CRDs, rendered when crds.enabled or installCRDs is set.

files/cert-manager.crds.yaml is the release's cert-manager.crds.yaml, unchanged.
Its metadata is replaced with the chart's CRD labels for this release. CRDs
outside a phase go to the built-in `crds` phase, which runs before `main`.
"""

load("//lib/names.star", "global_values")

CRDS_FILE = "files/cert-manager.crds.yaml"

def crd_labels(ctx: Ctx) -> dict[str, str]:
    labels = {
        "app": ctx.package.name,
        "app.kubernetes.io/name": ctx.package.name,
        "app.kubernetes.io/instance": ctx.release.name,
        "app.kubernetes.io/component": "crds",
        "app.kubernetes.io/version": ctx.package.app_version,
    }
    return labels | global_values(ctx).commonLabels

def crds(ctx: Ctx) -> list[Any]:
    v = ctx.values
    out: list[Any] = []
    for crd in yaml.decode_all(ctx.files.read(CRDS_FILE)):
        if not crd:
            continue
        metadata = crd["metadata"]
        metadata["labels"] = crd_labels(ctx)

        # helm.sh/resource-policy: keep has no meaning to piri. piri never
        # prunes CRDs unless --prune-crds; crds.keep also opts out of that.
        metadata.pop("annotations", None)
        if v.crds.keep or v.installCRDs:
            metadata["annotations"] = {"piri.dev/prune": "false"}
        out.append(crd)
    return out
