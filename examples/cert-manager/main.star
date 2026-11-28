load("@std//lifecycle", "phase")
load("//lib/cainjector.star", "cainjector")
load("//lib/controller.star", "controller")
load("//lib/crds.star", "crds")
load("//lib/servicemonitor.star", "servicemonitor")
load("//lib/startupapicheck.star", "startupapicheck")
load("//lib/webhook.star", "webhook")

def main(ctx):
    v = ctx.values
    objs = crds(ctx)  # the crds phase
    objs.extend(controller(ctx))
    objs.extend(webhook(ctx))
    objs.extend(cainjector(ctx))
    objs.append(servicemonitor(ctx))

    if v.startupapicheck.enabled:
        # The chart's post-install hook: after the main phase is ready, check
        # that the API (and so the webhook) accepts cert-manager resources.
        # Deleted on success; kept on failure for its logs, and replaced on
        # the next run.
        objs.append(phase(
            "startupapicheck",
            startupapicheck(ctx),
            order = 10,
            when = ["install"],
            wait = "complete",
            cleanup = "on_success",
        ))
    return objs

def notes(ctx):
    lines = []
    if ctx.values.installCRDs:
        lines.append("WARNING: `installCRDs` is deprecated, use `crds.enabled` instead.\n")
    lines.append("""cert-manager %s has been deployed successfully!

In order to begin issuing certificates, you will need to set up a ClusterIssuer
or Issuer resource (for example, by creating a 'letsencrypt-staging' issuer).

More information on the different types of issuers and how to configure them
can be found in our documentation:

https://cert-manager.io/docs/configuration/

For information on how to configure cert-manager to automatically provision
Certificates for Ingress resources, take a look at the `ingress-shim`
documentation:

https://cert-manager.io/docs/usage/ingress/

For information on how to configure cert-manager to automatically provision
Certificates for Gateway API resources, take a look at the `gateway resource`
documentation:

https://cert-manager.io/docs/usage/gateway/""" % ctx.package.app_version)
    return "\n".join(lines)
