"""Helpers for working with lists of objects (typed or dicts)."""

def _meta(o):
    md = o.get("metadata")
    return md if md != None else {}

def find(objs, kind = None, name = None):
    """The first object matching kind and/or name, or None."""
    for o in objs:
        if kind != None and o.get("kind") != kind:
            continue
        if name != None and _meta(o).get("name") != name:
            continue
        return o
    return None

def filter(objs, kind = None, name = None):
    """All objects matching kind and/or name."""
    out = []
    for o in objs:
        if kind != None and o.get("kind") != kind:
            continue
        if name != None and _meta(o).get("name") != name:
            continue
        out.append(o)
    return out

def ref(o):
    """A readable reference: Kind/name or Kind/namespace/name."""
    md = _meta(o)
    ns = md.get("namespace")
    if ns:
        return "%s/%s/%s" % (o.get("kind"), ns, md.get("name"))
    return "%s/%s" % (o.get("kind"), md.get("name"))

def with_namespace(objs, namespace):
    """Sets metadata.namespace on every object (in place) and returns the list."""
    for o in objs:
        if o.get("metadata") == None:
            o["metadata"] = {}
        o["metadata"]["namespace"] = namespace
    return objs
