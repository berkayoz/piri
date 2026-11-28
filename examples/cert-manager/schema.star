"""Values schema, mirroring the cert-manager Helm chart (v1.21.3) value names.

Components (controller at the top level, webhook, cainjector, startupapicheck)
share most pod-level fields, so they are built by the helpers below.
"""

load("@std//schema", "s")

def _image(name):
    return s.object(
        doc = "Image of the component. Built from `imageRegistry`/`imageNamespace`/`name` unless `repository` is set.",
        name = s.string(default = name, doc = "Image name, prefixed with `imageRegistry` and `imageNamespace`."),
        repository = s.string(default = "", doc = "Full image repository. Overrides `imageRegistry`, `imageNamespace` and `name`."),
        tag = s.string(optional = True, doc = "Image tag. Unset means the package appVersion."),
        digest = s.string(optional = True, pattern = "^sha256:[0-9a-f]{64}$", doc = "Image digest. With `tag`, the reference is `repo:tag@digest`."),
        pullPolicy = s.enum("Always", "IfNotPresent", "Never", default = "IfNotPresent"),
    )

def _service_account(component, annotations = {}):
    return s.object(
        doc = "ServiceAccount of the %s." % component,
        create = s.bool(default = True, doc = "Create the ServiceAccount."),
        name = s.string(optional = True, doc = "ServiceAccount name. Unset means the component's full name (or `default` when `create` is false)."),
        annotations = s.map(s.string(), default = annotations),
        labels = s.map(s.string(), default = {}),
        automountServiceAccountToken = s.bool(default = True),
    )

def _pod_security_context():
    return s.k8s("core/v1", "PodSecurityContext", default = {
        "runAsNonRoot": True,
        "seccompProfile": {"type": "RuntimeDefault"},
    }, doc = "Pod security context.")

def _container_security_context():
    return s.k8s("core/v1", "SecurityContext", default = {
        "allowPrivilegeEscalation": False,
        "capabilities": {"drop": ["ALL"]},
        "readOnlyRootFilesystem": True,
    }, doc = "Container security context.")

def _pdb(component):
    return s.object(
        doc = "PodDisruptionBudget for the %s. With neither `minAvailable` nor `maxUnavailable`, `minAvailable` is 1." % component,
        enabled = s.bool(default = False),
        minAvailable = s.one_of(s.int(minimum = 0), s.string(pattern = "^[0-9]+%$"), optional = True),
        maxUnavailable = s.one_of(s.int(minimum = 0), s.string(pattern = "^[0-9]+%$"), optional = True),
        unhealthyPodEvictionPolicy = s.enum("IfHealthyBudget", "AlwaysAllow", optional = True),
    )

def _network_policy(ingress_ports):
    return s.object(
        doc = "NetworkPolicies allowing the listed ingress and egress (an incorrect policy drops traffic).",
        enabled = s.bool(default = False),
        ingress = s.list(s.k8s("networking.k8s.io/v1", "NetworkPolicyIngressRule"), default = [{
            "ports": [{"port": p, "protocol": "TCP"} for p in ingress_ports],
        }]),
        egress = s.list(s.k8s("networking.k8s.io/v1", "NetworkPolicyEgressRule"), default = [{
            "ports": [
                {"port": 80, "protocol": "TCP"},
                {"port": 443, "protocol": "TCP"},
                {"port": 53, "protocol": "TCP"},
                {"port": 53, "protocol": "UDP"},
                {"port": 6443, "protocol": "TCP"},
            ],
        }]),
    )

