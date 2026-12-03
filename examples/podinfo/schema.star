load("@std//schema", "Schema", "s")

_MAX_PORT = 65535

def _port(default: int, doc: str) -> Schema:
    """A port number."""
    return s.int(default = default, minimum = 1, maximum = _MAX_PORT, doc = doc)

def _port_or_off(default: int, doc: str) -> Schema:
    """A port number that may be 0, which turns the port off."""
    return s.int(default = default, minimum = 0, maximum = _MAX_PORT, doc = doc)

def _host_port(doc: str) -> Schema:
    """An optional port on the node."""
    return s.int(optional = True, minimum = 1, maximum = _MAX_PORT, doc = doc)

def _probe_fields(
        initial_delay: int,
        failure_threshold: int,
        success_doc: str = "") -> dict[str, Schema]:
    """The timing fields every probe has."""
    return dict(
        initialDelaySeconds = s.int(default = initial_delay, minimum = 0),
        timeoutSeconds = s.int(default = 5, minimum = 1),
        failureThreshold = s.int(default = failure_threshold, minimum = 1),
        successThreshold = s.int(
            default = 1,
            minimum = 1,
            maximum = 1,
            doc = success_doc,
        ),
        periodSeconds = s.int(default = 10, minimum = 1),
    )

def _probe(doc: str) -> Schema:
    """The liveness or readiness probe."""
    fields = _probe_fields(
        1,
        3,
        success_doc = "Must be 1 for liveness and startup probes.",
    )
    return s.object(doc = doc, **fields)

_int_or_percent = s.one_of(
    s.int(minimum = 0),
    s.string(pattern = "^[0-9]+%$"),
    optional = True,
)

_service = s.object(
    enabled = s.bool(default = True, doc = "Create the Service."),
    annotations = s.map(s.string(), default = {}),
    additionalLabels = s.map(s.string(), default = {}),
    type = s.enum("ClusterIP", "NodePort", "LoadBalancer", default = "ClusterIP"),
    metricsPort = _port_or_off(
        9797,
        "Container port for Prometheus metrics (`--port-metrics`). 0 disables it.",
    ),
    httpPort = _port(9898, "Container HTTP port (`--port`)."),
    externalPort = _port(9898, "Service port for HTTP."),
    grpcPort = _port_or_off(
        9999,
        "gRPC port (`--grpc-port`), on the container and the Service. 0 disables it.",
    ),
    grpcService = s.string(
        default = "podinfo",
        doc = "gRPC service name (`--grpc-service-name`).",
    ),
    nodePort = s.int(
        optional = True,
        minimum = 30000,
        maximum = 32767,
        doc = (
            "Fixed HTTP node port when `type` is `NodePort`. " +
            "Unset lets Kubernetes pick one."
        ),
    ),
    hostPort = _host_port(
        "Bind the HTTP port to the node. " +
        "Adds `NET_BIND_SERVICE` unless `securityContext` is set.",
    ),
    trafficDistribution = s.enum(
        "PreferClose",
        "PreferSameZone",
        "PreferSameNode",
        optional = True,
    ),
    externalTrafficPolicy = s.enum(
        "Cluster",
        "Local",
        optional = True,
        doc = "Only used when `type` is `LoadBalancer`.",
    ),
)

_tls = s.object(
    enabled = s.bool(
        default = False,
        doc = "Serve HTTPS on `tls.port` (`--secure-port`).",
    ),
    secretName = s.string(
        optional = True,
        format = "dns-label",
        doc = "Secret with `tls.crt`/`tls.key`. Unset means `<fullname>-tls`.",
    ),
    certPath = s.string(
        default = "/data/cert",
        pattern = "^/",
        doc = "Where the certificate is mounted (`--cert-path`).",
    ),
    port = _port(9899, "HTTPS port on the container and the Service."),
    hostPort = _host_port("Bind the HTTPS port to the node."),
)

