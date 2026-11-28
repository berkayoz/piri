"""The cert-manager controller: Deployment, metrics Service, RBAC."""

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
load("//lib/rbac.star", "cluster_role", "cluster_role_and_binding", "leader_election", "rbac_name", "rule")

COMPONENT = "controller"
METRICS_PORT = 9402

def _args(ctx):
    v = ctx.values
    g = global_values(ctx)
    args = ["--v=%d" % g.logLevel]
    if v.config:
        args.append("--config=%s/config.yaml" % CONFIG_DIR)
    args.append("--cluster-resource-namespace=" + (v.clusterResourceNamespace or "$(POD_NAMESPACE)"))
    args.extend(leader_election_args(ctx))
    args.append("--acme-http01-solver-image=" + image(ctx, v.acmesolver.image))
    args.extend(v.extraArgs)
    shim = v.ingressShim
    if shim.defaultIssuerName:
        args.append("--default-issuer-name=" + shim.defaultIssuerName)
    if shim.defaultIssuerKind:
        args.append("--default-issuer-kind=" + shim.defaultIssuerKind)
    if shim.defaultIssuerGroup:
        args.append("--default-issuer-group=" + shim.defaultIssuerGroup)
    if v.featureGates:
        args.append("--feature-gates=" + v.featureGates)
    for k, val in sorted(g.commonLabels.items()):
        args.append("--acme-http01-solver-extra-labels=%s=%s" % (k, val))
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
        args.append("--acme-http01-solver-runtime-class-name=" + v.acmesolver.runtimeClassName)
    return args

def _container(ctx, mounts):
    v = ctx.values
    env = []
    for name, val in [("HTTP_PROXY", v.http_proxy), ("HTTPS_PROXY", v.https_proxy), ("NO_PROXY", v.no_proxy)]:
        if val:
            env.append({"name": name, "value": val})
    c = Container(
        name = ctx.package.name + "-controller",
        image = image(ctx, v.image),
        imagePullPolicy = v.image.pullPolicy,
        args = _args(ctx),
        ports = [
            {"containerPort": METRICS_PORT, "name": "http-metrics", "protocol": "TCP"},
            {"containerPort": 9403, "name": "http-healthz", "protocol": "TCP"},
        ],
        env = container_env(v, env),
    )
    if v.containerSecurityContext:
        c.securityContext = v.containerSecurityContext
    if mounts or v.volumeMounts:
        c.volumeMounts = mounts + list(v.volumeMounts)
    if v.resources:
        c.resources = v.resources
    lp = v.livenessProbe
    if lp.enabled:
        # Based on the probe kubeadm uses for kube-controller-manager.
        c.livenessProbe = {
            "httpGet": {"port": "http-healthz", "path": "/livez", "scheme": "HTTP"},
            "initialDelaySeconds": lp.initialDelaySeconds,
            "periodSeconds": lp.periodSeconds,
            "timeoutSeconds": lp.timeoutSeconds,
            "successThreshold": lp.successThreshold,
            "failureThreshold": lp.failureThreshold,
        }
    return c

def _deployment(ctx):
    v = ctx.values
    volumes, mounts = config_volume(ctx, v, COMPONENT)
    pod = pod_spec(ctx, v, COMPONENT, [_container(ctx, mounts)] + list(v.extraContainers), volumes)
    if v.podDnsPolicy:
        pod["dnsPolicy"] = v.podDnsPolicy
    if v.podDnsConfig:
        pod["dnsConfig"] = v.podDnsConfig
    if v.hostAliases:
        pod["hostAliases"] = list(v.hostAliases)
    return deployment(ctx, v, COMPONENT, pod)

def _service(ctx):
    v = ctx.values
    spec = {
        "type": "ClusterIP",
        "ports": [{"protocol": "TCP", "port": METRICS_PORT, "name": "http-metrics"}],
        "selector": selector_labels(ctx, COMPONENT),
    }
    if v.serviceIPFamilyPolicy:
        spec["ipFamilyPolicy"] = v.serviceIPFamilyPolicy
    if v.serviceIPFamilies:
        spec["ipFamilies"] = list(v.serviceIPFamilies)
    return Service(
        metadata = {
            "name": component_name(ctx, COMPONENT),
            "labels": labels(ctx, COMPONENT, v.serviceLabels),
            "annotations": dict(v.serviceAnnotations) or None,
        },
        spec = spec,
    )

