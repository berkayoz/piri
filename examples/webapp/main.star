load("@std//lifecycle", "phase")
load("@std//names", "fullname")
load("//lib/ingress.star", "ingress")
load("//lib/migrations.star", "migration_job")
load("//lib/redis.star", "redis")
load("//lib/web.star", "web")

def main(ctx):
    v = ctx.values
    objs = web(ctx)

    if v.ingress.enabled:
        objs.append(ingress(ctx, fullname(ctx), "http"))

    if v.redis.enabled:
        objs.extend(redis(ctx))

    if v.migrations.enabled:
        objs.append(phase(
            "migrate",
            [migration_job(ctx)],
            order = -10,
            when = ["install", "upgrade"],
            wait = "complete",
            cleanup = "before_next",
        ))

    return objs

def notes(ctx):
    v = ctx.values
    if v.ingress.enabled:
        scheme = "https" if v.ingress.tls else "http"
        return "webapp is available at %s://%s" % (scheme, v.ingress.host)
    return "Run: kubectl -n %s port-forward svc/%s 8080:80" % (ctx.release.namespace, fullname(ctx))
