"""The cert-manager webhook: Deployment, Service, admission webhook configurations, RBAC."""

load("@k8s//admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration", "ValidatingWebhookConfiguration")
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
    "network_policies",
    "pod_disruption_budget",
    "pod_spec",
    "selector_labels",
    "service_account",
    "service_account_name",
)
load("//lib/rbac.star", "cluster_role_and_binding", "rbac_name", "role_and_binding", "rule")

COMPONENT = "webhook"

def webhook_name(ctx):
    return component_name(ctx, COMPONENT)

def ca_secret_name(ctx):
    """The Secret the webhook stores its serving CA in (and cainjector reads)."""
    return webhook_name(ctx) + "-ca"

def _config(ctx):
    return ctx.values.webhook.config

def _secure_port(ctx):
    return _config(ctx).get("securePort") or ctx.values.webhook.securePort

def _args(ctx):
    v = ctx.values
    w = v.webhook
    config = _config(ctx)
    name = webhook_name(ctx)
    args = ["--v=%d" % global_values(ctx).logLevel]
    if config:
        args.append("--config=%s/config.yaml" % CONFIG_DIR)
    if not config.get("securePort"):
        args.append("--secure-port=%d" % w.securePort)
    if w.featureGates:
        args.append("--feature-gates=" + w.featureGates)
    if w.enableClientVerification:
        args.append("--enable-client-verification=true")
    if w.clientCAFile:
        args.append("--client-ca-path=" + w.clientCAFile)
    if w.apiserverClientCertSubjects:
        args.append("--client-subject-names=" + w.apiserverClientCertSubjects)
    tls = config.get("tlsConfig") or {}
    if not tls.get("dynamic") and not tls.get("filesystem"):
        args.extend([
            "--dynamic-serving-ca-secret-namespace=$(POD_NAMESPACE)",
            "--dynamic-serving-ca-secret-name=" + ca_secret_name(ctx),
            "--dynamic-serving-dns-names=" + name,
            "--dynamic-serving-dns-names=%s.$(POD_NAMESPACE)" % name,
            "--dynamic-serving-dns-names=%s.$(POD_NAMESPACE).svc" % name,
        ])
        if w.url.host:
            args.append("--dynamic-serving-dns-names=" + w.url.host)
    args.extend(w.extraArgs)
    if not v.prometheus.enabled:
        args.append("--metrics-listen-address=0")
    return args

def _probe(path, p):
    return {
        "httpGet": {"path": path, "port": "healthcheck", "scheme": "HTTP"},
        "initialDelaySeconds": p.initialDelaySeconds,
        "periodSeconds": p.periodSeconds,
        "timeoutSeconds": p.timeoutSeconds,
        "successThreshold": p.successThreshold,
        "failureThreshold": p.failureThreshold,
    }

def _container(ctx, mounts):
    v = ctx.values
    w = v.webhook
    ports = [
        {"name": "https", "protocol": "TCP", "containerPort": _secure_port(ctx)},
        {"name": "healthcheck", "protocol": "TCP", "containerPort": _config(ctx).get("healthzPort") or 6080},
    ]
    if v.prometheus.enabled:
        ports.append({"containerPort": 9402, "name": "http-metrics", "protocol": "TCP"})
    c = Container(
        name = ctx.package.name + "-webhook",
        image = image(ctx, w.image),
        imagePullPolicy = w.image.pullPolicy,
        args = _args(ctx),
        ports = ports,
        livenessProbe = _probe("/livez", w.livenessProbe),
        readinessProbe = _probe("/healthz", w.readinessProbe),
        env = container_env(w),
    )
    if w.containerSecurityContext:
        c.securityContext = w.containerSecurityContext
    if w.resources:
        c.resources = w.resources
    if mounts or w.volumeMounts:
        c.volumeMounts = mounts + list(w.volumeMounts)
    return c

def _deployment(ctx):
    w = ctx.values.webhook
    volumes, mounts = config_volume(ctx, w, COMPONENT)
    pod = pod_spec(ctx, w, COMPONENT, [_container(ctx, mounts)], volumes)
    if w.hostNetwork:
        pod["hostNetwork"] = True
        pod["dnsPolicy"] = "ClusterFirstWithHostNet"
    return deployment(ctx, w, COMPONENT, pod)

