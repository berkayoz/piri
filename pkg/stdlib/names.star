"""Release-aware resource names."""

_MAX = 63

def dns_label(s: str) -> str:
    """Lowercases s and replaces characters not allowed in a DNS-1123 label."""
    out: list[str] = []
    for c in s.lower().elems():
        if c.isalnum() or c == "-":
            out.append(c)
        else:
            out.append("-")
    return "".join(out).strip("-")

def truncate(s: str, max_len: int = _MAX) -> str:
    """Truncates s to max_len, appending a short hash when it had to cut."""
    if len(s) <= max_len:
        return s
    h = hash.fnv32(s)
    return s[:max_len - len(h) - 1].rstrip("-") + "-" + h

def fullname(ctx: Ctx, suffix: str | None = None) -> str:
    """<release>-<package>, or just <release> if it already contains the package name.

    The result (including suffix) is at most 63 characters.
    """
    rel = ctx.release.name
    pkg = ctx.package.name
    base = rel if pkg in rel else "%s-%s" % (rel, pkg)
    if suffix != None and suffix:
        return truncate(base, _MAX - len(suffix) - 1) + "-" + suffix
    return truncate(base)
