load("@k8s//apps/v1", "Deployment")
load("@k8s//batch/v1", "Job")
load("@k8s//core/v1", "ConfigMap", "Secret")
load("@std//lifecycle", "phase")
load("@std//names", "fullname")
load("@std//secrets", "generated")

BUSYBOX = "registry.k8s.io/e2e-test-images/busybox:1.36.1-1"
PAUSE = "registry.k8s.io/pause:3.10"

def job(ctx, suffix, script):
    return Job(
        metadata = {"name": fullname(ctx, suffix)},
        spec = {
            "backoffLimit": 0,
            "template": {"spec": {
                "restartPolicy": "Never",
                "terminationGracePeriodSeconds": 1,
                "containers": [{
                    "name": "run",
                    "image": BUSYBOX,
                    "command": ["sh", "-c", script],
                    "resources": {"requests": {"cpu": "10m", "memory": "16Mi"}, "limits": {"memory": "32Mi"}},
                }],
            }},
        },
    )

def main(ctx):
    v = ctx.values
    name = fullname(ctx)
    labels = {"app": name, "sel": v.selector}
    spec = {
        "selector": {"matchLabels": labels},
        "template": {
            "metadata": {"labels": labels},
            "spec": {
                "terminationGracePeriodSeconds": 1,
                "containers": [{
                    "name": "pause",
                    "image": PAUSE,
                    "resources": {"requests": {"cpu": "10m", "memory": "16Mi"}, "limits": {"memory": "32Mi"}},
                }],
            },
        },
    }
    if not v.omitReplicas:
        spec["replicas"] = v.replicas
    objs = [
        ConfigMap(metadata = {"name": name}, data = {"message": v.message}),
        Secret(metadata = {"name": name + "-static"}, stringData = {"password": v.password}),
        generated(name + "-generated", keys = {"token": {"length": 24, "charset": "alnum"}}),
        Deployment(metadata = {"name": name}, spec = spec),
    ]
    if v.extra:
        md = {"name": name + "-extra"}
        if v.keepExtra:
            md["annotations"] = {"piri.dev/prune": "false"}
        objs.append(ConfigMap(metadata = md, data = {"extra": "yes"}))
    if v.migrate.enabled:
        script = "sleep %d; exit %d" % (v.migrate.sleep, 1 if v.migrate.fail else 0)
        objs.append(phase("migrate", [job(ctx, "migrate", script)], order = -10,
                          when = ["install", "upgrade"], wait = "complete", cleanup = "before_next"))
    if v.smoke.enabled:
        objs.append(phase("smoke", [job(ctx, "smoke", "exit %d" % (1 if v.smoke.fail else 0))], order = 10,
                          when = ["install", "upgrade"], wait = "complete", cleanup = "before_next",
                          on_failure = "continue", timeout = "60s"))
    if v.uninstallJob:
        objs.append(phase("goodbye", [job(ctx, "goodbye", "echo bye")], order = 20,
                          when = ["uninstall"], wait = "complete", cleanup = "always"))
    return objs

def notes(ctx):
    return "e2e-app %s is installed." % ctx.release.name