def _pod_fields(image_name, component):
    """Fields every long-running component has."""
    return dict(
        replicaCount = s.int(default = 1, minimum = 0, doc = "Number of %s replicas." % component),
        strategy = s.k8s("apps/v1", "DeploymentStrategy", default = {}, doc = "Deployment update strategy."),
        image = _image(image_name),
        serviceAccount = _service_account(component),
        automountServiceAccountToken = s.bool(optional = True, doc = "Pod-level automountServiceAccountToken (unset: not rendered)."),
        config = s.map(s.any(), default = {}, doc = "Component configuration file (`--config`), rendered into a ConfigMap. `apiVersion`/`kind` are filled in."),
        featureGates = s.string(default = "", doc = "Comma-separated `--feature-gates`."),
        extraArgs = s.list(s.string(), default = [], doc = "Extra command-line arguments."),
        extraEnv = s.list(s.k8s("core/v1", "EnvVar"), default = []),
        resources = s.k8s("core/v1", "ResourceRequirements", default = {}, doc = "Container resources. Empty, as in the chart."),
        securityContext = _pod_security_context(),
        containerSecurityContext = _container_security_context(),
        volumes = s.list(s.k8s("core/v1", "Volume"), default = []),
        volumeMounts = s.list(s.k8s("core/v1", "VolumeMount"), default = []),
        deploymentAnnotations = s.map(s.string(), default = {}),
        podAnnotations = s.map(s.string(), default = {}),
        podLabels = s.map(s.string(), default = {}),
        serviceAnnotations = s.map(s.string(), default = {}),
        serviceLabels = s.map(s.string(), default = {}),
        nodeSelector = s.map(s.string(), default = {"kubernetes.io/os": "linux"}, doc = "Merged with `global.nodeSelector`; global keys win, as in the chart."),
        affinity = s.k8s("core/v1", "Affinity", default = {}),
        tolerations = s.list(s.k8s("core/v1", "Toleration"), default = []),
        topologySpreadConstraints = s.list(s.k8s("core/v1", "TopologySpreadConstraint"), default = []),
        runtimeClassName = s.string(default = "", doc = "Overrides `global.runtimeClassName`."),
        enableServiceLinks = s.bool(default = False),
        podDisruptionBudget = _pdb(component),
    )

_leader_election_timing = dict(
    leaseDuration = s.string(format = "duration", optional = True, doc = "`--leader-election-lease-duration`."),
    renewDeadline = s.string(format = "duration", optional = True, doc = "`--leader-election-renew-deadline`."),
    retryPeriod = s.string(format = "duration", optional = True, doc = "`--leader-election-retry-period`."),
)

_controller = _pod_fields("cert-manager-controller", "controller")
_controller.update(
    clusterResourceNamespace = s.string(default = "", doc = "Namespace for ClusterIssuer secrets. Empty means the release namespace."),
    maxConcurrentChallenges = s.int(default = 60, minimum = 0),
    enableCertificateOwnerRef = s.bool(default = False, doc = "Delete a Certificate's Secret when the Certificate is deleted."),
    dns01RecursiveNameservers = s.string(default = "", doc = "Comma-separated `host:port` (or DoH URLs) for DNS01 self-checks."),
    dns01RecursiveNameserversOnly = s.bool(default = False),
    disableAutoApproval = s.bool(default = False, doc = "Disable the built-in CertificateRequest approver."),
    approveSignerNames = s.list(s.string(), default = [
        "issuers.cert-manager.io/*",
        "clusterissuers.cert-manager.io/*",
    ], doc = "Signer names the built-in approver may approve."),
    extraContainers = s.list(s.k8s("core/v1", "Container"), default = []),
    serviceIPFamilyPolicy = s.enum("SingleStack", "PreferDualStack", "RequireDualStack", optional = True),
    serviceIPFamilies = s.list(s.enum("IPv4", "IPv6"), default = []),
    podDnsPolicy = s.enum("ClusterFirst", "ClusterFirstWithHostNet", "Default", "None", optional = True),
    podDnsConfig = s.k8s("core/v1", "PodDNSConfig", optional = True),
    hostAliases = s.list(s.k8s("core/v1", "HostAlias"), default = []),
    http_proxy = s.string(optional = True, doc = "HTTP_PROXY for the controller."),
    https_proxy = s.string(optional = True, doc = "HTTPS_PROXY for the controller."),
    no_proxy = s.string(optional = True, doc = "NO_PROXY for the controller."),
    ingressShim = s.object(
        defaultIssuerName = s.string(optional = True),
        defaultIssuerKind = s.string(optional = True),
        defaultIssuerGroup = s.string(optional = True),
    ),
    livenessProbe = s.object(
        enabled = s.bool(default = True),
        initialDelaySeconds = s.int(default = 10, minimum = 0),
        periodSeconds = s.int(default = 10, minimum = 1),
        timeoutSeconds = s.int(default = 15, minimum = 1),
        successThreshold = s.int(default = 1, minimum = 1),
        failureThreshold = s.int(default = 8, minimum = 1),
    ),
    networkPolicy = _network_policy(["http-metrics", "http-healthz"]),
)

def _probe(initial_delay, period):
    return s.object(
        initialDelaySeconds = s.int(default = initial_delay, minimum = 0),
        periodSeconds = s.int(default = period, minimum = 1),
        timeoutSeconds = s.int(default = 1, minimum = 1),
        successThreshold = s.int(default = 1, minimum = 1),
        failureThreshold = s.int(default = 3, minimum = 1),
    )

