"""RBAC object constructors."""

load(
    "@k8s//rbac.authorization.k8s.io/v1",
    "ClusterRole",
    "ClusterRoleBinding",
    "Role",
    "RoleBinding",
)

# The chart joins these with ":" (`<name>:leaderelection`), which Kubernetes
# allows for RBAC objects (their names are path segments).
RBAC_NAME_SEPARATOR = ":"

RBAC_API_GROUP = "rbac.authorization.k8s.io"

READ = ["get", "list", "watch"]

def rbac_name(base, suffix):
    return base + RBAC_NAME_SEPARATOR + suffix

def aggregate_to(*roles):
    """Labels that aggregate a ClusterRole into built-in roles (view, edit, ...)."""
    return {"%s/aggregate-to-%s" % (RBAC_API_GROUP, role): "true" for role in roles}

def rule(groups, resources, verbs, names = None):
    return {
        "apiGroups": groups,
        "resources": resources,
        "verbs": verbs,
        "resourceNames": names or None,
    }

def _subjects(ctx, sa_name):
    return [
        {
            "kind": "ServiceAccount",
            "name": sa_name,
            "namespace": ctx.release.namespace,
        },
    ]

def cluster_role(name, labels, rules):
    return ClusterRole(metadata = {"name": name, "labels": labels}, rules = rules)

def cluster_role_binding(ctx, name, labels, role, sa_name):
    return ClusterRoleBinding(
        metadata = {"name": name, "labels": labels},
        roleRef = {"apiGroup": RBAC_API_GROUP, "kind": "ClusterRole", "name": role},
        subjects = _subjects(ctx, sa_name),
    )

def cluster_role_and_binding(ctx, name, labels, rules, sa_name):
    """A ClusterRole and a ClusterRoleBinding of the same name to sa_name."""
    return [
        cluster_role(name, labels, rules),
        cluster_role_binding(ctx, name, labels, name, sa_name),
    ]

def role_and_binding(
        ctx,
        name,
        labels,
        rules,
        sa_name,
        namespace = None,
        annotations = None):
    """A Role and a RoleBinding of the same name to sa_name, in namespace
    (default: the release namespace)."""
    metadata = {
        "name": name,
        "namespace": namespace,
        "labels": labels,
        "annotations": annotations,
    }
    return [
        Role(metadata = dict(metadata), rules = rules),
        RoleBinding(
            metadata = dict(metadata),
            roleRef = {"apiGroup": RBAC_API_GROUP, "kind": "Role", "name": name},
            subjects = _subjects(ctx, sa_name),
        ),
    ]

def leader_election(ctx, name, labels, lease_names, sa_name, namespace):
    """The Role and RoleBinding for leader-election Leases in namespace."""
    rules = [
        rule(
            ["coordination.k8s.io"],
            ["leases"],
            ["get", "update", "patch"],
            names = lease_names,
        ),
        rule(["coordination.k8s.io"], ["leases"], ["create"]),
    ]
    return role_and_binding(
        ctx,
        rbac_name(name, "leaderelection"),
        labels,
        rules,
        sa_name,
        namespace = namespace,
    )
