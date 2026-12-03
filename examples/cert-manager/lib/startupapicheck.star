"""The startupapicheck Job, which waits until the cert-manager API works.

The chart runs it as a Helm post-install hook. Here it is the
`startupapicheck` phase, which main.star orders after the main phase.
"""

load("@k8s//batch/v1", "Job")
load("@k8s//core/v1", "Container")
load("//lib/component.star", "container_env", "pod_spec", "service_account")
load(
    "//lib/names.star",
    "component_name",
    "global_values",
    "image",
    "labels",
    "service_account_name",
)
load("//lib/rbac.star", "rbac_name", "role_and_binding", "rule")

COMPONENT = "startupapicheck"

def _container(ctx: Ctx) -> Container:
    comp = ctx.values.startupapicheck
    return Container(
        name = ctx.package.name + "-startupapicheck",
        image = image(ctx, comp.image),
        imagePullPolicy = comp.image.pullPolicy,
        args = ["check", "api", "--wait=" + comp.timeout] + list(comp.extraArgs),
        env = container_env(comp),
        resources = comp.resources or None,
        securityContext = comp.containerSecurityContext or None,
        volumeMounts = comp.volumeMounts or None,
    )

def _job(ctx: Ctx) -> Job:
    comp = ctx.values.startupapicheck
    pod = pod_spec(ctx, comp, COMPONENT, [_container(ctx)])
    pod["restartPolicy"] = "OnFailure"

    # As in the chart, the Job's pod gets the pull secrets even when it has
    # its own ServiceAccount.
    pod["imagePullSecrets"] = global_values(ctx).imagePullSecrets or None

    component_labels = labels(ctx, COMPONENT)
    return Job(
        metadata = {
            "name": component_name(ctx, COMPONENT),
            "labels": component_labels,
            "annotations": comp.jobAnnotations or None,
        },
        spec = {
            "backoffLimit": comp.backoffLimit,
            "ttlSecondsAfterFinished": comp.ttlSecondsAfterFinished,
            "template": {
                "metadata": {
                    "labels": component_labels | comp.podLabels,
                    "annotations": comp.podAnnotations or None,
                },
                "spec": pod,
            },
        },
    )

def _rbac(ctx: Ctx) -> list[Any]:
    comp = ctx.values.startupapicheck
    return role_and_binding(
        ctx,
        rbac_name(component_name(ctx, COMPONENT), "create-cert"),
        labels(ctx, COMPONENT),
        [rule(["cert-manager.io"], ["certificaterequests"], ["create"])],
        service_account_name(ctx, comp, COMPONENT),
        annotations = comp.rbac.annotations or None,
    )

def startupapicheck(ctx: Ctx) -> list[Any]:
    """The objects of the startupapicheck phase: ServiceAccount, RBAC and Job."""
    comp = ctx.values.startupapicheck
    objs: list[Any] = [service_account(ctx, comp, COMPONENT)]
    if global_values(ctx).rbac.create:
        objs.extend(_rbac(ctx))
    objs.append(_job(ctx))
    return objs
