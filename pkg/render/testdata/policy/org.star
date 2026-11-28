load("//helpers.star", "labels_of")

def check(obj, ctx):
    out = []
    if obj.kind == "Service" and "team" not in labels_of(obj):
        out.append(violation("ORG001", "error", "Services need a team label"))
    if obj.kind == "Deployment" and ctx.values.replicas < 3:
        out.append(violation("ORG002", "warn", "fewer than 3 replicas in %s" % ctx.release.namespace))
    return out