_EVENTS = rule([""], ["events"], ["create", "patch"])
_READ = ["get", "list", "watch"]

# The controller's ClusterRoles, by name suffix (rules as in the chart's rbac.yaml).
_CONTROLLER_ROLES = [
    ("issuers", [
        rule(["cert-manager.io"], ["issuers", "issuers/status"], ["update", "patch"]),
        rule(["cert-manager.io"], ["issuers"], _READ),
        rule([""], ["secrets"], _READ + ["create", "update", "delete"]),
        _EVENTS,
    ]),
    ("clusterissuers", [
        rule(["cert-manager.io"], ["clusterissuers", "clusterissuers/status"], ["update", "patch"]),
        rule(["cert-manager.io"], ["clusterissuers"], _READ),
        rule([""], ["secrets"], _READ + ["create", "update", "delete"]),
        _EVENTS,
    ]),
    ("certificates", [
        rule(["cert-manager.io"], ["certificates", "certificates/status", "certificaterequests", "certificaterequests/status"], ["update", "patch"]),
        rule(["cert-manager.io"], ["certificates", "certificaterequests", "clusterissuers", "issuers"], _READ),
        # For the OwnerReferencesPermissionEnforcement admission controller.
        rule(["cert-manager.io"], ["certificates/finalizers", "certificaterequests/finalizers"], ["update"]),
        rule(["acme.cert-manager.io"], ["orders"], ["create", "delete"] + _READ),
        rule([""], ["secrets"], _READ + ["create", "update", "delete", "patch"]),
        _EVENTS,
    ]),
    ("orders", [
        rule(["acme.cert-manager.io"], ["orders", "orders/status"], ["update", "patch"]),
        rule(["acme.cert-manager.io"], ["orders", "challenges"], _READ),
        rule(["cert-manager.io"], ["clusterissuers", "issuers"], _READ),
        rule(["acme.cert-manager.io"], ["challenges"], ["create", "delete"]),
        rule(["acme.cert-manager.io"], ["orders/finalizers"], ["update"]),
        rule(["cert-manager.io"], ["clusterissuers/finalizers", "issuers/finalizers"], ["update"]),
        rule([""], ["secrets"], _READ),
        _EVENTS,
    ]),
    ("challenges", [
        rule(["acme.cert-manager.io"], ["challenges", "challenges/status"], ["update", "patch"]),
        rule(["acme.cert-manager.io"], ["challenges"], _READ),
        rule(["cert-manager.io"], ["issuers", "clusterissuers"], _READ),
        # The ACME account private key, to complete challenges.
        rule([""], ["secrets"], _READ),
        _EVENTS,
        # HTTP01 solvers.
        rule([""], ["pods", "services"], _READ + ["create", "delete"]),
        rule(["networking.k8s.io"], ["ingresses"], _READ + ["create", "delete", "update"]),
        rule(["gateway.networking.k8s.io"], ["httproutes"], _READ + ["create", "delete", "update"]),
        # Custom hostnames on OpenShift ingresses.
        rule(["route.openshift.io"], ["routes/custom-host"], ["create"]),
        rule(["acme.cert-manager.io"], ["challenges/finalizers"], ["update"]),
        # DNS01 (duplicated above, as in the chart).
        rule([""], ["secrets"], _READ),
    ]),
    ("ingress-shim", [
        rule(["cert-manager.io"], ["certificates", "certificaterequests"], ["create", "update", "delete"]),
        rule(["cert-manager.io"], ["certificates", "certificaterequests", "issuers", "clusterissuers"], _READ),
        rule(["networking.k8s.io"], ["ingresses"], _READ),
        rule(["networking.k8s.io"], ["ingresses/finalizers"], ["update"]),
        rule(["gateway.networking.k8s.io"], ["gateways", "httproutes", "listenersets"], _READ),
        rule(["gateway.networking.k8s.io"], ["gateways/finalizers", "httproutes/finalizers", "listenersets/finalizers"], ["update"]),
        _EVENTS,
    ]),
]

