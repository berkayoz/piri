"""Helpers for working with lists of objects (typed or dicts).

get, copy, merge and to_dict work like the object methods of the same name,
and also when a CRD field with that name shadows the method (fields win).
"""

def get(o: Mapping[str, Any], key: str, default: Any = None) -> Any:
    """o[key], or default when the field is unset or None."""
    return __objects.get(o, key, default)

def copy(o: Any) -> Any:
    """A deep, unfrozen copy of a typed object, list or dict."""
    return __objects.copy(o)

def merge(o: Mapping[str, Any], patch: Mapping[str, Any]) -> None:
    """Recursively merges dict patch into typed object o, with the usual checks."""
    __objects.merge(o, patch)

def to_dict(o: Any) -> dict[str, Any]:
    """A deep, unfrozen copy of o as plain dicts and lists."""
    return __objects.to_dict(o)

def _meta(o: Mapping[str, Any]) -> Any:
    return __objects.get(o, "metadata", {})

def _kind(o: Mapping[str, Any]) -> Any:
    return __objects.get(o, "kind")

def find(objs: Collection[Any], kind: str | None = None, name: str | None = None) -> Any:
    """The first object matching kind and/or name, or None."""
    for o in objs:
        if kind != None and _kind(o) != kind:
            continue
        if name != None and __objects.get(_meta(o), "name") != name:
            continue
        return o
    return None

def filter(objs: Collection[Any], kind: str | None = None, name: str | None = None) -> list[Any]:
    """All objects matching kind and/or name."""
    out: list[Any] = []
    for o in objs:
        if kind != None and _kind(o) != kind:
            continue
        if name != None and __objects.get(_meta(o), "name") != name:
            continue
        out.append(o)
    return out

def ref(o: Mapping[str, Any]) -> str:
    """A readable reference: Kind/name or Kind/namespace/name."""
    md = _meta(o)
    ns = __objects.get(md, "namespace")
    if ns:
        return "%s/%s/%s" % (_kind(o), ns, __objects.get(md, "name"))
    return "%s/%s" % (_kind(o), __objects.get(md, "name"))

def with_namespace(objs: Collection[Any], namespace: str) -> Any:
    """Sets metadata.namespace on every object (in place) and returns the list."""
    for o in objs:
        if __objects.get(o, "metadata") == None:
            o["metadata"] = {}
        o["metadata"]["namespace"] = namespace
    return objs
