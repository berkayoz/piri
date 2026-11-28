def transform(objs, ctx, args):
    for o in objs:
        if o.kind == "Deployment":
            o.spec.replicaz = 2
    return objs
