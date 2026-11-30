load("@std//lifecycle", "phase")
load("@std//names", "fullname")
load("@std//objects", "find")
load("//lib/ingress.star", "ingress")
load("//lib/migrations.star", "migration_job")
load("//lib/redis.star", "redis")
load("//lib/web.star", "SERVICE_PORT", "web")

def main(ctx):
    v = ctx.values
    objs = web(ctx)

    if v.ingress.enabled:
        objs.append(ingress(ctx, find(objs, kind = "Service")))

    if v.redis.enabled:
        objs.extend(redis(ctx))

    if v.migrations.enabled:
        migrate = phase(
            "migrate",
            [migration_job(ctx)],
            order = -10,
            when = ["install", "upgrade"],
            wait = "complete",
            cleanup = "before_next",
        )
        objs.append(migrate)

    return objs

def notes(ctx):
    v = ctx.values
    if v.ingress.enabled:
        scheme = "https" if v.ingress.tls else "http"
        return "webapp is available at %s://%s" % (scheme, v.ingress.host)

    command = "kubectl -n %s port-forward svc/%s 8080:%d" % (
        ctx.release.namespace,
        fullname(ctx),
        SERVICE_PORT,
    )
    return "Run: " + command
