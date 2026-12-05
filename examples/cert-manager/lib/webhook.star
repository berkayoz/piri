"""The cert-manager webhook: Deployment, Service, webhook configurations, RBAC."""

load(
    "@k8s//admissionregistration.k8s.io/v1",
    "MutatingWebhookConfiguration",
    "ValidatingWebhookConfiguration",
    "WebhookClientConfigDict",
)
load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container", "ProbeDict", "Service")
load("@k8s//meta/v1", "ObjectMetaDict")
load(
    "//lib/component.star",
    "CONFIG_DIR",
    "METRICS_PORT",
    "METRICS_PORT_NAME",
    "config_map",
    "config_volume",
    "container_env",
    "deployment",
    "network_policies",
    "pod_disruption_budget",
    "pod_spec",
    "service_account",
)
load(
    "//lib/names.star",
    "component_name",
    "global_values",
    "image",
    "labels",
    "selector_labels",
    "service_account_name",
)
load(
    "//lib/rbac.star",
    "READ",
    "cluster_role_and_binding",
    "rbac_name",
    "role_and_binding",
    "rule",
)

COMPONENT = "webhook"
HTTPS_PORT_NAME = "https"
HEALTHZ_PORT = 6080
HEALTHZ_PORT_NAME = "healthcheck"

def webhook_name(ctx: Ctx) -> str:
    return component_name(ctx, COMPONENT)

def ca_secret_name(ctx: Ctx) -> str:
    """The Secret the webhook stores its serving CA in (and cainjector reads)."""
    return webhook_name(ctx) + "-ca"

def _secure_port(comp: Values["webhook"]) -> int:
    return comp.config.get("securePort") or comp.securePort

def _args(ctx: Ctx) -> list[str]:
    v = ctx.values
    comp = v.webhook
    config = comp.config
    name = webhook_name(ctx)

    args = ["--v=%d" % global_values(ctx).logLevel]
    if config:
        args.append("--config=%s/config.yaml" % CONFIG_DIR)
    if not config.get("securePort"):
        args.append("--secure-port=%d" % comp.securePort)
    if comp.featureGates:
        args.append("--feature-gates=" + comp.featureGates)
    if comp.enableClientVerification:
        args.append("--enable-client-verification=true")
    if comp.clientCAFile:
        args.append("--client-ca-path=" + comp.clientCAFile)
    if comp.apiserverClientCertSubjects:
        args.append("--client-subject-names=" + comp.apiserverClientCertSubjects)

    tls = config.get("tlsConfig") or {}
    if not tls.get("dynamic") and not tls.get("filesystem"):
        dynamic_serving = [
            "--dynamic-serving-ca-secret-namespace=$(POD_NAMESPACE)",
            "--dynamic-serving-ca-secret-name=" + ca_secret_name(ctx),
            "--dynamic-serving-dns-names=" + name,
            "--dynamic-serving-dns-names=%s.$(POD_NAMESPACE)" % name,
            "--dynamic-serving-dns-names=%s.$(POD_NAMESPACE).svc" % name,
        ]
        args.extend(dynamic_serving)
        if comp.url.host:
            args.append("--dynamic-serving-dns-names=" + comp.url.host)

    args.extend(comp.extraArgs)
    if not v.prometheus.enabled:
        args.append("--metrics-listen-address=0")
    return args

def _probe(
        path: str,
        probe: Values["webhook.livenessProbe"] | Values["webhook.readinessProbe"]) -> ProbeDict:
    return {
        "httpGet": {"path": path, "port": HEALTHZ_PORT_NAME, "scheme": "HTTP"},
        "initialDelaySeconds": probe.initialDelaySeconds,
        "periodSeconds": probe.periodSeconds,
        "timeoutSeconds": probe.timeoutSeconds,
        "successThreshold": probe.successThreshold,
        "failureThreshold": probe.failureThreshold,
    }

def _container(ctx: Ctx, mounts: list[Any]) -> Container:
    v = ctx.values
    comp = v.webhook
    healthz_port = comp.config.get("healthzPort") or HEALTHZ_PORT
    ports: list[Any] = [
        {
            "name": HTTPS_PORT_NAME,
            "protocol": "TCP",
            "containerPort": _secure_port(comp),
        },
        {"name": HEALTHZ_PORT_NAME, "protocol": "TCP", "containerPort": healthz_port},
    ]
    if v.prometheus.enabled:
        metrics = {
            "containerPort": METRICS_PORT,
            "name": METRICS_PORT_NAME,
            "protocol": "TCP",
        }
        ports.append(metrics)

    return Container(
        name = ctx.package.name + "-webhook",
        image = image(ctx, comp.image),
        imagePullPolicy = comp.image.pullPolicy,
        args = _args(ctx),
        env = container_env(comp),
        ports = ports,
        livenessProbe = _probe("/livez", comp.livenessProbe),
        readinessProbe = _probe("/healthz", comp.readinessProbe),
        resources = comp.resources or None,
        securityContext = comp.containerSecurityContext or None,
        volumeMounts = (mounts + list(comp.volumeMounts)) or None,
    )

def _deployment(ctx: Ctx) -> Deployment:
    comp = ctx.values.webhook
    volumes, mounts = config_volume(ctx, comp, COMPONENT)
    pod = pod_spec(ctx, comp, COMPONENT, [_container(ctx, mounts)], volumes)
    if comp.hostNetwork:
        pod["hostNetwork"] = True
        pod["dnsPolicy"] = "ClusterFirstWithHostNet"
    return deployment(ctx, comp, COMPONENT, pod)