_spiffe = s.object(
    doc = (
        "Serve the TLS port with SPIFFE mTLS " +
        "(needs SPIRE and the SPIFFE CSI driver, and `tls.enabled`)."
    ),
    enabled = s.bool(default = False),
    endpointSocket = s.string(
        default = "unix:///spiffe-workload-api/spire-agent.sock",
        pattern = "^unix:///.+/[^/]+$",
        doc = (
            "SPIFFE Workload API socket. " +
            "Its directory is the CSI volume's mount path."
        ),
    ),
    csiDriver = s.string(
        default = "csi.spiffe.io",
        doc = "CSI driver that mounts the Workload API socket.",
    ),
    authorizedIDs = s.list(
        s.string(pattern = "^spiffe://"),
        default = [],
        doc = (
            "Client SPIFFE IDs allowed to connect. " +
            "Empty allows any ID in podinfo's trust domain."
        ),
    ),
    backendMTLS = s.bool(
        default = False,
        doc = "Call https backends with SPIFFE mTLS.",
    ),
    backendIDs = s.list(
        s.string(pattern = "^spiffe://"),
        default = [],
        doc = "Server SPIFFE IDs accepted from backends. Needs `backendMTLS`.",
    ),
)

_certificate = s.object(
    doc = (
        "cert-manager Certificate for the TLS secret. " +
        "Rendered only when the cluster serves `cert-manager.io/v1/Certificate`."
    ),
    create = s.bool(default = False),
    issuerRef = s.object(
        kind = s.enum("Issuer", "ClusterIssuer", default = "ClusterIssuer"),
        name = s.string(default = "self-signed"),
        group = s.string(
            optional = True,
            doc = "Issuer API group. Unset means `cert-manager.io`.",
        ),
    ),
    dnsNames = s.list(
        s.string(format = "hostname"),
        default = ["podinfo"],
        min_items = 1,
    ),
)

_hpa = s.object(
    doc = "HorizontalPodAutoscaler (autoscaling/v2). Needs metrics-server.",
    enabled = s.bool(default = False),
    maxReplicas = s.int(default = 10, minimum = 1),
    cpu = s.int(
        optional = True,
        minimum = 1,
        maximum = 100,
        doc = "Target average CPU utilization per pod, in percent.",
    ),
    memory = s.string(
        optional = True,
        format = "quantity",
        doc = "Target average memory per pod, e.g. `200Mi`.",
    ),
    requests = s.string(
        optional = True,
        format = "quantity",
        doc = (
            "Target average `http_requests` per second per pod " +
            "(needs a custom metrics adapter)."
        ),
    ),
)

_service_account = s.object(
    enabled = s.bool(
        default = False,
        doc = "Create a ServiceAccount and run podinfo (and Redis) as it.",
    ),
    name = s.string(
        optional = True,
        format = "dns-label",
        doc = (
            "ServiceAccount name. Unset means the fullname. " +
            "Without `enabled`, an existing account to run as."
        ),
    ),
    imagePullSecrets = s.list(s.k8s("core/v1", "LocalObjectReference"), default = []),
)

_ingress_path = s.object(
    path = s.string(default = "/", pattern = "^/"),
    pathType = s.enum(
        "Exact",
        "Prefix",
        "ImplementationSpecific",
        default = "ImplementationSpecific",
    ),
)

_ingress = s.object(
    enabled = s.bool(default = False),
    className = s.string(
        optional = True,
        doc = "IngressClass name. Unset means the cluster default.",
    ),
    additionalLabels = s.map(s.string(), default = {}),
    annotations = s.map(s.string(), default = {}),
    hosts = s.list(
        s.object(
            host = s.string(format = "hostname"),
            paths = s.list(
                _ingress_path,
                default = [{"path": "/", "pathType": "ImplementationSpecific"}],
                min_items = 1,
            ),
        ),
        default = [{"host": "podinfo.local"}],
    ),
    tls = s.list(
        s.object(
            secretName = s.string(
                optional = True,
                format = "dns-label",
                doc = "Unset uses the controller's default certificate.",
            ),
            hosts = s.list(s.string(format = "hostname"), default = []),
        ),
        default = [],
    ),
)

