"""Helpers for building and comparing resource requirements.

Values are dicts accepted wherever a ResourceRequirements is expected
(Container(resources = ...), s.k8s("core/v1", "ResourceRequirements")).
Quantities are compared and added exactly, with quantity.parse().
"""

load("@k8s//core/v1", "ResourceRequirementsDict")

def _get(r: Any, key: str) -> dict[str, Any]:
    if r == None:
        return {}
    v = r.get(key) if type(r) == "dict" else r[key] if key in r else None
    return dict(v) if v != None else {}

def requirements(cpu: str | int | float | Quantity | None = None, memory: str | int | float | Quantity | None = None, limit_cpu: str | int | float | Quantity | None = None, limit_memory: str | int | float | Quantity | None = None, ephemeral_storage: str | int | float | Quantity | None = None, limit_ephemeral_storage: str | int | float | Quantity | None = None) -> ResourceRequirementsDict:
    """A ResourceRequirements dict.

    The memory limit defaults to the memory request, so pods aren't killed
    for using the memory they asked for. There is no default CPU limit:
    CPU limits throttle, and most workloads are better off without one.
    """
    requests: dict[str, str] = {}
    limits: dict[str, str] = {}
    if cpu != None:
        requests["cpu"] = str(quantity.parse(cpu))
    if memory != None:
        requests["memory"] = str(quantity.parse(memory))
    if ephemeral_storage != None:
        requests["ephemeral-storage"] = str(quantity.parse(ephemeral_storage))
    if limit_cpu != None:
        limits["cpu"] = str(quantity.parse(limit_cpu))
    if limit_memory != None:
        limits["memory"] = str(quantity.parse(limit_memory))
    elif memory != None:
        limits["memory"] = requests["memory"]
    if limit_ephemeral_storage != None:
        limits["ephemeral-storage"] = str(quantity.parse(limit_ephemeral_storage))
    out: ResourceRequirementsDict = {}
    if requests:
        out["requests"] = requests
    if limits:
        out["limits"] = limits
    return out

def merge(base: Any, override: Any) -> ResourceRequirementsDict:
    """base with override's requests and limits replacing it key by key."""
    out: ResourceRequirementsDict = {}
    for key in ("requests", "limits"):
        m = _get(base, key)
        m.update(_get(override, key))
        if m:
            out[key] = m
    return out

def _combine(rs: Collection[Any], fn: Callable[[Quantity, Quantity], Quantity]) -> ResourceRequirementsDict:
    out: ResourceRequirementsDict = {}
    for key in ("requests", "limits"):
        acc: dict[str, Quantity] = {}
        for r in rs:
            for name, q in _get(r, key).items():
                v = quantity.parse(q)
                acc[name] = fn(acc[name], v) if name in acc else v
        if acc:
            out[key] = {k: str(v) for k, v in acc.items()}
    return out

def add(*rs: Any) -> ResourceRequirementsDict:
    """The sum of several requirements, e.g. for a pod's containers."""
    return _combine(rs, lambda a, b: a + b)

def max(*rs: Any) -> ResourceRequirementsDict:
    """The per-resource maximum of several requirements."""
    return _combine(rs, lambda a, b: a if a >= b else b)

def scale(r: Any, n: int | float) -> ResourceRequirementsDict:
    """Every request and limit multiplied by n (an int or float)."""
    out: ResourceRequirementsDict = {}
    for key in ("requests", "limits"):
        m = {k: str(quantity.parse(v) * n) for k, v in _get(r, key).items()}
        if m:
            out[key] = m
    return out

def fits(r: Any, budget: Any) -> bool:
    """Whether every request (and limit) of r is at most the same entry of budget.

    Resources that budget doesn't list are unconstrained.
    """
    for key in ("requests", "limits"):
        b = _get(budget, key)
        for name, q in _get(r, key).items():
            if name in b and quantity.parse(q) > quantity.parse(b[name]):
                return False
    return True

def problems(r: Any) -> list[str]:
    """Messages for requests that exceed their limit (the API server rejects these)."""
    out: list[str] = []
    limits = _get(r, "limits")
    for name, q in sorted(_get(r, "requests").items()):
        if name in limits and quantity.parse(q) > quantity.parse(limits[name]):
            out.append("%s request %s is above its limit %s" % (name, q, limits[name]))
    return out