def _service(ctx: Ctx) -> Service:
    v = ctx.values
    comp = v.webhook
    https = {
        "name": HTTPS_PORT_NAME,
        "port": 443,
        "protocol": "TCP",
        "targetPort": HTTPS_PORT_NAME,
    }
    ports: list[Any] = [https]
    if v.prometheus.enabled:
        # Named `metrics` here, unlike the other components' metrics Services
        # (as in the chart).
        metrics = {
            "name": "metrics",
            "port": METRICS_PORT,
            "protocol": "TCP",
            "targetPort": METRICS_PORT_NAME,
        }
        ports.append(metrics)

    return Service(
        metadata = {
            "name": webhook_name(ctx),
            "labels": labels(ctx, COMPONENT, comp.serviceLabels),
            "annotations": comp.serviceAnnotations or None,
        },
        spec = {
            "type": comp.serviceType,
            "loadBalancerIP": comp.loadBalancerIP,
            "ipFamilyPolicy": comp.serviceIPFamilyPolicy,
            "ipFamilies": comp.serviceIPFamilies or None,
            "ports": ports,
            "selector": selector_labels(ctx, COMPONENT),
        },
    )

def _client_config(ctx: Ctx, path: str) -> WebhookClientConfigDict:
    host = ctx.values.webhook.url.host
    if host:
        return {"url": "https://%s%s" % (host, path)}
    return {
        "service": {
            "name": webhook_name(ctx),
            "namespace": ctx.release.namespace,
            "path": path,
        },
    }

def _metadata(ctx: Ctx, extra_annotations: Mapping[str, str]) -> ObjectMetaDict:
    ca_secret = "%s/%s" % (ctx.release.namespace, ca_secret_name(ctx))
    inject = {"cert-manager.io/inject-ca-from-secret": ca_secret}
    annotations = inject | extra_annotations
    return {
        "name": webhook_name(ctx),
        "labels": labels(ctx, COMPONENT),
        "annotations": annotations,
    }

def _webhook(
        ctx: Ctx,
        path: str,
        namespace_selector: Mapping[str, Any],
        rules: list[Any]) -> Any:
    # A MutatingWebhookDict or a ValidatingWebhookDict: they have these keys.
    return {
        "name": "webhook.cert-manager.io",
        "rules": rules,
        "admissionReviewVersions": ["v1"],
        # The webhook only accepts v1 resources; Equivalent sends requests
        # for other versions after conversion to v1.
        "matchPolicy": "Equivalent",
        "timeoutSeconds": ctx.values.webhook.timeoutSeconds,
        "failurePolicy": "Fail",
        "sideEffects": "None",
        "namespaceSelector": namespace_selector or None,
        "clientConfig": _client_config(ctx, path),
    }

def _webhook_configurations(ctx: Ctx) -> list[Any]:
    comp = ctx.values.webhook
    mutate_rules = [
        {
            "apiGroups": ["cert-manager.io"],
            "apiVersions": ["v1"],
            "operations": ["CREATE"],
            "resources": ["certificaterequests"],
        },
    ]
    validate_rules = [
        {
            "apiGroups": ["cert-manager.io", "acme.cert-manager.io"],
            "apiVersions": ["v1"],
            "operations": ["CREATE", "UPDATE"],
            "resources": ["*/*"],
        },
    ]
    mutating_webhook_configuration = comp.mutatingWebhookConfiguration
    validating_webhook_configuration = comp.validatingWebhookConfiguration
    mutate = _webhook(
        ctx,
        "/mutate",
        mutating_webhook_configuration.namespaceSelector,
        mutate_rules,
    )
    validate = _webhook(
        ctx,
        "/validate",
        validating_webhook_configuration.namespaceSelector,
        validate_rules,
    )

    return [
        MutatingWebhookConfiguration(
            metadata = _metadata(ctx, comp.mutatingWebhookConfigurationAnnotations),
            webhooks = [mutate],
        ),
        ValidatingWebhookConfiguration(
            metadata = _metadata(ctx, comp.validatingWebhookConfigurationAnnotations),
            webhooks = [validate],
        ),
    ]

def _rbac(ctx: Ctx) -> list[Any]:
    comp = ctx.values.webhook
    name = webhook_name(ctx)
    sa_name = service_account_name(ctx, comp, COMPONENT)
    component_labels = labels(ctx, COMPONENT)

    secrets = [ca_secret_name(ctx)]
    dynamic = (comp.config.get("metricsTLSConfig") or {}).get("dynamic")
    if dynamic and dynamic.get("secretNamespace") == ctx.release.namespace:
        # The metrics server's dynamic CA Secret, when it lives next to cert-manager.
        secrets.append(dynamic["secretName"])

    objs = role_and_binding(
        ctx,
        rbac_name(name, "dynamic-serving"),
        component_labels,
        [
            rule([""], ["secrets"], READ + ["update"], names = secrets),
            # CREATE can't be limited to resourceNames.
            rule([""], ["secrets"], ["create"]),
        ],
        sa_name,
    )
    reviews = cluster_role_and_binding(
        ctx,
        rbac_name(name, "subjectaccessreviews"),
        component_labels,
        [rule(["authorization.k8s.io"], ["subjectaccessreviews"], ["create"])],
        sa_name,
    )
    objs.extend(reviews)
    return objs

def webhook(ctx: Ctx) -> list[Any]:
    comp = ctx.values.webhook
    objs: list[Any] = [
        service_account(ctx, comp, COMPONENT),
        config_map(
            ctx,
            comp,
            COMPONENT,
            "webhook.config.cert-manager.io/v1alpha1",
            "WebhookConfiguration",
        ),
        _deployment(ctx),
        _service(ctx),
        pod_disruption_budget(ctx, comp, COMPONENT),
    ]
    objs.extend(_webhook_configurations(ctx))
    objs.extend(network_policies(ctx, comp, COMPONENT))
    if global_values(ctx).rbac.create:
        objs.extend(_rbac(ctx))
    return objs
