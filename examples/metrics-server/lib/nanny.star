"""The addon-resizer (pod_nanny) sidecar: its container, ConfigMap and RBAC.

The sidecar patches the Deployment's resources as the cluster grows.
"""

load("@k8s//core/v1", "ConfigMap", "Container")
load(
    "@k8s//rbac.authorization.k8s.io/v1",
    "ClusterRole",
    "ClusterRoleBinding",
    "Role",
    "RoleBinding",
)
load("@std//images", image_ref = "format")
load("//lib/meta.star", "CONTAINER_NAME", "fullname", "metadata", "rbac_name")
load("//lib/rbac.star", "role_ref", "subjects")

_VOLUME_NAME = "nanny-config-volume"
_CONFIG_DIR = "/etc/config"

def _nanny_name(ctx: Ctx) -> str:
    return fullname(ctx) + "-nanny"

def _config_map_name(ctx: Ctx) -> str:
    return _nanny_name(ctx) + "-config"

def nanny_volume(ctx: Ctx) -> dict[str, Any]:
    return {"name": _VOLUME_NAME, "configMap": {"name": _config_map_name(ctx)}}

def nanny_container(ctx: Ctx) -> Container:
    addon_resizer = ctx.values.addonResizer
    image = addon_resizer.image
    return Container(
        name = CONTAINER_NAME + "-nanny",
        image = image_ref(image.repository, tag = image.tag),
        env = [
            {
                "name": "MY_POD_NAME",
                "valueFrom": {"fieldRef": {"fieldPath": "metadata.name"}},
            },
            {
                "name": "MY_POD_NAMESPACE",
                "valueFrom": {"fieldRef": {"fieldPath": "metadata.namespace"}},
            },
        ],
        command = [
            "/pod_nanny",
            "--config-dir=" + _CONFIG_DIR,
            "--deployment=" + fullname(ctx),
            "--container=" + CONTAINER_NAME,
            "--threshold=%d" % addon_resizer.nanny.threshold,
            "--poll-period=%d" % addon_resizer.nanny.pollPeriod,
            "--estimator=exponential",
            "--minClusterSize=%d" % addon_resizer.nanny.minClusterSize,
            "--use-metrics=true",
        ],
        resources = addon_resizer.resources,
        securityContext = addon_resizer.securityContext,
        volumeMounts = [{"name": _VOLUME_NAME, "mountPath": _CONFIG_DIR}],
    )

def nanny(ctx: Ctx) -> list[Any]:
    """The nanny's ConfigMap, plus its RBAC when rbac.create is set."""
    nanny_values = ctx.values.addonResizer.nanny
    nanny_config = [
        "apiVersion: nannyconfig/v1alpha1",
        "kind: NannyConfiguration",
        "baseCPU: " + nanny_values.cpu,
        "cpuPerNode: " + nanny_values.extraCpu,
        "baseMemory: " + nanny_values.memory,
        "memoryPerNode: " + nanny_values.extraMemory,
    ]
    config = ConfigMap(
        metadata = metadata(ctx, _config_map_name(ctx)),
        data = {"NannyConfiguration": "\n".join(nanny_config)},
    )
    if not ctx.values.rbac.create:
        return [config]

    role = rbac_name("system", _nanny_name(ctx))
    return [
        config,
        ClusterRole(
            metadata = metadata(ctx, role),
            rules = [{"nonResourceURLs": ["/metrics"], "verbs": ["get"]}],
        ),
        ClusterRoleBinding(
            metadata = metadata(ctx, role),
            roleRef = role_ref("ClusterRole", role),
            subjects = subjects(ctx),
        ),
        Role(
            metadata = metadata(ctx, role),
            rules = [
                {
                    "apiGroups": [""],
                    "resources": ["pods"],
                    "verbs": ["get"],
                },
                {
                    "apiGroups": ["apps"],
                    "resources": ["deployments"],
                    "resourceNames": [fullname(ctx)],
                    "verbs": ["get", "patch"],
                },
            ],
        ),
        RoleBinding(
            metadata = metadata(ctx, _nanny_name(ctx)),
            roleRef = role_ref("Role", role),
            subjects = subjects(ctx),
        ),
    ]
