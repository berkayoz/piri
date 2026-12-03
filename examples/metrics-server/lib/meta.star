"""Names and labels, following the chart's _helpers.tpl."""

load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "truncate")

# The name of the metrics-server container. The addon-resizer patches it by
# this name.
CONTAINER_NAME = "metrics-server"

# The chart names RBAC objects "system:<fullname>" and so on. RBAC names are
# path segments, not DNS names, so ":" is allowed.
RBAC_NAME_SEPARATOR = ":"

def app_name(ctx: Ctx) -> str:
    """The app name: nameOverride or the package name."""
    return ctx.values.nameOverride or ctx.package.name

def fullname(ctx: Ctx) -> str:
    """fullnameOverride, else <release>-<name>.

    Just <release> if the release name contains the app name.
    """
    v = ctx.values
    if v.fullnameOverride:
        return v.fullnameOverride

    app = app_name(ctx)
    release = ctx.release.name
    return truncate(release if app in release else "%s-%s" % (release, app))

def service_account_name(ctx: Ctx) -> str:
    service_account = ctx.values.serviceAccount
    if service_account.create:
        return service_account.name or fullname(ctx)
    return service_account.name or "default"

def app_selector(ctx: Ctx) -> dict[str, str]:
    """Stable selector labels (app.kubernetes.io/name and instance)."""
    return selector_labels(ctx) | {"app.kubernetes.io/name": app_name(ctx)}

# Label and annotation maps have Any keys: an empty values map has the run-time
# type dict[Never, Never], whose key type matches only Any.
def object_labels(ctx: Ctx, extra: Mapping[Any, str] | None = None) -> dict[str, str]:
    """Object metadata labels: the standard set, commonLabels, then extra."""
    labels = (
        standard_labels(ctx) |
        {"app.kubernetes.io/name": app_name(ctx)} |
        ctx.values.commonLabels
    )
    if extra != None:
        labels = labels | extra
    return labels

# Label and annotation maps have Any keys: an empty values map has the run-time
# type dict[Never, Never], whose key type matches only Any.
def metadata(
        ctx: Ctx,
        obj_name: str,
        extra_labels: Mapping[Any, str] | None = None,
        annotations: Mapping[Any, str] | None = None,
        namespace: str | None = None) -> dict[str, Any]:
    """Object metadata: the name, object_labels(ctx, extra_labels), and annotations
    and namespace when they are set."""
    return {
        "name": obj_name,
        "namespace": namespace,
        "labels": object_labels(ctx, extra_labels),
        "annotations": annotations or None,
    }

def rbac_name(*parts: str) -> str:
    """An RBAC object name from parts.

    ("system", "metrics-server") is system:metrics-server.
    """
    return RBAC_NAME_SEPARATOR.join(parts)
