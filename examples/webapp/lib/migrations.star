"""The database migration Job, run in a lifecycle phase before the web pods change."""

load("@k8s//batch/v1", "Job")
load("@std//labels", "standard_labels")
load("@std//names", "fullname")
load("@std//security", "restricted_pod_security_context")
load("//lib/web.star", "RUN_AS_USER", "web_container")

COMPONENT = "migrate"

def migration_job(ctx: Ctx) -> Job:
    """A Job that runs migrations.command in the web container's image and
    environment."""
    v = ctx.values
    labels = standard_labels(ctx, component = COMPONENT)

    container = web_container(ctx)
    container.name = COMPONENT
    container.command = v.migrations.command

    # A one-off command: it serves nothing and doesn't read the web config.
    # merge, since a field's type doesn't include None: merging None unsets it.
    unset = {
        "ports": None,
        "readinessProbe": None,
        "livenessProbe": None,
        "volumeMounts": None,
    }
    container.merge(unset)

    pod_security_context = restricted_pod_security_context(run_as_user = RUN_AS_USER)

    return Job(
        metadata = {"name": fullname(ctx, suffix = COMPONENT), "labels": labels},
        spec = {
            "backoffLimit": 2,
            "template": {
                "metadata": {"labels": labels},
                "spec": {
                    "restartPolicy": "Never",
                    "securityContext": pod_security_context,
                    "containers": [container],
                },
            },
        },
    )