def _rbac(ctx):
    v = ctx.values
    g = global_values(ctx)
    name = component_name(ctx, COMPONENT)
    sa = service_account_name(ctx, v, COMPONENT)
    lbl = labels(ctx, COMPONENT)
    objs = leader_election(ctx, name, lbl, ["cert-manager-controller"], sa, g.leaderElection.namespace)
    for suffix, rules in _CONTROLLER_ROLES:
        objs.extend(cluster_role_and_binding(ctx, "%s-controller-%s" % (name, suffix), lbl, rules, sa))

    aggregate = g.rbac.aggregateClusterRoles
    if aggregate:
        objs.append(cluster_role(name + "-cluster-view", labels(ctx, COMPONENT, {
            "rbac.authorization.k8s.io/aggregate-to-cluster-reader": "true",
        }), [rule(["cert-manager.io"], ["clusterissuers"], _READ)]))
    objs.append(cluster_role(name + "-view", labels(ctx, COMPONENT, {
        "rbac.authorization.k8s.io/aggregate-to-view": "true",
        "rbac.authorization.k8s.io/aggregate-to-edit": "true",
        "rbac.authorization.k8s.io/aggregate-to-admin": "true",
        "rbac.authorization.k8s.io/aggregate-to-cluster-reader": "true",
    } if aggregate else None), [
        rule(["cert-manager.io"], ["certificates", "certificaterequests", "issuers"], _READ),
        rule(["acme.cert-manager.io"], ["challenges", "orders"], _READ),
    ]))

    # Users can't create Challenges or create/update Orders: either would let
    # them use another issuer's solver credentials (GHSA-8rvj-mm4h-c258).
    objs.append(cluster_role(name + "-edit", labels(ctx, COMPONENT, {
        "rbac.authorization.k8s.io/aggregate-to-edit": "true",
        "rbac.authorization.k8s.io/aggregate-to-admin": "true",
    } if aggregate else None), [
        rule(["cert-manager.io"], ["certificates", "certificaterequests", "issuers"], ["create", "delete", "deletecollection", "patch", "update"]),
        rule(["cert-manager.io"], ["certificates/status"], ["update"]),
        rule(["acme.cert-manager.io"], ["challenges"], ["delete", "deletecollection", "patch", "update"]),
        rule(["acme.cert-manager.io"], ["orders"], ["delete", "deletecollection"]),
    ]))

    # The chart labels these two with component "cert-manager".
    cm_labels = labels(ctx, "controller", {"app.kubernetes.io/component": "cert-manager"})
    if not v.disableAutoApproval:
        objs.extend(cluster_role_and_binding(ctx, rbac_name(name + "-controller-approve", "cert-manager-io"), cm_labels, [
            rule(["cert-manager.io"], ["signers"], ["approve"], names = list(v.approveSignerNames)),
        ], sa))
    objs.extend(cluster_role_and_binding(ctx, name + "-controller-certificatesigningrequests", cm_labels, [
        rule(["certificates.k8s.io"], ["certificatesigningrequests"], _READ + ["update"]),
        rule(["certificates.k8s.io"], ["certificatesigningrequests/status"], ["update", "patch"]),
        rule(["certificates.k8s.io"], ["signers"], ["sign"], names = ["issuers.cert-manager.io/*", "clusterissuers.cert-manager.io/*"]),
        rule(["authorization.k8s.io"], ["subjectaccessreviews"], ["create"]),
    ], sa))
    return objs

def controller(ctx):
    v = ctx.values
    objs = [
        service_account(ctx, v, COMPONENT),
        config_map(ctx, v, COMPONENT, "controller.config.cert-manager.io/v1alpha1", "ControllerConfiguration"),
        _deployment(ctx),
        _service(ctx) if v.prometheus.enabled else None,
        pod_disruption_budget(ctx, v, COMPONENT),
    ]
    objs.extend(network_policies(ctx, v, COMPONENT))
    if global_values(ctx).rbac.create:
        objs.extend(_rbac(ctx))
    return objs
