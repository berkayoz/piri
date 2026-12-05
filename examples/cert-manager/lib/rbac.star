"""RBAC object constructors."""

load("@k8s//meta/v1", "ObjectMetaDict")
load(
    "@k8s//rbac.authorization.k8s.io/v1",
    "ClusterRole",
    "ClusterRoleBinding",
    "Role",
    "RoleBinding",
    "Subject",
    "SubjectDict",
)

# The chart joins these with ":" (`<name>:leaderelection`), which Kubernetes
# allows for RBAC objects (their names are path segments).
RBAC_NAME_SEPARATOR = ":"

RBAC_API_GROUP = "rbac.authorization.k8s.io"

READ = ["get", "list", "watch"]

def rbac_name(base: str, suffix: str) -> str:
    return base + RBAC_NAME_SEPARATOR + suffix

def aggregate_to(*roles: str) -> dict[str, str]:
    """Labels that aggregate a ClusterRole into built-in roles (view, edit, ...)."""
    return {"%s/aggregate-to-%s" % (RBAC_API_GROUP, role): "true" for role in roles}

def rule(
        groups: list[str],
        resources: list[str],
        verbs: list[str],
        names: list[str] | None = None) -> dict[str, Any]:
    return {
        "apiGroups": groups,
        "resources": resources,
        "verbs": verbs,
        "resourceNames": names or None,
    }

def _subjects(ctx: Ctx, sa_name: str) -> list[Subject]:
    return [
        Subject(
            kind = "ServiceAccount",
            name = sa_name,
            namespace = ctx.release.namespace,
        ),
    ]

def cluster_role(name: str, labels: dict[str, str], rules: list[Any]) -> ClusterRole:
    return ClusterRole(metadata = {"name": name, "labels": labels}, rules = rules)

def cluster_role_binding(
        ctx: Ctx,
        name: str,
        labels: dict[str, str],
        role: str,
        sa_name: str) -> ClusterRoleBinding:
    return ClusterRoleBinding(
        metadata = {"name": name, "labels": labels},
        roleRef = {"apiGroup": RBAC_API_GROUP, "kind": "ClusterRole", "name": role},
        subjects = _subjects(ctx, sa_name),
    )

def cluster_role_and_binding(
        ctx: Ctx,
        name: str,
        labels: dict[str, str],
        rules: list[Any],
        sa_name: str) -> list[Any]:
    """A ClusterRole and a ClusterRoleBinding of the same name to sa_name."""
    return [
        cluster_role(name, labels, rules),
        cluster_role_binding(ctx, name, labels, name, sa_name),
    ]

def role_and_binding(
        ctx: Ctx,
        name: str,
        labels: dict[str, str],
        rules: list[Any],
        sa_name: str,
        namespace: str | None = None,
        annotations: Mapping[str, str] | None = None) -> list[Any]:
    """A Role and a RoleBinding of the same name to sa_name, in namespace
    (default: the release namespace)."""
    metadata: ObjectMetaDict = {
        "name": name,
        "namespace": namespace,
        "labels": labels,
        "annotations": annotations,
    }
    return [
        Role(metadata = metadata, rules = rules),
        RoleBinding(
            metadata = metadata,
            roleRef = {"apiGroup": RBAC_API_GROUP, "kind": "Role", "name": name},
            subjects = _subjects(ctx, sa_name),
        ),
    ]

def leader_election(
        ctx: Ctx,
        name: str,
        labels: dict[str, str],
        lease_names: list[str],
        sa_name: str,
        namespace: str) -> list[Any]:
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
