"""Names shared by several podinfo objects."""

load("@std//names", "fullname")

def service_account_name(ctx):
    """The ServiceAccount the pods run as, or None for the namespace default."""
    sa = ctx.values.serviceAccount
    if sa.enabled:
        return sa.name or fullname(ctx)
    return sa.name

def tls_secret_name(ctx):
    """The Secret holding the TLS key pair (also the Certificate's secretName)."""
    return ctx.values.tls.secretName or fullname(ctx, suffix = "tls")

def http_path(ctx, path):
    """path below the configured HTTP prefix, e.g. /healthz or /api/metrics."""
    return ctx.values.prefix.rstrip("/") + path
