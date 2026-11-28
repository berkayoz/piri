"""The cert-manager CA injector: Deployment, metrics Service, RBAC."""

load("@k8s//core/v1", "Container", "Service")
load(
    "//lib/common.star",
    "CONFIG_DIR",
    "component_name",
    "config_map",
    "config_volume",
    "container_env",
    "deployment",
    "global_values",
    "image",
    "labels",
    "leader_election_args",
    "network_policies",
    "pod_disruption_budget",
    "pod_spec",
    "selector_labels",
    "service_account",
    "service_account_name",
)
load("//lib/rbac.star", "cluster_role_and_binding", "leader_election", "rbac_name", "role_and_binding", "rule")

COMPONENT = "cainjector"

def _args(ctx):
    v = ctx.values
    c = v.cainjector
    args = ["--v=%d" % global_values(ctx).logLevel]
    if c.config:
        args.append("--config=%s/config.yaml" % CONFIG_DIR)
    args.extend(leader_election_args(ctx))
    if c.featureGates:
        args.append("--feature-gates=" + c.featureGates)
    args.extend(c.extraArgs)
    if not v.prometheus.enabled:
        args.append("--metrics-listen-address=0")
    return args

def _container(ctx, mounts):
    v = ctx.values
    ci = v.cainjector
    c = Container(
        name = ctx.package.name + "-cainjector",
        image = image(ctx, ci.image),
        imagePullPolicy = ci.image.pullPolicy,
        args = _args(ctx),
        env = container_env(ci),
    )
    if v.prometheus.enabled:
        c.ports = [{"containerPort": 9402, "name": "http-metrics", "protocol": "TCP"}]
    if ci.containerSecurityContext:
        c.securityContext = ci.containerSecurityContext
    if ci.resources:
        c.resources = ci.resources
    if mounts or ci.volumeMounts:
        c.volumeMounts = mounts + list(ci.volumeMounts)
    return c

def _service(ctx):
    ci = ctx.values.cainjector
    return Service(
        metadata = {
            "name": component_name(ctx, COMPONENT),
            "labels": labels(ctx, COMPONENT, ci.serviceLabels),
            "annotations": dict(ci.serviceAnnotations) or None,
        },
        spec = {
            "type": "ClusterIP",
            "ports": [{"protocol": "TCP", "port": 9402, "name": "http-metrics"}],
            "selector": selector_labels(ctx, COMPONENT),
        },
    )

def _rbac(ctx):
    ci = ctx.values.cainjector
    g = global_values(ctx)
    name = component_name(ctx, COMPONENT)
    sa = service_account_name(ctx, ci, COMPONENT)
    lbl = labels(ctx, COMPONENT)
    rw = ["get", "list", "watch", "update", "patch"]
    objs = cluster_role_and_binding(ctx, name, lbl, [
        rule(["cert-manager.io"], ["certificates"], ["get", "list", "watch"]),
        rule([""], ["secrets"], ["get", "list", "watch"]),
        rule([""], ["events"], ["get", "create", "update", "patch"]),
        rule(["admissionregistration.k8s.io"], ["validatingwebhookconfigurations", "mutatingwebhookconfigurations"], rw),
        rule(["apiregistration.k8s.io"], ["apiservices"], rw),
        rule(["apiextensions.k8s.io"], ["customresourcedefinitions"], rw),
    ], sa)

    # Leases of the CertificateBased and SecretBased injector controllers.
    objs.extend(leader_election(ctx, name, lbl, [
        "cert-manager-cainjector-leader-election",
        "cert-manager-cainjector-leader-election-core",
    ], sa, g.leaderElection.namespace))
    return objs

def _metrics_rbac(ctx):
    """Access to the metrics server's dynamic CA Secret, when it lives next to cert-manager."""
    ci = ctx.values.cainjector
    dyn = (ci.config.get("metricsTLSConfig") or {}).get("dynamic")
    if not dyn or dyn.get("secretNamespace") != ctx.release.namespace:
        return []
    return role_and_binding(ctx, rbac_name(component_name(ctx, COMPONENT), "dynamic-serving"), labels(ctx, COMPONENT), [
        rule([""], ["secrets"], ["get", "list", "watch", "update"], names = [dyn["secretName"]]),
        rule([""], ["secrets"], ["create"]),
    ], service_account_name(ctx, ci, COMPONENT))

def cainjector(ctx):
    v = ctx.values
    ci = v.cainjector
    if not ci.enabled:
        return []
    volumes, mounts = config_volume(ctx, ci, COMPONENT)
    objs = [
        service_account(ctx, ci, COMPONENT),
        config_map(ctx, ci, COMPONENT, "cainjector.config.cert-manager.io/v1alpha1", "CAInjectorConfiguration"),
        deployment(ctx, ci, COMPONENT, pod_spec(ctx, ci, COMPONENT, [_container(ctx, mounts)], volumes)),
        _service(ctx) if v.prometheus.enabled else None,
        pod_disruption_budget(ctx, ci, COMPONENT),
    ]
    objs.extend(network_policies(ctx, ci, COMPONENT))
    if global_values(ctx).rbac.create:
        objs.extend(_rbac(ctx))

    # The chart renders this Role regardless of global.rbac.create.
    objs.extend(_metrics_rbac(ctx))
    return objs
