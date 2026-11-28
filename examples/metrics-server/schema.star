load("@std//schema", "s")

# Flags the package assembles from typed values. Setting them through `args`
# too would pass them twice, so validate() rejects that.
MANAGED_FLAGS = {
    "--secure-port": ".containerPort",
    "--cert-dir": "(fixed: /tmp, the tmp volume)",
    "--kubelet-preferred-address-types": ".kubelet.preferredAddressTypes",
    "--kubelet-use-node-status-port": ".kubelet.useNodeStatusPort",
    "--kubelet-insecure-tls": ".kubelet.insecureTLS",
    "--metric-resolution": ".metricResolution",
    "--authorization-always-allow-paths": ".metrics.enabled",
    "--tls-cert-file": ".tls.type",
    "--tls-private-key-file": ".tls.type",
}

_RESTRICTED_CONTAINER = {
    "allowPrivilegeEscalation": False,
    "readOnlyRootFilesystem": True,
    "runAsNonRoot": True,
    "runAsUser": 1000,
    "seccompProfile": {"type": "RuntimeDefault"},
    "capabilities": {"drop": ["ALL"]},
}

# Prometheus Operator RelabelConfig (monitoring.coreos.com/v1).
_relabel_config = s.object(
    action = s.enum(
        "replace",
        "Replace",
        "keep",
        "Keep",
        "drop",
        "Drop",
        "hashmod",
        "HashMod",
        "labelmap",
        "LabelMap",
        "labeldrop",
        "LabelDrop",
        "labelkeep",
        "LabelKeep",
        "lowercase",
        "Lowercase",
        "uppercase",
        "Uppercase",
        "keepequal",
        "KeepEqual",
        "dropequal",
        "DropEqual",
        optional = True,
    ),
    modulus = s.int(optional = True, minimum = 0),
    regex = s.string(optional = True),
    replacement = s.string(optional = True),
    separator = s.string(optional = True),
    sourceLabels = s.list(s.string(pattern = "^[a-zA-Z_][a-zA-Z0-9_]*$"), optional = True),
    targetLabel = s.string(optional = True),
)

