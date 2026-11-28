"""The addon-resizer (pod_nanny) sidecar, which patches the Deployment's resources as the cluster grows."""

load("@k8s//core/v1", "ConfigMap", "Container")
load("@k8s//rbac.authorization.k8s.io/v1", "ClusterRole", "ClusterRoleBinding", "Role", "RoleBinding")
load("@std//images", image_ref = "format")
load("//lib/meta.star", "fullname", "metadata", "rbac_name", "service_account_name")

def _config_map_name(ctx):
    return fullname(ctx) + "-nanny-config"

def _role_name(ctx):
    return rbac_name("system", fullname(ctx) + "-nanny")

def nanny_volume(ctx):
    return {"name": "nanny-config-volume", "configMap": {"name": _config_map_name(ctx)}}

def nanny_container(ctx):
    r = ctx.values.addonResizer
    return Container(
        name = "metrics-server-nanny",
        image = image_ref(r.image.repository, tag = r.image.tag),
        securityContext = r.securityContext,
        env = [
            {"name": "MY_POD_NAME", "valueFrom": {"fieldRef": {"fieldPath": "metadata.name"}}},
            {"name": "MY_POD_NAMESPACE", "valueFrom": {"fieldRef": {"fieldPath": "metadata.namespace"}}},
        ],
        command = [
            "/pod_nanny",
            "--config-dir=/etc/config",
            "--deployment=" + fullname(ctx),
            "--container=metrics-server",
            "--threshold=%d" % r.nanny.threshold,
            "--poll-period=%d" % r.nanny.pollPeriod,
            "--estimator=exponential",
            "--minClusterSize=%d" % r.nanny.minClusterSize,
            "--use-metrics=true",
        ],
        volumeMounts = [{"name": "nanny-config-volume", "mountPath": "/etc/config"}],
        resources = r.resources,
    )

def nanny(ctx):
    """The nanny's ConfigMap, plus its RBAC when rbac.create is set."""
    n = ctx.values.addonResizer.nanny
    config = ConfigMap(
        metadata = metadata(ctx, _config_map_name(ctx)),
        data = {"NannyConfiguration": "\n".join([
            "apiVersion: nannyconfig/v1alpha1",
            "kind: NannyConfiguration",
            "baseCPU: " + n.cpu,
            "cpuPerNode: " + n.extraCpu,
            "baseMemory: " + n.memory,
            "memoryPerNode: " + n.extraMemory,
        ])},
    )
    if not ctx.values.rbac.create:
        return [config]

    role = _role_name(ctx)
    subjects = [{"kind": "ServiceAccount", "name": service_account_name(ctx), "namespace": ctx.release.namespace}]
    return [
        config,
        ClusterRole(
            metadata = metadata(ctx, role),
            rules = [{"nonResourceURLs": ["/metrics"], "verbs": ["get"]}],
        ),
        ClusterRoleBinding(
            metadata = metadata(ctx, role),
            roleRef = {"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": role},
            subjects = subjects,
        ),
        Role(
            metadata = metadata(ctx, role),
            rules = [
                {"apiGroups": [""], "resources": ["pods"], "verbs": ["get"]},
                {"apiGroups": ["apps"], "resources": ["deployments"], "resourceNames": [fullname(ctx)], "verbs": ["get", "patch"]},
            ],
        ),
        RoleBinding(
            metadata = metadata(ctx, fullname(ctx) + "-nanny"),
            roleRef = {"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": role},
            subjects = subjects,
        ),
    ]
