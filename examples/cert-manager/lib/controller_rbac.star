"""The controller's RBAC: leader election, its ClusterRoles and the user roles."""

load(
    "//lib/names.star",
    "CONTROLLER",
    "component_name",
    "global_values",
    "labels",
    "service_account_name",
)
load(
    "//lib/rbac.star",
    "READ",
    "aggregate_to",
    "cluster_role",
    "cluster_role_and_binding",
    "leader_election",
    "rbac_name",
    "rule",
)

_EVENTS = rule([""], ["events"], ["create", "patch"])
_UPDATE_STATUS = ["update", "patch"]
_WRITE_SECRETS = READ + ["create", "update", "delete"]

# The controller's ClusterRoles, by name suffix (rules as in the chart's rbac.yaml).
_CONTROLLER_ROLES = {
    "issuers": [
        rule(["cert-manager.io"], ["issuers", "issuers/status"], _UPDATE_STATUS),
        rule(["cert-manager.io"], ["issuers"], READ),
        rule([""], ["secrets"], _WRITE_SECRETS),
        _EVENTS,
    ],
    "clusterissuers": [
        rule(
            ["cert-manager.io"],
            ["clusterissuers", "clusterissuers/status"],
            _UPDATE_STATUS,
        ),
        rule(["cert-manager.io"], ["clusterissuers"], READ),
        rule([""], ["secrets"], _WRITE_SECRETS),
        _EVENTS,
    ],
    "certificates": [
        rule(
            ["cert-manager.io"],
            [
                "certificates",
                "certificates/status",
                "certificaterequests",
                "certificaterequests/status",
            ],
            _UPDATE_STATUS,
        ),
        rule(
            ["cert-manager.io"],
            ["certificates", "certificaterequests", "clusterissuers", "issuers"],
            READ,
        ),
        # For the OwnerReferencesPermissionEnforcement admission controller.
        rule(
            ["cert-manager.io"],
            ["certificates/finalizers", "certificaterequests/finalizers"],
            ["update"],
        ),
        rule(["acme.cert-manager.io"], ["orders"], ["create", "delete"] + READ),
        rule([""], ["secrets"], _WRITE_SECRETS + ["patch"]),
        _EVENTS,
    ],
    "orders": [
        rule(["acme.cert-manager.io"], ["orders", "orders/status"], _UPDATE_STATUS),
        rule(["acme.cert-manager.io"], ["orders", "challenges"], READ),
        rule(["cert-manager.io"], ["clusterissuers", "issuers"], READ),
        rule(["acme.cert-manager.io"], ["challenges"], ["create", "delete"]),
        rule(["acme.cert-manager.io"], ["orders/finalizers"], ["update"]),
        rule(
            ["cert-manager.io"],
            ["clusterissuers/finalizers", "issuers/finalizers"],
            ["update"],
        ),
        rule([""], ["secrets"], READ),
        _EVENTS,
    ],
    "challenges": [
        rule(
            ["acme.cert-manager.io"],
            ["challenges", "challenges/status"],
            _UPDATE_STATUS,
        ),
        rule(["acme.cert-manager.io"], ["challenges"], READ),
        rule(["cert-manager.io"], ["issuers", "clusterissuers"], READ),
        # The ACME account private key, to complete challenges.
        rule([""], ["secrets"], READ),
        _EVENTS,
        # HTTP01 solvers.
        rule([""], ["pods", "services"], READ + ["create", "delete"]),
        rule(
            ["networking.k8s.io"],
            ["ingresses"],
            READ + ["create", "delete", "update"],
        ),
        rule(
            ["gateway.networking.k8s.io"],
            ["httproutes"],
            READ + ["create", "delete", "update"],
        ),
        # Custom hostnames on OpenShift ingresses.
        rule(["route.openshift.io"], ["routes/custom-host"], ["create"]),
        rule(["acme.cert-manager.io"], ["challenges/finalizers"], ["update"]),
        # DNS01 (duplicated above, as in the chart).
        rule([""], ["secrets"], READ),
    ],
    "ingress-shim": [
        rule(
            ["cert-manager.io"],
            ["certificates", "certificaterequests"],
            ["create", "update", "delete"],
        ),
        rule(
            ["cert-manager.io"],
            ["certificates", "certificaterequests", "issuers", "clusterissuers"],
            READ,
        ),
        rule(["networking.k8s.io"], ["ingresses"], READ),
        rule(["networking.k8s.io"], ["ingresses/finalizers"], ["update"]),
        rule(
            ["gateway.networking.k8s.io"],
            ["gateways", "httproutes", "listenersets"],
            READ,
        ),
        rule(
            ["gateway.networking.k8s.io"],
            [
                "gateways/finalizers",
                "httproutes/finalizers",
                "listenersets/finalizers",
            ],
            ["update"],
        ),
        _EVENTS,
    ],
}

