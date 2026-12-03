"""The cert-manager controller: Deployment, metrics Service, RBAC."""

load("@k8s//apps/v1", "Deployment")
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
load("//lib/controller_rbac.star", "controller_rbac")
load(
    "//lib/names.star",
    "CONTROLLER",
    "component_name",
    "global_values",
    "image",
    "labels",
    "selector_labels",
)

COMPONENT = CONTROLLER
HEALTHZ_PORT = 9403
HEALTHZ_PORT_NAME = "http-healthz"

def _args(ctx: Ctx) -> list[str]:
    v = ctx.values
    global_ = global_values(ctx)
    ingress_shim = v.ingressShim

    args = ["--v=%d" % global_.logLevel]
    if v.config:
        args.append("--config=%s/config.yaml" % CONFIG_DIR)
    cluster_resource_namespace = v.clusterResourceNamespace or "$(POD_NAMESPACE)"
    args.append("--cluster-resource-namespace=" + cluster_resource_namespace)
    args.extend(leader_election_args(ctx))
    args.append("--acme-http01-solver-image=" + image(ctx, v.acmesolver.image))
    args.extend(v.extraArgs)
    issuer_flags = [
        ("--default-issuer-name=", ingress_shim.defaultIssuerName),
        ("--default-issuer-kind=", ingress_shim.defaultIssuerKind),
        ("--default-issuer-group=", ingress_shim.defaultIssuerGroup),
    ]
    for flag, value in issuer_flags:
        if value != None and value:
            args.append(flag + value)
    if v.featureGates:
        args.append("--feature-gates=" + v.featureGates)
    for key, value in sorted(global_.commonLabels.items()):
        args.append("--acme-http01-solver-extra-labels=%s=%s" % (key, value))
    if v.maxConcurrentChallenges:
        args.append("--max-concurrent-challenges=%d" % v.maxConcurrentChallenges)
    if v.enableCertificateOwnerRef:
        args.append("--enable-certificate-owner-ref=true")
    if v.dns01RecursiveNameserversOnly:
        args.append("--dns01-recursive-nameservers-only=true")
    if v.dns01RecursiveNameservers:
        args.append("--dns01-recursive-nameservers=" + v.dns01RecursiveNameservers)
    if v.disableAutoApproval:
        args.append("--controllers=-certificaterequests-approver")
    if v.acmesolver.runtimeClassName:
        runtime_class = v.acmesolver.runtimeClassName
        args.append("--acme-http01-solver-runtime-class-name=" + runtime_class)
    return args

def _proxy_env(v: Values) -> list[dict[str, str]]:
    proxies = [
        ("HTTP_PROXY", v.http_proxy),
        ("HTTPS_PROXY", v.https_proxy),
        ("NO_PROXY", v.no_proxy),
    ]
    env: list[dict[str, str]] = []
    for name, value in proxies:
        if value != None and value:
            env.append({"name": name, "value": value})
    return env

def _liveness_probe(probe: Any) -> dict[str, Any]:
    # Based on the probe kubeadm uses for kube-controller-manager.
    return {
        "httpGet": {"port": HEALTHZ_PORT_NAME, "path": "/livez", "scheme": "HTTP"},
        "initialDelaySeconds": probe.initialDelaySeconds,
        "periodSeconds": probe.periodSeconds,
        "timeoutSeconds": probe.timeoutSeconds,
        "successThreshold": probe.successThreshold,
        "failureThreshold": probe.failureThreshold,
    }

def _container(ctx: Ctx, mounts: list[Any]) -> Container:
    v = ctx.values
    liveness_probe = v.livenessProbe
    return Container(
        name = ctx.package.name + "-controller",
        image = image(ctx, v.image),
        imagePullPolicy = v.image.pullPolicy,
        args = _args(ctx),
        env = container_env(v, _proxy_env(v)),
        ports = [
            {
                "containerPort": METRICS_PORT,
                "name": METRICS_PORT_NAME,
                "protocol": "TCP",
            },
            {
                "containerPort": HEALTHZ_PORT,
                "name": HEALTHZ_PORT_NAME,
                "protocol": "TCP",
            },
        ],
        livenessProbe = (
            _liveness_probe(liveness_probe) if liveness_probe.enabled else None
        ),
        resources = v.resources or None,
        securityContext = v.containerSecurityContext or None,
        volumeMounts = (mounts + list(v.volumeMounts)) or None,
    )

def _deployment(ctx: Ctx) -> Deployment:
    v = ctx.values
    volumes, mounts = config_volume(ctx, v, COMPONENT)
    containers = [_container(ctx, mounts)] + list(v.extraContainers)
    pod = pod_spec(ctx, v, COMPONENT, containers, volumes)
    pod["dnsPolicy"] = v.podDnsPolicy
    pod["dnsConfig"] = v.podDnsConfig or None
    pod["hostAliases"] = v.hostAliases or None
    return deployment(ctx, v, COMPONENT, pod)

def _service(ctx: Ctx) -> Service:
    v = ctx.values
    return Service(
        metadata = {
            "name": component_name(ctx, COMPONENT),
            "labels": labels(ctx, COMPONENT, v.serviceLabels),
            "annotations": v.serviceAnnotations or None,
        },
        spec = {
            "type": "ClusterIP",
            "ipFamilyPolicy": v.serviceIPFamilyPolicy,
            "ipFamilies": v.serviceIPFamilies or None,
            "ports": [
                {"protocol": "TCP", "port": METRICS_PORT, "name": METRICS_PORT_NAME},
            ],
            "selector": selector_labels(ctx, COMPONENT),
        },
    )

def controller(ctx: Ctx) -> list[Any]:
    v = ctx.values
    objs: list[Any] = [
        service_account(ctx, v, COMPONENT),
        config_map(
            ctx,
            v,
            COMPONENT,
            "controller.config.cert-manager.io/v1alpha1",
            "ControllerConfiguration",
        ),
        _deployment(ctx),
        _service(ctx) if v.prometheus.enabled else None,
        pod_disruption_budget(ctx, v, COMPONENT),
    ]
    objs.extend(network_policies(ctx, v, COMPONENT))
    if global_values(ctx).rbac.create:
        objs.extend(controller_rbac(ctx))
    return objs
