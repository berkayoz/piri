"""HorizontalPodAutoscaler and PodDisruptionBudget."""

load("@k8s//autoscaling/v2", "HorizontalPodAutoscaler")
load("@k8s//policy/v1", "PodDisruptionBudget")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")

def hpa(ctx, deployment):
    h = ctx.values.hpa
    metrics = []
    if h.cpu:
        metrics.append({"type": "Resource", "resource": {
            "name": "cpu",
            "target": {"type": "Utilization", "averageUtilization": h.cpu},
        }})
    if h.memory:
        metrics.append({"type": "Resource", "resource": {
            "name": "memory",
            "target": {"type": "AverageValue", "averageValue": h.memory},
        }})
    if h.requests:
        metrics.append({"type": "Pods", "pods": {
            "metric": {"name": "http_requests"},
            "target": {"type": "AverageValue", "averageValue": h.requests},
        }})
    spec = {
        "scaleTargetRef": {"apiVersion": deployment.apiVersion, "kind": deployment.kind, "name": deployment.metadata.name},
        "minReplicas": ctx.values.replicaCount,
        "maxReplicas": h.maxReplicas,
    }
    if metrics:
        spec["metrics"] = metrics
    return HorizontalPodAutoscaler(
        metadata = {"name": fullname(ctx), "labels": standard_labels(ctx)},
        spec = spec,
    )

def wants_pdb(ctx):
    pdb = ctx.values.podDisruptionBudget
    configured = pdb.minAvailable != None or pdb.maxUnavailable != None
    return configured and ctx.values.replicaCount > 1

def pdb(ctx):
    p = ctx.values.podDisruptionBudget
    spec = {"selector": {"matchLabels": selector_labels(ctx)}}
    if p.minAvailable != None:
        spec["minAvailable"] = p.minAvailable
    if p.maxUnavailable != None:
        spec["maxUnavailable"] = p.maxUnavailable
    return PodDisruptionBudget(
        metadata = {"name": fullname(ctx), "labels": standard_labels(ctx)},
        spec = spec,
    )