schema = s.object(
    image = s.object(
        repository = s.string(default = "registry.k8s.io/metrics-server/metrics-server"),
        tag = s.string(default = "", doc = "Image tag. Empty means `v` + the package appVersion."),
        pullPolicy = s.enum("Always", "IfNotPresent", "Never", default = "IfNotPresent"),
    ),
    imagePullSecrets = s.list(s.k8s("core/v1", "LocalObjectReference"), default = []),
    nameOverride = s.string(default = "", max_len = 63, doc = "Replaces the package name in object names and the `app.kubernetes.io/name` label."),
    fullnameOverride = s.string(default = "", max_len = 63, doc = "Replaces the full object name (`<release>-metrics-server`)."),
    serviceAccount = s.object(
        create = s.bool(default = True),
        annotations = s.map(s.string(), default = {}),
        name = s.string(default = "", doc = "Defaults to the full name when `create` is true, `default` otherwise."),
        secrets = s.list(s.k8s("core/v1", "ObjectReference"), default = [], doc = "Secrets mountable by the ServiceAccount."),
    ),
    rbac = s.object(
        create = s.bool(default = True, doc = "Create the ClusterRoles, ClusterRoleBindings and the kube-system RoleBinding."),
    ),
    apiService = s.object(
        create = s.bool(default = True, doc = "Register `v1beta1.metrics.k8s.io`. Without it, HPA and `kubectl top` don't see this metrics-server."),
        annotations = s.map(s.string(), default = {}),
        insecureSkipTLSVerify = s.bool(default = True, doc = "Don't verify the serving certificate. Must be false when `caBundle` is set or cert-manager injects one."),
        caBundle = s.string(default = "", doc = "PEM CA bundle that signed the serving certificate (not base64-encoded; the package encodes it)."),
    ),
    commonLabels = s.map(s.string(), default = {}, doc = "Labels added to every object's metadata (not to the pod template)."),
    podLabels = s.map(s.string(), default = {}),
    podAnnotations = s.map(s.string(), default = {}),
    deploymentAnnotations = s.map(s.string(), default = {}),
    podSecurityContext = s.k8s("core/v1", "PodSecurityContext", default = {}),
    hostUsers = s.bool(optional = True, doc = "Set `hostUsers` on the pod. `false` runs it in a user namespace."),
    securityContext = s.k8s("core/v1", "SecurityContext", default = _RESTRICTED_CONTAINER),
    priorityClassName = s.string(default = "system-cluster-critical", doc = "Empty means none."),
    containerPort = s.int(default = 10250, minimum = 1, maximum = 65535, doc = "Port metrics-server serves on (`--secure-port`)."),
    hostNetwork = s.object(
        enabled = s.bool(default = False, doc = "Run in the host network, for overlays the API server can't reach (e.g. Weave on EKS). Needs a `containerPort` other than the kubelet's 10250."),
    ),
    replicas = s.int(default = 1, minimum = 0),
    revisionHistoryLimit = s.int(optional = True, minimum = 0),
    updateStrategy = s.k8s("apps/v1", "DeploymentStrategy", default = {}),
    podDisruptionBudget = s.object(
        enabled = s.bool(default = False),
        minAvailable = s.one_of(s.int(minimum = 0), s.string(pattern = "^[0-9]+%$"), optional = True),
        maxUnavailable = s.one_of(s.int(minimum = 0), s.string(pattern = "^[0-9]+%$"), optional = True),
        unhealthyPodEvictionPolicy = s.enum("IfHealthyBudget", "AlwaysAllow", optional = True),
    ),
    kubelet = s.object(
        preferredAddressTypes = s.list(
            s.enum("Hostname", "InternalDNS", "InternalIP", "ExternalDNS", "ExternalIP"),
            default = ["InternalIP", "ExternalIP", "Hostname"],
            min_items = 1,
            unique = True,
            doc = "Node address types to reach kubelets with, in order (`--kubelet-preferred-address-types`).",
        ),
        useNodeStatusPort = s.bool(default = True, doc = "Use the kubelet port from the Node status (`--kubelet-use-node-status-port`)."),
        insecureTLS = s.bool(default = False, doc = "Don't verify kubelet serving certificates (`--kubelet-insecure-tls`). For test clusters such as kind."),
    ),
    metricResolution = s.string(default = "15s", format = "duration", doc = "Scrape interval (`--metric-resolution`); at least 10s."),
    args = s.list(s.string(), default = [], doc = "Extra metrics-server flags, after the ones the package sets."),
    livenessProbe = s.k8s("core/v1", "Probe", default = {
        "httpGet": {"path": "/livez", "port": "https", "scheme": "HTTPS"},
        "initialDelaySeconds": 0,
        "periodSeconds": 10,
        "failureThreshold": 3,
    }),
    readinessProbe = s.k8s("core/v1", "Probe", default = {
        "httpGet": {"path": "/readyz", "port": "https", "scheme": "HTTPS"},
        "initialDelaySeconds": 20,
        "periodSeconds": 10,
        "failureThreshold": 3,
    }),
    service = s.object(
        type = s.enum("ClusterIP", "NodePort", "LoadBalancer", default = "ClusterIP"),
        port = s.int(default = 443, minimum = 1, maximum = 65535),
        annotations = s.map(s.string(), default = {}),
        labels = s.map(s.string(), default = {}, doc = "E.g. `kubernetes.io/cluster-service: \"true\"` to show up in `kubectl cluster-info`."),
    ),
    addonResizer = s.object(
        enabled = s.bool(default = False, doc = "Add the addon-resizer (pod_nanny) sidecar, which scales metrics-server's resources with the cluster size."),
        image = s.object(
            repository = s.string(default = "registry.k8s.io/autoscaling/addon-resizer"),
            tag = s.string(default = "1.8.23", min_len = 1),
        ),
        securityContext = s.k8s("core/v1", "SecurityContext", default = _RESTRICTED_CONTAINER),
        resources = s.k8s("core/v1", "ResourceRequirements", default = {
            "requests": {"cpu": "40m", "memory": "25Mi"},
            "limits": {"cpu": "40m", "memory": "25Mi"},
        }),
        nanny = s.object(
            cpu = s.string(default = "0m", format = "quantity", doc = "Base CPU."),
            extraCpu = s.string(default = "1m", format = "quantity", doc = "CPU per node."),
            memory = s.string(default = "0Mi", format = "quantity", doc = "Base memory."),
            extraMemory = s.string(default = "2Mi", format = "quantity", doc = "Memory per node."),
            minClusterSize = s.int(default = 100, minimum = 0),
            pollPeriod = s.int(default = 300000, minimum = 1, doc = "Milliseconds."),
            threshold = s.int(default = 5, minimum = 0, maximum = 100, doc = "Percent change before resizing."),
        ),
    ),
    metrics = s.object(
        enabled = s.bool(default = False, doc = "Let unauthenticated clients read `/metrics` (`--authorization-always-allow-paths=/metrics`)."),
    ),
    serviceMonitor = s.object(
        enabled = s.bool(default = False, doc = "Create a Prometheus Operator ServiceMonitor. Needs `metrics.enabled`; rendered only when the cluster serves `monitoring.coreos.com/v1`."),
        additionalLabels = s.map(s.string(), default = {}),
        interval = s.string(default = "1m", format = "duration"),
        scrapeTimeout = s.string(default = "10s", format = "duration"),
        metricRelabelings = s.list(_relabel_config, default = [], doc = "Prometheus Operator RelabelConfigs."),
        relabelings = s.list(_relabel_config, default = [], doc = "Prometheus Operator RelabelConfigs."),
    ),
    resources = s.k8s("core/v1", "ResourceRequirements", default = {
        "requests": {"cpu": "100m", "memory": "200Mi"},
    }, doc = "See https://github.com/kubernetes-sigs/metrics-server#scaling. No memory limit by default (policy PIRI002 warns), as upstream."),
    extraVolumeMounts = s.list(s.k8s("core/v1", "VolumeMount"), default = []),
    extraVolumes = s.list(s.k8s("core/v1", "Volume"), default = []),
    nodeSelector = s.map(s.string(), default = {}),
    tolerations = s.list(s.k8s("core/v1", "Toleration"), default = []),
    affinity = s.k8s("core/v1", "Affinity", default = {}),
    topologySpreadConstraints = s.list(
        s.k8s("core/v1", "TopologySpreadConstraint"),
        default = [],
        doc = "A constraint without `labelSelector` gets the pod's selector labels.",
    ),
    dnsConfig = s.k8s("core/v1", "PodDNSConfig", default = {}),
    schedulerName = s.string(default = ""),
    tmpVolume = s.k8s("core/v1", "Volume", default = {"emptyDir": {}}, doc = "Volume source for /tmp (the cert dir). Its `name` is always `tmp`."),
    tls = s.object(
        type = s.enum(
            "metrics-server",
            "cert-manager",
            "existingSecret",
            default = "metrics-server",
            doc = "`metrics-server`: self-signed certificate generated by metrics-server. `cert-manager`: a cert-manager Certificate. `existingSecret`: a `kubernetes.io/tls` Secret you provide.",
        ),
        clusterDomain = s.string(default = "cluster.local", format = "hostname", doc = "Used in the Certificate's DNS names."),
        certManager = s.object(
            addInjectorAnnotations = s.bool(default = True, doc = "Annotate the APIService so cert-manager's cainjector fills in `caBundle`."),
            existingIssuer = s.object(
                enabled = s.bool(default = False, doc = "Use an existing issuer instead of creating a self-signed Issuer."),
                kind = s.enum("Issuer", "ClusterIssuer", default = "Issuer"),
                name = s.string(default = "my-issuer", min_len = 1),
            ),
            duration = s.string(default = "", doc = "Certificate lifetime, e.g. `2160h`. Empty means cert-manager's default."),
            renewBefore = s.string(default = ""),
            annotations = s.map(s.string(), default = {}),
            labels = s.map(s.string(), default = {}),
        ),
        existingSecret = s.object(
            name = s.string(default = "", doc = "Name of the TLS Secret (`tls.crt`, `tls.key`). Required when `tls.type` is `existingSecret`."),
        ),
    ),
)

