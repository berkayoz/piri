"""The cert-manager CA injector: Deployment, metrics Service, RBAC."""

load("@k8s//core/v1", "Container", "Service")
load(
    "//lib/component.star",
    "CONFIG_DIR",
    "METRICS_PORT",
    "METRICS_PORT_NAME",
    "config_map",
    "config_volume",
    "container_env",
    "deployment",
    "leader_election_args",
    "network_policies",
    "pod_disruption_budget",
    "pod_spec",
    "service_account",
)
load(
    "//lib/names.star",
    "component_name",
    "global_values",
    "image",
    "labels",
    "selector_labels",
    "service_account_name",
)
load(
    "//lib/rbac.star",
    "READ",
    "cluster_role_and_binding",
    "leader_election",
    "rbac_name",
    "role_and_binding",
    "rule",
)

COMPONENT = "cainjector"

def _args(ctx):
    v = ctx.values
    comp = v.cainjector
    args = ["--v=%d" % global_values(ctx).logLevel]
    if comp.config:
        args.append("--config=%s/config.yaml" % CONFIG_DIR)
    args.extend(leader_election_args(ctx))
    if comp.featureGates:
        args.append("--feature-gates=" + comp.featureGates)
    args.extend(comp.extraArgs)
    if not v.prometheus.enabled:
        args.append("--metrics-listen-address=0")
    return args

def _container(ctx, mounts):
    v = ctx.values
    comp = v.cainjector
    metrics_port = {
        "containerPort": METRICS_PORT,
        "name": METRICS_PORT_NAME,
        "protocol": "TCP",
    }
    return Container(
        name = ctx.package.name + "-cainjector",
        image = image(ctx, comp.image),
        imagePullPolicy = comp.image.pullPolicy,
        args = _args(ctx),
        env = container_env(comp),
        ports = [metrics_port] if v.prometheus.enabled else None,
        resources = comp.resources or None,
        securityContext = comp.containerSecurityContext or None,
        volumeMounts = (mounts + list(comp.volumeMounts)) or None,
    )

def _deployment(ctx):
    comp = ctx.values.cainjector
    volumes, mounts = config_volume(ctx, comp, COMPONENT)
    pod = pod_spec(ctx, comp, COMPONENT, [_container(ctx, mounts)], volumes)
    return deployment(ctx, comp, COMPONENT, pod)

def _service(ctx):
    comp = ctx.values.cainjector
    return Service(
        metadata = {
            "name": component_name(ctx, COMPONENT),
            "labels": labels(ctx, COMPONENT, comp.serviceLabels),
            "annotations": comp.serviceAnnotations or None,
        },
        spec = {
            "type": "ClusterIP",
            "ports": [
                {"protocol": "TCP", "port": METRICS_PORT, "name": METRICS_PORT_NAME},
            ],
            "selector": selector_labels(ctx, COMPONENT),
        },
    )

def _rbac(ctx):
    comp = ctx.values.cainjector
    name = component_name(ctx, COMPONENT)
    sa_name = service_account_name(ctx, comp, COMPONENT)
    component_labels = labels(ctx, COMPONENT)
    read_write = READ + ["update", "patch"]

    objs = cluster_role_and_binding(
        ctx,
        name,
        component_labels,
        [
            rule(["cert-manager.io"], ["certificates"], READ),
            rule([""], ["secrets"], READ),
            rule([""], ["events"], ["get", "create", "update", "patch"]),
            rule(
                ["admissionregistration.k8s.io"],
                ["validatingwebhookconfigurations", "mutatingwebhookconfigurations"],
                read_write,
            ),
            rule(["apiregistration.k8s.io"], ["apiservices"], read_write),
            rule(["apiextensions.k8s.io"], ["customresourcedefinitions"], read_write),
        ],
        sa_name,
    )

    # Leases of the CertificateBased and SecretBased injector controllers.
    leases = leader_election(
        ctx,
        name,
        component_labels,
        [
            "cert-manager-cainjector-leader-election",
            "cert-manager-cainjector-leader-election-core",
        ],
        sa_name,
        global_values(ctx).leaderElection.namespace,
    )
    objs.extend(leases)
    return objs

def _metrics_rbac(ctx):
    """Access to the metrics server's dynamic CA Secret.

    Rendered only when that Secret is in the release namespace.
    """
    comp = ctx.values.cainjector
    dynamic = (comp.config.get("metricsTLSConfig") or {}).get("dynamic")
    if not dynamic or dynamic.get("secretNamespace") != ctx.release.namespace:
        return []
    return role_and_binding(
        ctx,
        rbac_name(component_name(ctx, COMPONENT), "dynamic-serving"),
        labels(ctx, COMPONENT),
        [
            rule([""], ["secrets"], READ + ["update"], names = [dynamic["secretName"]]),
            rule([""], ["secrets"], ["create"]),
        ],
        service_account_name(ctx, comp, COMPONENT),
    )

def cainjector(ctx):
    v = ctx.values
    comp = v.cainjector
    objs = [
        service_account(ctx, comp, COMPONENT),
        config_map(
            ctx,
            comp,
            COMPONENT,
            "cainjector.config.cert-manager.io/v1alpha1",
            "CAInjectorConfiguration",
        ),
        _deployment(ctx),
        _service(ctx) if v.prometheus.enabled else None,
        pod_disruption_budget(ctx, comp, COMPONENT),
    ]
    objs.extend(network_policies(ctx, comp, COMPONENT))
    if global_values(ctx).rbac.create:
        objs.extend(_rbac(ctx))

    # The chart renders this Role regardless of global.rbac.create.
    objs.extend(_metrics_rbac(ctx))
    return objs