_webhook = _pod_fields("cert-manager-webhook", "webhook")
_webhook.update(
    timeoutSeconds = s.int(default = 30, minimum = 1, maximum = 30, doc = "Webhook timeout used by the API server."),
    securePort = s.int(default = 10250, minimum = 1, maximum = 65535, doc = "HTTPS port of the webhook (unless `config.securePort` is set)."),
    hostNetwork = s.bool(default = False, doc = "Run the webhook in the host network (e.g. for custom CNIs on EKS)."),
    serviceType = s.enum("ClusterIP", "NodePort", "LoadBalancer", default = "ClusterIP"),
    loadBalancerIP = s.string(optional = True),
    serviceIPFamilyPolicy = s.enum("SingleStack", "PreferDualStack", "RequireDualStack", optional = True),
    serviceIPFamilies = s.list(s.enum("IPv4", "IPv6"), default = []),
    url = s.object(
        doc = "Reach the webhook by URL instead of the Service.",
        host = s.string(optional = True, format = "hostname"),
    ),
    validatingWebhookConfiguration = s.object(
        namespaceSelector = s.k8s("meta/v1", "LabelSelector", default = {
            "matchExpressions": [{
                "key": "cert-manager.io/disable-validation",
                "operator": "NotIn",
                "values": ["true"],
            }],
        }),
    ),
    mutatingWebhookConfiguration = s.object(
        namespaceSelector = s.k8s("meta/v1", "LabelSelector", default = {}),
    ),
    validatingWebhookConfigurationAnnotations = s.map(s.string(), default = {}),
    mutatingWebhookConfigurationAnnotations = s.map(s.string(), default = {}),
    livenessProbe = _probe(60, 10),
    readinessProbe = _probe(5, 5),
    enableClientVerification = s.bool(default = False, doc = "Verify API server client certificates."),
    clientCAFile = s.string(default = "", doc = "`--client-ca-path`."),
    apiserverClientCertSubjects = s.string(default = "", doc = "`--client-subject-names`."),
    networkPolicy = _network_policy(["https", "healthcheck", "http-metrics"]),
)

_cainjector = _pod_fields("cert-manager-cainjector", "cainjector")
_cainjector.update(
    enabled = s.bool(default = True, doc = "Deploy the CA injector (needed by the webhook unless you inject the CA yourself)."),
    networkPolicy = _network_policy(["http-metrics"]),
)

