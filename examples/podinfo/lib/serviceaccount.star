"""The ServiceAccount podinfo (and Redis) run as."""

load("@k8s//core/v1", "ServiceAccount")
load("@std//labels", "standard_labels")
load("//lib/names.star", "service_account_name")

def service_account(ctx: Ctx) -> ServiceAccount:
    service_account_values = ctx.values.serviceAccount
    return ServiceAccount(
        metadata = {"name": service_account_name(ctx), "labels": standard_labels(ctx)},
        imagePullSecrets = service_account_values.imagePullSecrets or None,
    )
