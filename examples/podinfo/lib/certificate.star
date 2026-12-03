"""cert-manager Certificate for the TLS port (types from crds/, not installed)."""

load("@crd//cert-manager.io/v1", "Certificate")
load("@std//labels", "standard_labels")
load("@std//names", "fullname")
load("//lib/names.star", "tls_secret_name")

API = "cert-manager.io/v1/Certificate"

# The warning when certificate.create is set but the cluster doesn't serve API.
MISSING_CERTIFICATE_API = (
    "certificate.create is set, but the cluster doesn't serve {api}; " +
    "no Certificate is rendered (pass --api-versions {api})"
).format(api = API)

def certificate(ctx: Ctx) -> Certificate:
    certificate_values = ctx.values.certificate
    return Certificate(
        metadata = {"name": fullname(ctx), "labels": standard_labels(ctx)},
        spec = {
            "dnsNames": list(certificate_values.dnsNames),
            "secretName": tls_secret_name(ctx),
            "issuerRef": {
                "kind": certificate_values.issuerRef.kind,
                "name": certificate_values.issuerRef.name,
                "group": certificate_values.issuerRef.group,
            },
        },
    )
