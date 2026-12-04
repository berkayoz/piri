"""Names, labels and image references shared by every cert-manager component."""

load("@std//images", image_ref = "format")
load("@std//names", "fullname", "truncate")

# The component that carries the chart's own name (see component_name, app_name).
CONTROLLER = "controller"

# The values of a component: the controller's are at the top level.
type Component = Values | Values["webhook"] | Values["cainjector"] | Values["startupapicheck"]

# The values of a component that runs as a Deployment (not startupapicheck's Job).
type Deployed = Values | Values["webhook"] | Values["cainjector"]

# The values of a component's image.
type Image = (
    Values["image"] |
    Values["acmesolver.image"] |
    Values["webhook.image"] |
    Values["cainjector.image"] |
    Values["startupapicheck.image"]
)

def global_values(ctx: Ctx) -> Values["global"]:
    """ctx.values.global (`global` is a reserved word in Starlark)."""
    return getattr(ctx.values, "global")

def base_name(ctx: Ctx) -> str:
    """The chart's cert-manager.fullname: fullnameOverride or <release>-cert-manager."""
    return ctx.values.fullnameOverride or fullname(ctx)

def component_name(ctx: Ctx, component: str) -> str:
    """The full name of a component. The controller uses the base name."""
    base = base_name(ctx)
    if component == CONTROLLER:
        return base
    return truncate(base, 63 - len(component) - 1) + "-" + component

def app_name(ctx: Ctx, component: str) -> str:
    """The chart's `app` / `app.kubernetes.io/name` value.

    The chart name for the controller and the component name for the others,
    kept for selector compatibility with releases installed by the Helm chart.
    """
    return ctx.package.name if component == CONTROLLER else component

def selector_labels(ctx: Ctx, component: str) -> dict[str, str]:
    return {
        "app.kubernetes.io/name": app_name(ctx, component),
        "app.kubernetes.io/instance": ctx.release.name,
        "app.kubernetes.io/component": component,
    }

def labels(
        ctx: Ctx,
        component: str,
        extra: Mapping[str, str] | None = None) -> dict[str, str]:
    """Labels of every object of a component.

    The chart's set, minus helm.sh/chart; piri adds app.kubernetes.io/managed-by.
    """
    app = {"app": app_name(ctx, component)}
    version = {"app.kubernetes.io/version": ctx.package.app_version}
    common_labels = global_values(ctx).commonLabels
    selector = selector_labels(ctx, component)
    return app | selector | version | common_labels | (extra or {})

def image(ctx: Ctx, img: Image) -> str:
    """The chart's cert-manager.image helper."""
    v = ctx.values
    if img.repository:
        repo = img.repository
    else:
        parts = [v.imageRegistry, v.imageNamespace, img.name]
        repo = "/".join([part for part in parts if part])
    if img.tag and img.digest:
        return "%s:%s@%s" % (repo, img.tag, img.digest)
    return image_ref(
        repo,
        tag = img.tag or ctx.package.app_version,
        digest = img.digest,
    )

def service_account_name(ctx: Ctx, comp: Component, component: str) -> str:
    service_account = comp.serviceAccount
    if service_account.name:
        return service_account.name
    return component_name(ctx, component) if service_account.create else "default"
