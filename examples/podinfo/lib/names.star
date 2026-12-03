"""Names shared by several podinfo objects.

Port names, Secrets, the ServiceAccount and HTTP paths.
"""

load("@std//names", "fullname")

# Port names, shared by the container ports, the Service ports and the ServiceMonitor.
HTTP_PORT_NAME = "http"
HTTPS_PORT_NAME = "https"
GRPC_PORT_NAME = "grpc"
METRICS_PORT_NAME = "http-metrics"

def service_account_name(ctx: Ctx) -> str | None:
    """The ServiceAccount the pods run as, or None for the namespace default."""
    service_account = ctx.values.serviceAccount
    if service_account.enabled:
        return service_account.name or fullname(ctx)
    return service_account.name

def tls_secret_name(ctx: Ctx) -> str:
    """The Secret holding the TLS key pair (also the Certificate's secretName)."""
    secret_name = ctx.values.tls.secretName
    if secret_name != None and secret_name:
        return secret_name
    return fullname(ctx, suffix = "tls")

def http_path(ctx: Ctx, path: str) -> str:
    """path below the configured HTTP prefix, e.g. /healthz or /api/metrics."""
    return ctx.values.prefix.rstrip("/") + path
