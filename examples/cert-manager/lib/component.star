"""Objects and pod-spec helpers that every cert-manager component shares.

ServiceAccount, config ConfigMap, Deployment, PodDisruptionBudget and
NetworkPolicies. A component's optional parts are decided here from the
component's own values; whether the component is rendered is decided in main.
"""

load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "ConfigMap", "PodSpecDict", "ServiceAccount")
load("@k8s//meta/v1", "LabelSelectorDict")
load("@k8s//networking.k8s.io/v1", "NetworkPolicy")
load("@k8s//policy/v1", "PodDisruptionBudget")
load("@monitoring", MONITORING_API = "API")
load(
    "//lib/names.star",
    "Component",
    "Deployed",
    "component_name",
    "global_values",
    "labels",
    "selector_labels",
    "service_account_name",
)

CONFIG_DIR = "/var/cert-manager/config"

# Every component serves Prometheus metrics on this port.
METRICS_PORT = 9402
METRICS_PORT_NAME = "http-metrics"
METRICS_PATH = "/metrics"

def service_account(ctx: Ctx, comp: Component, component: str) -> ServiceAccount | None:
    """The component's ServiceAccount, or None when serviceAccount.create is false."""
    service_account_values = comp.serviceAccount
    if not service_account_values.create:
        return None
    return ServiceAccount(
        metadata = {
            "name": service_account_name(ctx, comp, component),
            "labels": labels(ctx, component, service_account_values.labels),
            "annotations": service_account_values.annotations or None,
        },
        automountServiceAccountToken = (
            service_account_values.automountServiceAccountToken
        ),
        imagePullSecrets = global_values(ctx).imagePullSecrets or None,
    )

def service_monitor_enabled(ctx: Ctx) -> bool:
    """Whether a ServiceMonitor is rendered: the flag is set and the API is served."""
    prometheus = ctx.values.prometheus
    enabled = prometheus.enabled and prometheus.servicemonitor.enabled
    return enabled and ctx.kube.has(MONITORING_API)

def config_map(
        ctx: Ctx,
        comp: Deployed,
        component: str,
        api_version: str,
        kind: str) -> ConfigMap | None:
    """The --config file of a component, or None when comp.config is empty."""
    if not comp.config:
        return None
    config = {"apiVersion": api_version, "kind": kind} | comp.config
    return ConfigMap(
        metadata = {
            "name": component_name(ctx, component),
            "labels": labels(ctx, component),
        },
        data = {"config.yaml": yaml.encode(config)},
    )

def pod_spec(
        ctx: Ctx,
        comp: Component,
        component: str,
        containers: list[Any],
        volumes: list[Any] | None = None) -> PodSpecDict:
    """Pod-level fields every component shares."""
    global_ = global_values(ctx)
    spread = comp.get("topologySpreadConstraints")

    # sprig's merge keeps the first dict's keys: the global selector wins.
    node_selector = comp.nodeSelector | global_.nodeSelector

    # Without a ServiceAccount of their own, the pods carry the pull secrets.
    pull_secrets = (
        None if comp.serviceAccount.create else global_.imagePullSecrets or None
    )

    return {
        "serviceAccountName": service_account_name(ctx, comp, component),
        "automountServiceAccountToken": comp.automountServiceAccountToken,
        "imagePullSecrets": pull_secrets,
        "enableServiceLinks": comp.enableServiceLinks,
        "hostUsers": global_.hostUsers,
        "securityContext": comp.securityContext or None,
        "containers": containers,
        "nodeSelector": node_selector or None,
        "affinity": comp.affinity or None,
        "tolerations": comp.tolerations or None,
        "topologySpreadConstraints": spread or None,
        "runtimeClassName": comp.runtimeClassName or global_.runtimeClassName or None,
        "priorityClassName": global_.priorityClassName or None,
        "volumes": ((volumes or []) + list(comp.volumes)) or None,
    }

