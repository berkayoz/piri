load("@k8s//batch/v1", "Job")
load("@std//labels", "standard_labels")
load("@std//names", "fullname")
load("@std//security", "restricted_container_security_context", "restricted_pod_security_context")
load("//lib/web.star", "web_container")

def migration_job(ctx):
    v = ctx.values
    c = web_container(ctx)
    c.name = "migrate"
    c.command = v.migrations.command
    c.ports = None
    c.readinessProbe = None
    c.livenessProbe = None
    c.volumeMounts = None
    return Job(
        metadata = {"name": fullname(ctx, suffix = "migrate"), "labels": standard_labels(ctx, component = "migrate")},
        spec = {
            "backoffLimit": 2,
            "template": {
                "metadata": {"labels": standard_labels(ctx, component = "migrate")},
                "spec": {
                    "restartPolicy": "Never",
                    "securityContext": restricted_pod_security_context(run_as_user = 10001),
                    "containers": [c],
                },
            },
        },
    )
