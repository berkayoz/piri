"""cert-manager Certificate for the TLS port (types from crds/, not installed)."""

load("@crd//cert-manager.io/v1", "Certificate")
load("@std//labels", "standard_labels")
load("@std//names", "fullname")
load("//lib/names.star", "tls_secret_name")

API = "cert-manager.io/v1/Certificate"

def certificate(ctx):
    c = ctx.values.certificate
    issuer = {"kind": c.issuerRef.kind, "name": c.issuerRef.name}
    if c.issuerRef.group:
        issuer["group"] = c.issuerRef.group
    return Certificate(
        metadata = {"name": fullname(ctx), "labels": standard_labels(ctx)},
        spec = {
            "dnsNames": list(c.dnsNames),
            "secretName": tls_secret_name(ctx),
            "issuerRef": issuer,
        },
    )
