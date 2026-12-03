"""Recommended Kubernetes labels (https://kubernetes.io/docs/concepts/overview/working-with-objects/common-labels/)."""

def _label_value(s: str) -> str:
    # Label values allow [A-Za-z0-9_.-]; SemVer build metadata uses "+".
    return s.replace("+", "_")[:63]

def standard_labels(ctx: Ctx, component: str | None = None) -> dict[str, str]:
    """The full app.kubernetes.io/* label set for an object's metadata.

    app.kubernetes.io/managed-by is added by piri during normalization.
    """
    labels = {
        "app.kubernetes.io/name": ctx.package.name,
        "app.kubernetes.io/instance": ctx.release.name,
        "app.kubernetes.io/version": _label_value(ctx.package.app_version or ctx.package.version),
    }
    if component != None and component:
        labels["app.kubernetes.io/component"] = component
    return labels

def selector_labels(ctx: Ctx, component: str | None = None) -> dict[str, str]:
    """The stable subset of labels, safe for immutable selectors."""
    labels = {
        "app.kubernetes.io/name": ctx.package.name,
        "app.kubernetes.io/instance": ctx.release.name,
    }
    if component != None and component:
        labels["app.kubernetes.io/component"] = component
    return labels
