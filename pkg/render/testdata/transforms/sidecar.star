load("@k8s//core/v1", "ConfigMap", "Container")
load("//lib/names.star", "shipper")

def transform(objs, ctx, args):
    out = []
    for o in objs:
        if o.kind == "Deployment":
            o.spec.template.spec.containers.append(Container(name = shipper(), image = args.image))
        out.append(o)
    out.append(ConfigMap(
        metadata = {"name": ctx.release.name + "-shipper"},
        data = {"replicas": str(ctx.values.replicas), "kube": ctx.kube.version.string},
    ))
    return out