def config_volume(ctx: Ctx, comp: Deployed, component: str) -> tuple[list[Any], list[Any]]:
    """The config volume and mount when comp.config is set: ([volume], [mount])."""
    if not comp.config:
        return [], []
    return (
        [{"name": "config", "configMap": {"name": component_name(ctx, component)}}],
        [{"name": "config", "mountPath": CONFIG_DIR}],
    )

def container_env(comp: Component, extra: list[Any] | None = None) -> list[Any]:
    pod_namespace = {
        "name": "POD_NAMESPACE",
        "valueFrom": {"fieldRef": {"fieldPath": "metadata.namespace"}},
    }
    return [pod_namespace] + list(comp.extraEnv) + (extra or [])

def leader_election_args(ctx: Ctx) -> list[str]:
    leader_election = global_values(ctx).leaderElection
    args = ["--leader-election-namespace=" + leader_election.namespace]
    optional = [
        ("--leader-election-lease-duration=", leader_election.leaseDuration),
        ("--leader-election-renew-deadline=", leader_election.renewDeadline),
        ("--leader-election-retry-period=", leader_election.retryPeriod),
    ]
    args.extend([flag + value for flag, value in optional if value])
    return args

def deployment(ctx: Ctx, comp: Deployed, component: str, pod: PodSpecDict) -> Deployment:
    """A component Deployment around a pod spec."""
    component_labels = labels(ctx, component)

    scrape: dict[str, str] = {}
    if ctx.values.prometheus.enabled and not service_monitor_enabled(ctx):
        scrape = {
            "prometheus.io/path": METRICS_PATH,
            "prometheus.io/scrape": "true",
            "prometheus.io/port": str(METRICS_PORT),
        }
    annotations = comp.podAnnotations | scrape

    return Deployment(
        metadata = {
            "name": component_name(ctx, component),
            "labels": component_labels,
            "annotations": comp.deploymentAnnotations or None,
        },
        spec = {
            "replicas": comp.replicaCount,
            "revisionHistoryLimit": global_values(ctx).revisionHistoryLimit,
            "strategy": comp.strategy or None,
            "selector": {"matchLabels": selector_labels(ctx, component)},
            "template": {
                "metadata": {
                    "labels": component_labels | comp.podLabels,
                    "annotations": annotations or None,
                },
                "spec": pod,
            },
        },
    )

def pod_disruption_budget(
        ctx: Ctx,
        comp: Deployed,
        component: str) -> PodDisruptionBudget | None:
    """The component's PodDisruptionBudget, or None when it is disabled."""
    pod_disruption_budget_values = comp.podDisruptionBudget
    if not pod_disruption_budget_values.enabled:
        return None

    min_available = pod_disruption_budget_values.minAvailable
    max_unavailable = pod_disruption_budget_values.maxUnavailable
    if min_available == None and max_unavailable == None:
        # As in the chart: with neither set, one pod must stay available.
        min_available = 1
    eviction_policy = pod_disruption_budget_values.unhealthyPodEvictionPolicy

    return PodDisruptionBudget(
        metadata = {
            "name": component_name(ctx, component),
            "labels": labels(ctx, component),
        },
        spec = {
            "selector": {"matchLabels": selector_labels(ctx, component)},
            "minAvailable": min_available,
            "maxUnavailable": max_unavailable,
            "unhealthyPodEvictionPolicy": eviction_policy,
        },
    )

def network_policies(ctx: Ctx, comp: Deployed, component: str) -> list[NetworkPolicy]:
    """The component's allow-ingress and allow-egress NetworkPolicies, when enabled."""
    network_policy = comp.networkPolicy
    if not network_policy.enabled:
        return []
    name = component_name(ctx, component)
    selector: LabelSelectorDict = {"matchLabels": selector_labels(ctx, component)}
    return [
        NetworkPolicy(
            metadata = {"name": name + "-allow-ingress"},
            spec = {
                "podSelector": selector,
                "policyTypes": ["Ingress"],
                "ingress": list(network_policy.ingress),
            },
        ),
        NetworkPolicy(
            metadata = {"name": name + "-allow-egress"},
            spec = {
                "podSelector": selector,
                "policyTypes": ["Egress"],
                "egress": list(network_policy.egress),
            },
        ),
    ]
