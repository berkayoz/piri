load("@std//names", "fullname")
load("//lib/redis.star", "redis")

def main(ctx):
    return redis(ctx)

def notes(ctx):
    return "Redis is available in the cluster at tcp://%s.%s:%d (no password; data is not persisted)." % (
        fullname(ctx),
        ctx.release.namespace,
        ctx.values.service.port,
    )
