load("@std//names", "fullname")
load("//lib/redis.star", "redis")

def main(ctx):
    return redis(ctx)

def notes(ctx):
    address = "tcp://%s.%s:%d" % (
        fullname(ctx),
        ctx.release.namespace,
        ctx.values.service.port,
    )
    caveats = "no password; data is not persisted"
    return "Redis is available in the cluster at %s (%s)." % (address, caveats)
