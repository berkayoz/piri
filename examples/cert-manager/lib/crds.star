"""The cert-manager CRDs, rendered when crds.enabled (or the deprecated installCRDs).

files/cert-manager.crds.yaml is the release's cert-manager.crds.yaml, unchanged.
Its metadata is replaced with the chart's CRD labels for this release. CRDs
outside a phase go to the built-in `crds` phase, which runs before `main`.
"""

load("//lib/common.star", "global_values")

CRDS_FILE = "files/cert-manager.crds.yaml"

def crd_labels(ctx):
    labels = {
        "app": ctx.package.name,
        "app.kubernetes.io/name": ctx.package.name,
        "app.kubernetes.io/instance": ctx.release.name,
        "app.kubernetes.io/component": "crds",
        "app.kubernetes.io/version": ctx.package.app_version,
    }
    labels.update(global_values(ctx).commonLabels)
    return labels

def crds(ctx):
    v = ctx.values
    if not (v.crds.enabled or v.installCRDs):
        return []
    out = []
    for crd in yaml.decode_all(ctx.files.read(CRDS_FILE)):
        if not crd:
            continue
        md = crd["metadata"]
        md["labels"] = crd_labels(ctx)

        # helm.sh/resource-policy: keep has no meaning to piri. piri never
        # prunes CRDs unless --prune-crds; crds.keep also opts out of that.
        md.pop("annotations", None)
        if v.crds.keep or v.installCRDs:
            md["annotations"] = {"piri.dev/prune": "false"}
        out.append(crd)
    return out