_service_monitor = s.object(
    doc = (
        "Prometheus Operator ServiceMonitor. " +
        "Rendered only when the cluster serves " +
        "`monitoring.coreos.com/v1/ServiceMonitor`."
    ),
    enabled = s.bool(default = False),
    interval = s.string(default = "15s", format = "duration"),
    additionalLabels = s.map(s.string(), default = {}),
)

_probes = s.object(
    readiness = _probe("Readiness probe (`/readyz`)."),
    liveness = _probe("Liveness probe (`/healthz`)."),
    startup = s.object(
        doc = "Startup probe (`/healthz`).",
        enable = s.bool(default = False),
        **_probe_fields(10, 20)
    ),
)

schema = s.object(
    replicaCount = s.int(
        default = 1,
        minimum = 0,
        doc = "Number of pods. With `hpa.enabled`, the HPA's `minReplicas`.",
    ),
    logLevel = s.enum(
        "debug",
        "info",
        "warn",
        "error",
        "fatal",
        "panic",
        default = "info",
        doc = "podinfo `--level`.",
    ),
    host = s.string(
        optional = True,
        doc = "Address to bind to (`--host`). Unset means all interfaces.",
    ),
    backend = s.string(
        optional = True,
        format = "uri",
        doc = "Backend URL for `/echo` calls (`PODINFO_BACKEND_URL`).",
    ),
    backends = s.list(
        s.string(format = "uri"),
        default = [],
        doc = "Backend URLs (`--backend-url`, repeated).",
    ),
    image = s.object(
        repository = s.string(default = "ghcr.io/stefanprodan/podinfo"),
        tag = s.string(
            default = "",
            doc = "Image tag. Empty means the package appVersion.",
        ),
        pullPolicy = s.enum(
            "Always",
            "IfNotPresent",
            "Never",
            default = "IfNotPresent",
        ),
        pullSecrets = s.list(
            s.k8s("core/v1", "LocalObjectReference"),
            default = [],
            doc = "Pod `imagePullSecrets`.",
        ),
    ),
    prefix = s.string(
        default = "/",
        pattern = "^/",
        doc = "HTTP path prefix (`--prefix`).",
    ),
    ui = s.object(
        color = s.string(
            default = "#34577c",
            doc = "UI background color (`PODINFO_UI_COLOR`). Empty leaves it unset.",
        ),
        message = s.string(default = "", doc = "UI greeting (`PODINFO_UI_MESSAGE`)."),
        logo = s.string(default = "", doc = "UI logo URL (`PODINFO_UI_LOGO`)."),
    ),
    faults = s.object(
        doc = "Fault injection, for testing.",
        delay = s.bool(
            default = False,
            doc = "Random response delays (`--random-delay`).",
        ),
        error = s.bool(
            default = False,
            doc = "Random 5xx responses (`--random-error`).",
        ),
        unhealthy = s.bool(
            default = False,
            doc = "Fail the liveness probe (`--unhealthy`).",
        ),
        unready = s.bool(
            default = False,
            doc = "Fail the readiness probe (`--unready`).",
        ),
    ),
    service = _service,
    h2c = s.object(
        enabled = s.bool(default = False, doc = "Serve HTTP/2 without TLS (`--h2c`)."),
    ),
    config = s.object(
        path = s.string(default = "", doc = "Config file directory (`--config-path`)."),
        name = s.string(default = "", doc = "Config file name (`--config`)."),
    ),
    extraArgs = s.list(
        s.string(),
        default = [],
        doc = "Extra podinfo command-line arguments.",
    ),
    extraEnvs = s.list(
        s.k8s("core/v1", "EnvVar"),
        default = [],
        doc = "Extra environment variables.",
    ),
    tls = _tls,
    spiffe = _spiffe,
    certificate = _certificate,
    hpa = _hpa,
    cache = s.string(
        optional = True,
        format = "uri",
        doc = (
            "External Redis address, `tcp://<host>:<port>` (`--cache-server`). " +
            "Can't be combined with `redis.enabled`."
        ),
    ),
    redis = s.object(
        enabled = s.bool(
            default = False,
            doc = (
                "Deploy the bundled Redis cache (the `redis` package) " +
                "and point podinfo at it."
            ),
        ),
        config = s.dep("redis", default = {}, doc = "Values for the `redis` package."),
    ),
    serviceAccount = _service_account,
    securityContext = s.k8s(
        "core/v1",
        "SecurityContext",
        optional = True,
        doc = "Container security context.",
    ),
    podSecurityContext = s.k8s(
        "core/v1",
        "PodSecurityContext",
        optional = True,
        doc = "Pod security context.",
    ),
    ingress = _ingress,
    serviceMonitor = _service_monitor,
    resources = s.k8s(
        "core/v1",
        "ResourceRequirements",
        default = {
            "requests": {"cpu": "1m", "memory": "16Mi"},
            "limits": {"memory": "128Mi"},
        },
        doc = "Container resources. Values set here merge over the default.",
    ),
    nodeSelector = s.map(s.string(), default = {}),
    tolerations = s.list(s.k8s("core/v1", "Toleration"), default = []),
    affinity = s.k8s("core/v1", "Affinity", optional = True),
    priorityClassName = s.string(optional = True),
    podAnnotations = s.map(s.string(), default = {}),
    topologySpreadConstraints = s.list(
        s.k8s("core/v1", "TopologySpreadConstraint"),
        default = [],
        doc = (
            "Pod topology spread. " +
            "Constraints without a `labelSelector` select podinfo's pods."
        ),
    ),
    podDisruptionBudget = s.object(
        doc = (
            "PodDisruptionBudget, created when one of the fields is set " +
            "and `replicaCount` (or the HPA minimum) is above 1."
        ),
        minAvailable = _int_or_percent,
        maxUnavailable = _int_or_percent,
    ),
    probes = _probes,
)

