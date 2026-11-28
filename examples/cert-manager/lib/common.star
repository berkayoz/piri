"""Names, labels and pod-spec helpers shared by every cert-manager component."""

load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "ConfigMap", "ServiceAccount")
load("@k8s//networking.k8s.io/v1", "NetworkPolicy")
load("@k8s//policy/v1", "PodDisruptionBudget")
load("@monitoring", MONITORING_API = "API")
load("@std//images", image_ref = "format")
load("@std//names", "fullname", "truncate")

CONFIG_DIR = "/var/cert-manager/config"

def global_values(ctx):
    """ctx.values.global (`global` is a reserved word in Starlark)."""
    return getattr(ctx.values, "global")

def base_name(ctx):
    """The chart's cert-manager.fullname: <release>-cert-manager, or fullnameOverride."""
    return ctx.values.fullnameOverride or fullname(ctx)

def component_name(ctx, component):
    """The full name of a component. The controller uses the base name."""
    base = base_name(ctx)
    if component == "controller":
        return base
    return truncate(base, 63 - len(component) - 1) + "-" + component

def app_name(ctx, component):
    """The chart's `app` / `app.kubernetes.io/name` value: the chart name for
    the controller and the component name for the others (kept for selector
    compatibility with releases installed by the Helm chart)."""
    return ctx.package.name if component == "controller" else component

def selector_labels(ctx, component):
    return {
        "app.kubernetes.io/name": app_name(ctx, component),
        "app.kubernetes.io/instance": ctx.release.name,
        "app.kubernetes.io/component": component,
    }

def labels(ctx, component, extra = None):
    """Labels of every object of a component (the chart's set, minus helm.sh/chart;
    piri adds app.kubernetes.io/managed-by)."""
    out = {"app": app_name(ctx, component)}
    out.update(selector_labels(ctx, component))
    out["app.kubernetes.io/version"] = ctx.package.app_version
    out.update(global_values(ctx).commonLabels)
    if extra:
        out.update(extra)
    return out

def image(ctx, img):
    """The chart's cert-manager.image helper."""
    v = ctx.values
    if img.repository:
        repo = img.repository
    else:
        repo = "/".join([p for p in [v.imageRegistry, v.imageNamespace, img.name] if p])
    if img.tag and img.digest:
        return "%s:%s@%s" % (repo, img.tag, img.digest)
    return image_ref(repo, tag = img.tag or ctx.package.app_version, digest = img.digest)

def service_account_name(ctx, comp, component):
    sa = comp.serviceAccount
    if sa.name:
        return sa.name
    return component_name(ctx, component) if sa.create else "default"

def service_account(ctx, comp, component):
    """The component's ServiceAccount, or None when serviceAccount.create is false."""
    sa = comp.serviceAccount
    if not sa.create:
        return None
    pull_secrets = global_values(ctx).imagePullSecrets
    return ServiceAccount(
        metadata = {
            "name": service_account_name(ctx, comp, component),
            "labels": labels(ctx, component, sa.labels),
            "annotations": dict(sa.annotations) or None,
        },
        automountServiceAccountToken = sa.automountServiceAccountToken,
        imagePullSecrets = list(pull_secrets) or None,
    )

def service_monitor_enabled(ctx):
    """Whether a ServiceMonitor is rendered (the flag is set and the cluster serves the API)."""
    p = ctx.values.prometheus
    return p.enabled and p.servicemonitor.enabled and ctx.kube.has(MONITORING_API)

def config_map(ctx, comp, component, api_version, kind):
    """The --config file of a component, or None when comp.config is empty."""
    if not comp.config:
        return None
    config = {"apiVersion": api_version, "kind": kind}
    config.update(comp.config)
    return ConfigMap(
        metadata = {"name": component_name(ctx, component), "labels": labels(ctx, component)},
        data = {"config.yaml": yaml.encode(config)},
    )

def _node_selector(ctx, comp):
    # sprig's merge keeps the first dict's keys: the global selector wins.
    out = dict(comp.nodeSelector)
    out.update(global_values(ctx).nodeSelector)
    return out

