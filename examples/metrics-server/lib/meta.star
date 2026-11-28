"""Names and labels, following the chart's _helpers.tpl."""

load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "truncate")

def name(ctx):
    """The app name: nameOverride or the package name."""
    return ctx.values.nameOverride or ctx.package.name

def fullname(ctx):
    """fullnameOverride, else <release>-<name> (just <release> if it contains the name)."""
    v = ctx.values
    if v.fullnameOverride:
        return v.fullnameOverride
    n = name(ctx)
    rel = ctx.release.name
    return truncate(rel if n in rel else "%s-%s" % (rel, n))

def service_account_name(ctx):
    sa = ctx.values.serviceAccount
    if sa.create:
        return sa.name or fullname(ctx)
    return sa.name or "default"

def selector(ctx):
    """Stable selector labels (app.kubernetes.io/name and instance)."""
    labels = selector_labels(ctx)
    labels["app.kubernetes.io/name"] = name(ctx)
    return labels

def labels(ctx, extra = None):
    """Object metadata labels: the standard set, commonLabels, then extra."""
    out = standard_labels(ctx)
    out["app.kubernetes.io/name"] = name(ctx)
    out.update(ctx.values.commonLabels)
    if extra:
        out.update(extra)
    return out

def metadata(ctx, obj_name, extra_labels = None, annotations = None, namespace = None):
    md = {"name": obj_name, "labels": labels(ctx, extra_labels)}
    if annotations:
        md["annotations"] = dict(annotations)
    if namespace:
        md["namespace"] = namespace
    return md

# The chart names RBAC objects "system:<fullname>" and so on. RBAC names are
# path segments, not DNS names, so ":" is allowed.
RBAC_NAME_SEPARATOR = ":"

def rbac_name(*parts):
    """An RBAC object name from parts, e.g. ("system", "metrics-server") -> system:metrics-server."""
    return RBAC_NAME_SEPARATOR.join(parts)