def _service(ctx):
    v = ctx.values
    w = v.webhook
    ports = [{"name": "https", "port": 443, "protocol": "TCP", "targetPort": "https"}]
    if v.prometheus.enabled:
        ports.append({"name": "metrics", "port": 9402, "protocol": "TCP", "targetPort": "http-metrics"})
    spec = {"type": w.serviceType, "ports": ports, "selector": selector_labels(ctx, COMPONENT)}
    if w.serviceIPFamilyPolicy:
        spec["ipFamilyPolicy"] = w.serviceIPFamilyPolicy
    if w.serviceIPFamilies:
        spec["ipFamilies"] = list(w.serviceIPFamilies)
    if w.loadBalancerIP:
        spec["loadBalancerIP"] = w.loadBalancerIP
    return Service(
        metadata = {
            "name": webhook_name(ctx),
            "labels": labels(ctx, COMPONENT, w.serviceLabels),
            "annotations": dict(w.serviceAnnotations) or None,
        },
        spec = spec,
    )

def _client_config(ctx, path):
    w = ctx.values.webhook
    if w.url.host:
        return {"url": "https://%s%s" % (w.url.host, path)}
    return {"service": {"name": webhook_name(ctx), "namespace": ctx.release.namespace, "path": path}}

def _metadata(ctx, extra_annotations):
    annotations = {"cert-manager.io/inject-ca-from-secret": "%s/%s" % (ctx.release.namespace, ca_secret_name(ctx))}
    annotations.update(extra_annotations)
    return {"name": webhook_name(ctx), "labels": labels(ctx, COMPONENT), "annotations": annotations}

def _webhook(ctx, path, selector, rules):
    hook = {
        "name": "webhook.cert-manager.io",
        "rules": rules,
        "admissionReviewVersions": ["v1"],
        # The webhook only accepts v1 resources; Equivalent sends requests
        # for other versions after conversion to v1.
        "matchPolicy": "Equivalent",
        "timeoutSeconds": ctx.values.webhook.timeoutSeconds,
        "failurePolicy": "Fail",
        "sideEffects": "None",
        "clientConfig": _client_config(ctx, path),
    }
    if selector:
        hook["namespaceSelector"] = selector
    return hook

def _webhook_configurations(ctx):
    w = ctx.values.webhook
    return [
        MutatingWebhookConfiguration(
            metadata = _metadata(ctx, w.mutatingWebhookConfigurationAnnotations),
            webhooks = [_webhook(ctx, "/mutate", w.mutatingWebhookConfiguration.namespaceSelector, [{
                "apiGroups": ["cert-manager.io"],
                "apiVersions": ["v1"],
                "operations": ["CREATE"],
                "resources": ["certificaterequests"],
            }])],
        ),
        ValidatingWebhookConfiguration(
            metadata = _metadata(ctx, w.validatingWebhookConfigurationAnnotations),
            webhooks = [_webhook(ctx, "/validate", w.validatingWebhookConfiguration.namespaceSelector, [{
                "apiGroups": ["cert-manager.io", "acme.cert-manager.io"],
                "apiVersions": ["v1"],
                "operations": ["CREATE", "UPDATE"],
                "resources": ["*/*"],
            }])],
        ),
    ]

def _rbac(ctx):
    w = ctx.values.webhook
    name = webhook_name(ctx)
    sa = service_account_name(ctx, w, COMPONENT)
    lbl = labels(ctx, COMPONENT)
    secrets = [ca_secret_name(ctx)]
    dyn = (w.config.get("metricsTLSConfig") or {}).get("dynamic")
    if dyn and dyn.get("secretNamespace") == ctx.release.namespace:
        # The metrics server's dynamic CA Secret, when it lives next to cert-manager.
        secrets.append(dyn["secretName"])
    objs = role_and_binding(ctx, rbac_name(name, "dynamic-serving"), lbl, [
        rule([""], ["secrets"], ["get", "list", "watch", "update"], names = secrets),
        # CREATE can't be limited to resourceNames.
        rule([""], ["secrets"], ["create"]),
    ], sa)
    objs.extend(cluster_role_and_binding(ctx, rbac_name(name, "subjectaccessreviews"), lbl, [
        rule(["authorization.k8s.io"], ["subjectaccessreviews"], ["create"]),
    ], sa))
    return objs

def webhook(ctx):
    w = ctx.values.webhook
    objs = [
        service_account(ctx, w, COMPONENT),
        config_map(ctx, w, COMPONENT, "webhook.config.cert-manager.io/v1alpha1", "WebhookConfiguration"),
        _deployment(ctx),
        _service(ctx),
        pod_disruption_budget(ctx, w, COMPONENT),
    ]
    objs.extend(_webhook_configurations(ctx))
    objs.extend(network_policies(ctx, w, COMPONENT))
    if global_values(ctx).rbac.create:
        objs.extend(_rbac(ctx))
    return objs