def validate(v: Values) -> list[Any]:
    errors: list[Any] = []

    def err(path: str, msg: str) -> None:
        errors.append(s.error(path, msg))

    if v.spiffe.enabled and not v.tls.enabled:
        err(".spiffe.enabled", "requires tls.enabled")
    if v.spiffe.backendMTLS and not v.spiffe.enabled:
        err(".spiffe.backendMTLS", "requires spiffe.enabled")
    if v.spiffe.backendIDs and not v.spiffe.backendMTLS:
        err(".spiffe.backendIDs", "requires spiffe.backendMTLS")

    if v.cache and v.redis.enabled:
        err(
            ".cache",
            "can't be combined with redis.enabled (podinfo uses one cache server)",
        )

    if v.ingress.enabled:
        if not v.ingress.hosts:
            err(
                ".ingress.hosts",
                "at least one host is required when ingress.enabled is true",
            )
        if not v.service.enabled:
            err(
                ".ingress.enabled",
                "requires service.enabled (the Ingress routes to the Service)",
            )
    if v.serviceMonitor.enabled and not v.service.enabled:
        err(
            ".serviceMonitor.enabled",
            "requires service.enabled (the ServiceMonitor selects the Service)",
        )

    if v.hpa.enabled:
        if v.replicaCount < 1:
            err(
                ".replicaCount",
                "must be at least 1 when hpa.enabled is true " +
                "(it is the HPA's minReplicas)",
            )
        elif v.hpa.maxReplicas < v.replicaCount:
            message = "must be at least replicaCount (%d)" % v.replicaCount
            err(".hpa.maxReplicas", message)

    budget = v.podDisruptionBudget
    if budget.minAvailable != None and budget.maxUnavailable != None:
        err(".podDisruptionBudget", "set minAvailable or maxUnavailable, not both")

    # Every container port must be different. A port of 0 is turned off.
    ports = [
        ("service.httpPort", v.service.httpPort),
        ("service.metricsPort", v.service.metricsPort),
        ("service.grpcPort", v.service.grpcPort),
        ("tls.port", v.tls.port if v.tls.enabled else 0),
    ]
    used: dict[str, int] = {}
    for path, port in ports:
        if not port:
            continue
        for other, other_port in used.items():
            if other_port == port:
                err("." + path, "port %d is already used by %s" % (port, other))
        used[path] = port

    return errors
