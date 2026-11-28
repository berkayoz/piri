"""The startupapicheck Job, which waits until the cert-manager API works.

The chart runs it as a Helm post-install hook. Here it is the
`startupapicheck` phase, which main.star orders after the main phase.
"""

load("@k8s//batch/v1", "Job")
load("@k8s//core/v1", "Container")
load(
    "//lib/common.star",
    "component_name",
    "container_env",
    "global_values",
    "image",
    "labels",
    "pod_spec",
    "service_account",
    "service_account_name",
)
load("//lib/rbac.star", "rbac_name", "role_and_binding", "rule")

COMPONENT = "startupapicheck"

def _job(ctx):
    s = ctx.values.startupapicheck
    g = global_values(ctx)
    c = Container(
        name = ctx.package.name + "-startupapicheck",
        image = image(ctx, s.image),
        imagePullPolicy = s.image.pullPolicy,
        args = ["check", "api", "--wait=" + s.timeout] + list(s.extraArgs),
        env = container_env(s),
    )
    if s.containerSecurityContext:
        c.securityContext = s.containerSecurityContext
    if s.resources:
        c.resources = s.resources
    if s.volumeMounts:
        c.volumeMounts = list(s.volumeMounts)

    pod = pod_spec(ctx, s, COMPONENT, [c])
    pod["restartPolicy"] = "OnFailure"
    if g.imagePullSecrets:
        pod["imagePullSecrets"] = list(g.imagePullSecrets)

    spec = {
        "backoffLimit": s.backoffLimit,
        "template": {
            "metadata": {
                "labels": labels(ctx, COMPONENT, s.podLabels),
                "annotations": dict(s.podAnnotations) or None,
            },
            "spec": pod,
        },
    }
    if s.ttlSecondsAfterFinished != None:
        spec["ttlSecondsAfterFinished"] = s.ttlSecondsAfterFinished
    return Job(
        metadata = {
            "name": component_name(ctx, COMPONENT),
            "labels": labels(ctx, COMPONENT),
            "annotations": dict(s.jobAnnotations) or None,
        },
        spec = spec,
    )

def startupapicheck(ctx):
    """The objects of the startupapicheck phase: ServiceAccount, RBAC and Job."""
    s = ctx.values.startupapicheck
    objs = [service_account(ctx, s, COMPONENT)]
    if global_values(ctx).rbac.create:
        objs.extend(role_and_binding(
            ctx,
            rbac_name(component_name(ctx, COMPONENT), "create-cert"),
            labels(ctx, COMPONENT),
            [rule(["cert-manager.io"], ["certificaterequests"], ["create"])],
            service_account_name(ctx, s, COMPONENT),
            annotations = dict(s.rbac.annotations) or None,
        ))
    objs.append(_job(ctx))
    return objs
