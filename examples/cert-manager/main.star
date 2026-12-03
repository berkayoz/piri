load("@monitoring", "missing_api_warning", MONITORING_API = "API")
load("@std//lifecycle", "phase")
load("//lib/cainjector.star", "cainjector")
load("//lib/controller.star", "controller")
load("//lib/crds.star", "crds")
load("//lib/servicemonitor.star", "servicemonitor")
load("//lib/startupapicheck.star", "startupapicheck")
load("//lib/webhook.star", "webhook")

_NOTES_FILE = "files/NOTES.txt"

_INSTALL_CRDS_WARNING = (
    "WARNING: `installCRDs` is deprecated, use `crds.enabled` instead."
)

def main(ctx: Ctx) -> list[Any]:
    v = ctx.values
    prometheus = v.prometheus
    objs: list[Any] = []

    if v.crds.enabled or v.installCRDs:
        # CRDs outside a phase go to the built-in crds phase.
        objs.extend(crds(ctx))

    objs.extend(controller(ctx))
    objs.extend(webhook(ctx))
    if v.cainjector.enabled:
        objs.extend(cainjector(ctx))

    if prometheus.enabled and prometheus.servicemonitor.enabled:
        # The chart fails to install without the API; piri warns instead.
        if ctx.kube.has(MONITORING_API):
            objs.append(servicemonitor(ctx))
        else:
            warn(missing_api_warning("prometheus.servicemonitor.enabled"))

    if v.startupapicheck.enabled:
        # The chart's post-install hook: after the main phase is ready, check
        # that the API (and so the webhook) accepts cert-manager resources.
        # Deleted on success; kept on failure for its logs, and replaced on
        # the next run.
        check = phase(
            "startupapicheck",
            startupapicheck(ctx),
            order = 10,
            when = ["install"],
            wait = "complete",
            cleanup = "on_success",
        )
        objs.append(check)

    return objs

def notes(ctx: Ctx) -> str:
    text = ctx.files.read(_NOTES_FILE).removesuffix("\n") % ctx.package.app_version
    if ctx.values.installCRDs:
        text = _INSTALL_CRDS_WARNING + "\n\n" + text
    return text