# The controller's fields are at the top level, as in the chart. `global` is
# a reserved word in Starlark, so the remaining top-level fields are passed as
# a dict; package code reads it with getattr(v, "global").
_top = dict(_controller)
_top.update({
    "global": s.object(
        imagePullSecrets = s.list(s.k8s("core/v1", "LocalObjectReference"), default = [], doc = "Pull secrets, set on the ServiceAccounts (or pods when a ServiceAccount isn't created)."),
        nodeSelector = s.map(s.string(), default = {}, doc = "Node selector for every component; wins over the component's."),
        commonLabels = s.map(s.string(), default = {}, doc = "Labels added to every object and pod (and as ACME solver labels)."),
        priorityClassName = s.string(default = ""),
        runtimeClassName = s.string(default = ""),
        revisionHistoryLimit = s.int(optional = True, minimum = 0),
        hostUsers = s.bool(optional = True, doc = "Pod `hostUsers` (user namespaces)."),
        rbac = s.object(
            create = s.bool(default = True, doc = "Create RBAC objects."),
            aggregateClusterRoles = s.bool(default = True, doc = "Aggregate the view/edit ClusterRoles into the built-in roles."),
        ),
        logLevel = s.int(default = 2, minimum = 0, maximum = 6, doc = "`--v` for every component."),
        leaderElection = s.object(
            namespace = s.string(default = "kube-system", format = "dns-label", doc = "Namespace of the leader-election Leases and Roles (outside the release namespace by default)."),
            **_leader_election_timing
        ),
    ),
    "installCRDs": s.bool(default = False, deprecated = "use crds.enabled and crds.keep", doc = "Deprecated: use `crds.enabled`."),
    "crds": s.object(
        enabled = s.bool(default = False, doc = "Install the cert-manager CRDs (in the `crds` phase)."),
        keep = s.bool(default = True, doc = "Never prune the CRDs (`piri.dev/prune: \"false\"`), even with `--prune-crds`."),
    ),
    "fullnameOverride": s.string(optional = True, format = "dns-label", max_len = 52, doc = "Base name of every object instead of `<release>-cert-manager`."),
    "imageRegistry": s.string(default = "quay.io", doc = "Registry of every image."),
    "imageNamespace": s.string(default = "jetstack", doc = "Repository namespace of every image."),
    "acmesolver": s.object(
        image = _image("cert-manager-acmesolver"),
        runtimeClassName = s.string(default = ""),
    ),
    "prometheus": s.object(
        enabled = s.bool(default = True, doc = "Expose metrics (metrics Services, scrape annotations when no ServiceMonitor)."),
        servicemonitor = s.object(
            enabled = s.bool(default = False, doc = "Create a ServiceMonitor (only when the cluster serves monitoring.coreos.com/v1)."),
            namespace = s.string(optional = True, format = "dns-label", doc = "Namespace of the ServiceMonitor. Unset means the release namespace."),
            prometheusInstance = s.string(default = "default", doc = "Value of the `prometheus` label."),
            path = s.string(default = "/metrics"),
            targetPort = s.string(default = "http-metrics"),
            interval = s.string(default = "60s", format = "duration"),
            scrapeTimeout = s.string(default = "30s", format = "duration"),
            labels = s.map(s.string(), default = {}),
            annotations = s.map(s.string(), default = {}),
            honorLabels = s.bool(default = False),
        ),
    ),
    "webhook": s.object(**_webhook),
    "cainjector": s.object(**_cainjector),
    "startupapicheck": s.object(
        enabled = s.bool(default = True, doc = "Run the startupapicheck Job in the `startupapicheck` phase after install."),
        image = _image("cert-manager-startupapicheck"),
        timeout = s.string(default = "1m", format = "duration", doc = "How long the check waits for the API (`--wait`)."),
        backoffLimit = s.int(default = 4, minimum = 0),
        ttlSecondsAfterFinished = s.int(optional = True, minimum = 0),
        jobAnnotations = s.map(s.string(), default = {}, doc = "Job annotations. The chart's helm.sh/hook defaults are replaced by the phase."),
        podAnnotations = s.map(s.string(), default = {}),
        podLabels = s.map(s.string(), default = {}),
        extraArgs = s.list(s.string(), default = ["-v"]),
        extraEnv = s.list(s.k8s("core/v1", "EnvVar"), default = []),
        resources = s.k8s("core/v1", "ResourceRequirements", default = {}),
        securityContext = _pod_security_context(),
        containerSecurityContext = _container_security_context(),
        nodeSelector = s.map(s.string(), default = {"kubernetes.io/os": "linux"}),
        affinity = s.k8s("core/v1", "Affinity", default = {}),
        tolerations = s.list(s.k8s("core/v1", "Toleration"), default = []),
        runtimeClassName = s.string(default = ""),
        automountServiceAccountToken = s.bool(optional = True),
        enableServiceLinks = s.bool(default = False),
        volumes = s.list(s.k8s("core/v1", "Volume"), default = []),
        volumeMounts = s.list(s.k8s("core/v1", "VolumeMount"), default = []),
        rbac = s.object(annotations = s.map(s.string(), default = {})),
        serviceAccount = _service_account("startupapicheck"),
    ),
})

schema = s.object(**_top)

def _pdb_errors(path, component):
    pdb = component.podDisruptionBudget
    if pdb.enabled and pdb.minAvailable != None and pdb.maxUnavailable != None:
        return [s.error(path + ".podDisruptionBudget", "set minAvailable or maxUnavailable, not both")]
    return []

def validate(v):
    errors = []
    if v.installCRDs and v.crds.enabled:
        errors.append(s.error(".installCRDs", "the deprecated installCRDs cannot be enabled at the same time as its replacement crds.enabled"))
    if v.installCRDs and not v.crds.keep:
        errors.append(s.error(".crds.keep", "crds.keep is not compatible with installCRDs; use crds.enabled and crds.keep instead"))
    errors.extend(_pdb_errors("", v))
    errors.extend(_pdb_errors(".webhook", v.webhook))
    errors.extend(_pdb_errors(".cainjector", v.cainjector))
    for path, img in [
        (".image", v.image),
        (".webhook.image", v.webhook.image),
        (".cainjector.image", v.cainjector.image),
        (".startupapicheck.image", v.startupapicheck.image),
        (".acmesolver.image", v.acmesolver.image),
    ]:
        if not img.repository and not img.name:
            errors.append(s.error(path + ".name", "must be set when repository is empty"))
    if v.webhook.hostNetwork and v.webhook.securePort == 10250:
        errors.append(s.error(".webhook.securePort", "10250 is the kubelet port; pick another port when webhook.hostNetwork is true"))
    return errors