def _user_roles(ctx: Ctx, name: str) -> list[Any]:
    """The view and edit ClusterRoles for cert-manager users.

    With aggregation, also the cluster-view ClusterRole.
    """
    aggregate = global_values(ctx).rbac.aggregateClusterRoles
    roles: list[Any] = []

    if aggregate:
        cluster_view = cluster_role(
            name + "-cluster-view",
            labels(ctx, CONTROLLER, aggregate_to("cluster-reader")),
            [rule(["cert-manager.io"], ["clusterissuers"], READ)],
        )
        roles.append(cluster_view)

    view_labels = (
        aggregate_to("view", "edit", "admin", "cluster-reader") if aggregate else None
    )
    view = cluster_role(
        name + "-view",
        labels(ctx, CONTROLLER, view_labels),
        [
            rule(
                ["cert-manager.io"],
                ["certificates", "certificaterequests", "issuers"],
                READ,
            ),
            rule(["acme.cert-manager.io"], ["challenges", "orders"], READ),
        ],
    )
    roles.append(view)

    # Users can't create Challenges or create/update Orders: either would let
    # them use another issuer's solver credentials (GHSA-8rvj-mm4h-c258).
    edit_labels = aggregate_to("edit", "admin") if aggregate else None
    edit = cluster_role(
        name + "-edit",
        labels(ctx, CONTROLLER, edit_labels),
        [
            rule(
                ["cert-manager.io"],
                ["certificates", "certificaterequests", "issuers"],
                ["create", "delete", "deletecollection", "patch", "update"],
            ),
            rule(["cert-manager.io"], ["certificates/status"], ["update"]),
            rule(
                ["acme.cert-manager.io"],
                ["challenges"],
                ["delete", "deletecollection", "patch", "update"],
            ),
            rule(["acme.cert-manager.io"], ["orders"], ["delete", "deletecollection"]),
        ],
    )
    roles.append(edit)
    return roles

def _signer_roles(ctx: Ctx, name: str, sa_name: str) -> list[Any]:
    """ClusterRoles and bindings to approve and sign CertificateSigningRequests."""
    v = ctx.values

    # The chart labels these with component "cert-manager".
    signer_labels = labels(
        ctx,
        CONTROLLER,
        {"app.kubernetes.io/component": "cert-manager"},
    )
    objs: list[Any] = []

    if not v.disableAutoApproval:
        approve = rule(
            ["cert-manager.io"],
            ["signers"],
            ["approve"],
            names = list(v.approveSignerNames),
        )
        approver = cluster_role_and_binding(
            ctx,
            rbac_name(name + "-controller-approve", "cert-manager-io"),
            signer_labels,
            [approve],
            sa_name,
        )
        objs.extend(approver)

    signer = cluster_role_and_binding(
        ctx,
        name + "-controller-certificatesigningrequests",
        signer_labels,
        [
            rule(
                ["certificates.k8s.io"],
                ["certificatesigningrequests"],
                READ + ["update"],
            ),
            rule(
                ["certificates.k8s.io"],
                ["certificatesigningrequests/status"],
                ["update", "patch"],
            ),
            rule(
                ["certificates.k8s.io"],
                ["signers"],
                ["sign"],
                names = [
                    "issuers.cert-manager.io/*",
                    "clusterissuers.cert-manager.io/*",
                ],
            ),
            rule(["authorization.k8s.io"], ["subjectaccessreviews"], ["create"]),
        ],
        sa_name,
    )
    objs.extend(signer)
    return objs

def controller_rbac(ctx: Ctx) -> list[Any]:
    """The controller's leader-election Role, ClusterRoles and their bindings."""
    v = ctx.values
    name = component_name(ctx, CONTROLLER)
    sa_name = service_account_name(ctx, v, CONTROLLER)
    component_labels = labels(ctx, CONTROLLER)

    objs = leader_election(
        ctx,
        name,
        component_labels,
        ["cert-manager-controller"],
        sa_name,
        global_values(ctx).leaderElection.namespace,
    )
    for suffix, rules in _CONTROLLER_ROLES.items():
        role_name = "%s-controller-%s" % (name, suffix)
        roles = cluster_role_and_binding(
            ctx,
            role_name,
            component_labels,
            rules,
            sa_name,
        )
        objs.extend(roles)
    objs.extend(_user_roles(ctx, name))
    objs.extend(_signer_roles(ctx, name, sa_name))
    return objs
