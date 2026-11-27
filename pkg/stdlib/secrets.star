"""Secrets whose data is generated once, in the cluster, by the applier.

See docs/07-releases-and-apply.md#generated-secrets. The rendered Secret has no
data, so rendering stays deterministic.
"""

load("@k8s//core/v1", "Secret")

_CHARSETS = ["alnum", "hex", "base64url", "printable"]

def generated(name, keys, keep = False, labels = None):
    """A Secret with keys generated at apply time.

    keys maps each key to {"length": int, "charset": "alnum"|"hex"|"base64url"|"printable"}.
    keep = True keeps the Secret on uninstall and when it stops being rendered.
    """
    spec = {}
    for key in sorted(keys):
        opts = keys[key]
        length = opts.get("length", 32)
        charset = opts.get("charset", "alnum")
        if type(length) != "int" or length < 8 or length > 1024:
            fail("secrets.generated(%r): %s.length must be an int between 8 and 1024" % (name, key))
        if charset not in _CHARSETS:
            fail("secrets.generated(%r): %s.charset must be one of %s" % (name, key, ", ".join(_CHARSETS)))
        for k in opts:
            if k not in ("length", "charset"):
                fail("secrets.generated(%r): %s has unknown option %r" % (name, key, k))
        spec[key] = {"length": length, "charset": charset}
    annotations = {"piri.dev/generate": json.encode(spec)}
    if keep:
        annotations["piri.dev/prune"] = "false"
    metadata = {"name": name, "annotations": annotations}
    if labels:
        metadata["labels"] = labels
    return Secret(metadata = metadata, type = "Opaque")