def _flag(arg):
    return arg.split("=", 1)[0]

def validate(v):
    errors = []
    for i, a in enumerate(v.args):
        f = _flag(a)
        if f in MANAGED_FLAGS:
            errors.append(s.error(".args[%d]" % i, "%s is set by the package; use %s instead" % (f, MANAGED_FLAGS[f])))

    if duration.parse(v.metricResolution) < 10:
        errors.append(s.error(".metricResolution", "must be at least 10s (metrics-server refuses shorter resolutions)"))

    if v.hostNetwork.enabled and v.containerPort == 10250:
        errors.append(s.error(".containerPort", "10250 is the kubelet's port, so it is taken in the host network; pick another port (e.g. 4443) with hostNetwork.enabled"))

    if v.hostNetwork.enabled and v.hostUsers == False:
        errors.append(s.error(".hostUsers", "a pod in the host network can't use a user namespace (hostUsers: false)"))

    pdb = v.podDisruptionBudget
    if pdb.enabled:
        if pdb.minAvailable != None and pdb.maxUnavailable != None:
            errors.append(s.error(".podDisruptionBudget", "set minAvailable or maxUnavailable, not both"))
        elif pdb.minAvailable == None and pdb.maxUnavailable == None:
            errors.append(s.error(".podDisruptionBudget", "set minAvailable or maxUnavailable when enabled"))

    api = v.apiService
    if api.caBundle and api.insecureSkipTLSVerify:
        errors.append(s.error(".apiService.insecureSkipTLSVerify", "must be false when apiService.caBundle is set (the API server rejects both)"))
    if v.tls.type == "cert-manager" and v.tls.certManager.addInjectorAnnotations:
        if api.caBundle:
            errors.append(s.error(".apiService.caBundle", "cert-manager injects the CA bundle; leave it empty or set tls.certManager.addInjectorAnnotations to false"))
        if api.insecureSkipTLSVerify:
            errors.append(s.error(".apiService.insecureSkipTLSVerify", "must be false when cert-manager injects the CA bundle"))
    if v.tls.type == "existingSecret" and not v.tls.existingSecret.name:
        errors.append(s.error(".tls.existingSecret.name", "required when tls.type is existingSecret"))

    if v.serviceMonitor.enabled and not v.metrics.enabled:
        errors.append(s.error(".serviceMonitor.enabled", "needs metrics.enabled, or Prometheus can't read /metrics"))
    return errors