def pod_spec(ctx, comp, component, containers, volumes = []):
    """Pod-level fields every component shares."""
    g = global_values(ctx)
    spec = {
        "serviceAccountName": service_account_name(ctx, comp, component),
        "enableServiceLinks": comp.enableServiceLinks,
        "securityContext": comp.securityContext or None,
        "containers": containers,
        "nodeSelector": _node_selector(ctx, comp) or None,
        "affinity": comp.affinity or None,
        "tolerations": list(comp.tolerations) or None,
        "runtimeClassName": comp.runtimeClassName or g.runtimeClassName or None,
        "priorityClassName": g.priorityClassName or None,
        "volumes": (volumes + list(comp.volumes)) or None,
    }
    if not comp.serviceAccount.create and g.imagePullSecrets:
        spec["imagePullSecrets"] = list(g.imagePullSecrets)
    if comp.automountServiceAccountToken != None:
        spec["automountServiceAccountToken"] = comp.automountServiceAccountToken
    if g.hostUsers != None:
        spec["hostUsers"] = g.hostUsers
    if comp.get("topologySpreadConstraints"):
        spec["topologySpreadConstraints"] = list(comp.topologySpreadConstraints)
    return {k: val for k, val in spec.items() if val != None}

def config_volume(ctx, comp, component):
    """The config volume and mount when comp.config is set: ([volume], [mount])."""
    if not comp.config:
        return [], []
    return (
        [{"name": "config", "configMap": {"name": component_name(ctx, component)}}],
        [{"name": "config", "mountPath": CONFIG_DIR}],
    )

def container_env(comp, extra = []):
    return [{
        "name": "POD_NAMESPACE",
        "valueFrom": {"fieldRef": {"fieldPath": "metadata.namespace"}},
    }] + list(comp.extraEnv) + extra

def leader_election_args(ctx):
    le = global_values(ctx).leaderElection
    args = ["--leader-election-namespace=" + le.namespace]
    if le.leaseDuration:
        args.append("--leader-election-lease-duration=" + le.leaseDuration)
    if le.renewDeadline:
        args.append("--leader-election-renew-deadline=" + le.renewDeadline)
    if le.retryPeriod:
        args.append("--leader-election-retry-period=" + le.retryPeriod)
    return args

def deployment(ctx, comp, component, pod):
    """A component Deployment around a pod spec."""
    g = global_values(ctx)
    annotations = dict(comp.podAnnotations)
    if ctx.values.prometheus.enabled and not service_monitor_enabled(ctx):
        annotations.update({
            "prometheus.io/path": "/metrics",
            "prometheus.io/scrape": "true",
            "prometheus.io/port": "9402",
        })
    spec = {
        "replicas": comp.replicaCount,
        "selector": {"matchLabels": selector_labels(ctx, component)},
        "template": {
            "metadata": {
                "labels": labels(ctx, component, comp.podLabels),
                "annotations": annotations or None,
            },
            "spec": pod,
        },
    }
    if g.revisionHistoryLimit != None:
        spec["revisionHistoryLimit"] = g.revisionHistoryLimit
    if comp.strategy:
        spec["strategy"] = comp.strategy
    return Deployment(
        metadata = {
            "name": component_name(ctx, component),
            "labels": labels(ctx, component),
            "annotations": dict(comp.deploymentAnnotations) or None,
        },
        spec = spec,
    )

def pod_disruption_budget(ctx, comp, component):
    """The component's PodDisruptionBudget, or None when it is disabled."""
    pdb = comp.podDisruptionBudget
    if not pdb.enabled:
        return None
    spec = {"selector": {"matchLabels": selector_labels(ctx, component)}}
    if pdb.minAvailable == None and pdb.maxUnavailable == None:
        spec["minAvailable"] = 1
    if pdb.minAvailable != None:
        spec["minAvailable"] = pdb.minAvailable
    if pdb.maxUnavailable != None:
        spec["maxUnavailable"] = pdb.maxUnavailable
    if pdb.unhealthyPodEvictionPolicy:
        spec["unhealthyPodEvictionPolicy"] = pdb.unhealthyPodEvictionPolicy
    return PodDisruptionBudget(
        metadata = {"name": component_name(ctx, component), "labels": labels(ctx, component)},
        spec = spec,
    )

def network_policies(ctx, comp, component):
    """The component's allow-ingress and allow-egress NetworkPolicies, when enabled."""
    np = comp.networkPolicy
    if not np.enabled:
        return []
    name = component_name(ctx, component)
    selector = {"matchLabels": selector_labels(ctx, component)}
    return [
        NetworkPolicy(
            metadata = {"name": name + "-allow-ingress"},
            spec = {"podSelector": selector, "policyTypes": ["Ingress"], "ingress": list(np.ingress)},
        ),
        NetworkPolicy(
            metadata = {"name": name + "-allow-egress"},
            spec = {"podSelector": selector, "policyTypes": ["Egress"], "egress": list(np.egress)},
        ),
    ]
