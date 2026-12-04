"""HorizontalPodAutoscaler and PodDisruptionBudget."""

load("@k8s//apps/v1", "Deployment")
load("@k8s//autoscaling/v2", "HorizontalPodAutoscaler")
load("@k8s//policy/v1", "PodDisruptionBudget")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")

def _metrics(hpa_values: Values["hpa"]) -> list[Any]:
    metrics: list[Any] = []
    if hpa_values.cpu:
        cpu = {
            "type": "Resource",
            "resource": {
                "name": "cpu",
                "target": {
                    "type": "Utilization",
                    "averageUtilization": hpa_values.cpu,
                },
            },
        }
        metrics.append(cpu)
    if hpa_values.memory:
        memory = {
            "type": "Resource",
            "resource": {
                "name": "memory",
                "target": {"type": "AverageValue", "averageValue": hpa_values.memory},
            },
        }
        metrics.append(memory)
    if hpa_values.requests:
        requests = {
            "type": "Pods",
            "pods": {
                "metric": {"name": "http_requests"},
                "target": {
                    "type": "AverageValue",
                    "averageValue": hpa_values.requests,
                },
            },
        }
        metrics.append(requests)
    return metrics

def hpa(ctx: Ctx, deploy: Deployment) -> HorizontalPodAutoscaler:
    """The HorizontalPodAutoscaler that scales the Deployment deploy."""
    v = ctx.values
    return HorizontalPodAutoscaler(
        metadata = {"name": fullname(ctx), "labels": standard_labels(ctx)},
        spec = {
            "scaleTargetRef": {
                "apiVersion": deploy.apiVersion,
                "kind": deploy.kind,
                "name": deploy.metadata.name,
            },
            "minReplicas": v.replicaCount,
            "maxReplicas": v.hpa.maxReplicas,
            "metrics": _metrics(v.hpa) or None,
        },
    )

def wants_pdb(ctx: Ctx) -> bool:
    """Whether a PodDisruptionBudget is rendered.

    It is when a budget is set and there is more than one pod.
    """
    v = ctx.values
    pod_disruption_budget = v.podDisruptionBudget
    configured = (
        pod_disruption_budget.minAvailable != None or
        pod_disruption_budget.maxUnavailable != None
    )
    return configured and v.replicaCount > 1

def pdb(ctx: Ctx) -> PodDisruptionBudget:
    pod_disruption_budget = ctx.values.podDisruptionBudget
    return PodDisruptionBudget(
        metadata = {"name": fullname(ctx), "labels": standard_labels(ctx)},
        spec = {
            "selector": {"matchLabels": selector_labels(ctx)},
            "minAvailable": pod_disruption_budget.minAvailable,
            "maxUnavailable": pod_disruption_budget.maxUnavailable,
        },
    )
