load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container")
load("@monitoring", MONITORING_API = "API")
load("@std//objects", "filter", "find")

NS = "cert-manager"

def _render(
        t: T,
        values: dict[str, Any] | None = None,
        api_versions: list[str] | None = None) -> RenderResult:
    values = values or {}
    if api_versions != None:
        return t.render(
            values = values,
            name = "cert-manager",
            namespace = NS,
            api_versions = api_versions,
        )
    return t.render(values = values, name = "cert-manager", namespace = NS)

def _phase(res: RenderResult, name: str) -> Any:
    for phase in res.phases():
        if phase.name == name:
            return phase
    return None

def _deploy(res: RenderResult, name: str) -> Deployment:
    return res.find(kind = "Deployment", name = name)

def _container(res: RenderResult, name: str) -> Container:
    return _deploy(res, name).spec.template.spec.containers[0]

def _phase_names(res: RenderResult) -> list[str]:
    return [phase.name for phase in res.phases()]

def test_components(t: T) -> None:
    res = _render(t)
    deployments = filter(res.objects(), kind = "Deployment")
    expected = [
        "cert-manager",
        "cert-manager-cainjector",
        "cert-manager-webhook",
    ]
    t.eq(sorted([deploy.metadata.name for deploy in deployments]), expected)
    controller_image = (
        "quay.io/jetstack/cert-manager-controller:" + t.package.app_version
    )
    t.eq(_container(res, "cert-manager").image, controller_image)

def test_names_follow_the_release(t: T) -> None:
    res = t.render(name = "certs", namespace = "infra")
    t.ne(res.find(kind = "Deployment", name = "certs-cert-manager-webhook"), None)
    res = t.render(
        name = "certs",
        namespace = "infra",
        values = {"fullnameOverride": "cm"},
    )
    t.ne(res.find(kind = "Deployment", name = "cm-webhook"), None)

def test_startupapicheck_runs_after_main(t: T) -> None:
    res = _render(t)
    t.eq(_phase_names(res), ["main", "startupapicheck"])
    phase = _phase(res, "startupapicheck")
    t.true(phase.order > 0, "startupapicheck must come after main")
    t.eq(phase.when, ["install"])
    t.eq(phase.wait, "complete")
    t.eq(phase.cleanup, "on_success")
    kinds = sorted([obj.kind for obj in phase.objects])
    t.eq(kinds, ["Job", "Role", "RoleBinding", "ServiceAccount"])
    job = find(phase.objects, kind = "Job")
    t.eq(job.spec.template.spec.serviceAccountName, "cert-manager-startupapicheck")
    t.eq(job.spec.template.spec.containers[0].args, ["check", "api", "--wait=1m", "-v"])

def test_startupapicheck_disabled(t: T) -> None:
    res = _render(t, {"startupapicheck": {"enabled": False}})
    t.eq(_phase_names(res), ["main"])
    t.eq(res.find(kind = "Job"), None)

def test_crds_toggled_by_values(t: T) -> None:
    t.eq(_render(t).find(kind = "CustomResourceDefinition"), None)

    res = _render(t, {"crds": {"enabled": True}})
    t.eq(_phase_names(res), ["crds", "main", "startupapicheck"])
    crds = _phase(res, "crds").objects
    expected = [
        "certificaterequests.cert-manager.io",
        "certificates.cert-manager.io",
        "challenges.acme.cert-manager.io",
        "clusterissuers.cert-manager.io",
        "issuers.cert-manager.io",
        "orders.acme.cert-manager.io",
    ]
    t.eq(sorted([crd.metadata.name for crd in crds]), expected)
    for crd in crds:
        t.eq(crd.metadata.labels["app.kubernetes.io/instance"], "cert-manager")
        t.eq(crd.metadata.annotations["piri.dev/prune"], "false")

    unkept = _render(t, {"crds": {"enabled": True, "keep": False}})
    crd = unkept.find(kind = "CustomResourceDefinition")
    t.eq(crd.metadata.annotations.get("piri.dev/prune"), None)

    # The deprecated installCRDs still works.
    deprecated = _render(t, {"installCRDs": True})
    t.ne(deprecated.find(kind = "CustomResourceDefinition"), None)

def test_installcrds_conflicts(t: T) -> None:
    both = {"installCRDs": True, "crds": {"enabled": True}}
    t.fails(lambda: _render(t, both), "cannot be enabled at the same time")

    unkept = {"installCRDs": True, "crds": {"keep": False}}
    t.fails(lambda: _render(t, unkept), "crds.keep is not compatible")

def test_webhook_configurations_point_at_the_webhook_service(t: T) -> None:
    res = _render(t)
    svc = res.find(kind = "Service", name = "cert-manager-webhook")
    t.ne(svc, None)
    t.eq(svc.spec.ports[0].targetPort, "https")
    configurations = [
        ("MutatingWebhookConfiguration", "/mutate"),
        ("ValidatingWebhookConfiguration", "/validate"),
    ]
    for kind, path in configurations:
        config = res.find(kind = kind)
        ca_secret = config.metadata.annotations["cert-manager.io/inject-ca-from-secret"]
        t.eq(ca_secret, NS + "/cert-manager-webhook-ca")
        ref = config.webhooks[0].clientConfig.service
        t.eq((ref.name, ref.namespace, ref.path), (svc.metadata.name, NS, path))

    # The webhook serves a certificate for its Service from that CA Secret.
    args = _container(res, "cert-manager-webhook").args
    t.contains(args, "--dynamic-serving-ca-secret-name=cert-manager-webhook-ca")
    dns_name = "cert-manager-webhook.$(POD_NAMESPACE).svc"
    t.contains(args, "--dynamic-serving-dns-names=" + dns_name)

def test_webhook_url(t: T) -> None:
    res = _render(t, {"webhook": {"url": {"host": "cm-webhook.example.com"}}})
    validating = res.find(kind = "ValidatingWebhookConfiguration")
    client_config = validating.webhooks[0].clientConfig
    t.eq(client_config.url, "https://cm-webhook.example.com/validate")
    t.eq(client_config.service, None)

def test_leader_election_namespace(t: T) -> None:
    res = _render(t)
    roles = [
        obj
        for obj in res.objects()
        if obj.kind in ("Role", "RoleBinding") and "leaderelection" in obj.metadata.name
    ]
    t.eq(len(roles), 4)
    t.eq(sorted(set([role.metadata.namespace for role in roles])), ["kube-system"])
    controller_args = _container(res, "cert-manager").args
    t.contains(controller_args, "--leader-election-namespace=kube-system")

    res = _render(t, {"global": {"leaderElection": {"namespace": NS}}})
    role = res.find(kind = "Role", name = "cert-manager:leaderelection")
    t.eq(role.metadata.namespace, NS)

def test_rbac_disabled(t: T) -> None:
    res = _render(t, {"global": {"rbac": {"create": False}}})
    rbac = [
        obj.kind
        for obj in res.objects()
        if obj.kind.endswith("Role") or obj.kind.endswith("RoleBinding")
    ]
    t.eq(rbac, [])

def test_auto_approval(t: T) -> None:
    approver = "cert-manager-controller-approve:cert-manager-io"
    t.ne(_render(t).find(kind = "ClusterRole", name = approver), None)
    res = _render(t, {"disableAutoApproval": True})
    t.eq(res.find(kind = "ClusterRole", name = approver), None)
    controller_args = _container(res, "cert-manager").args
    t.contains(controller_args, "--controllers=-certificaterequests-approver")

def test_cainjector_disabled(t: T) -> None:
    res = _render(t, {"cainjector": {"enabled": False}})
    names = [
        obj.metadata.name
        for obj in res.objects()
        if "cainjector" in obj.metadata.name
    ]
    t.eq(names, [])

def test_pod_disruption_budgets(t: T) -> None:
    t.eq(_render(t).find(kind = "PodDisruptionBudget"), None)
    values = {
        "podDisruptionBudget": {"enabled": True},
        "webhook": {"podDisruptionBudget": {"enabled": True, "maxUnavailable": "50%"}},
    }
    res = _render(t, values)
    controller_pdb = res.find(kind = "PodDisruptionBudget", name = "cert-manager")
    t.eq(controller_pdb.spec.minAvailable, 1)
    pdb = res.find(kind = "PodDisruptionBudget", name = "cert-manager-webhook")
    t.eq(pdb.spec.maxUnavailable, "50%")
    t.eq(pdb.spec.minAvailable, None)
    webhook = _deploy(res, "cert-manager-webhook")
    t.eq(pdb.spec.selector.matchLabels, webhook.spec.selector.matchLabels)

def test_service_monitor_only_when_api_available(t: T) -> None:
    values = {"prometheus": {"servicemonitor": {"enabled": True}}}
    without = _render(t, values)
    t.eq(without.find(kind = "ServiceMonitor"), None)

    res = _render(t, values, api_versions = [MONITORING_API])
    sm = res.find(kind = "ServiceMonitor")
    t.ne(sm, None)
    t.eq(sm.metadata.labels["prometheus"], "default")
    t.eq(sm.spec.endpoints[0]["targetPort"], "http-metrics")

    # Every metrics Service matches the selector.
    selector = sm.spec.selector["matchExpressions"]
    exprs = {expr["key"]: expr["values"] for expr in selector}
    for svc in filter(res.objects(), kind = "Service"):
        for key, allowed in exprs.items():
            t.contains(allowed, svc.metadata.labels[key])

    # With a ServiceMonitor, pods drop the prometheus.io annotations.
    t.eq(_deploy(res, "cert-manager").spec.template.metadata.annotations, None)
    annotations = _deploy(without, "cert-manager").spec.template.metadata.annotations
    t.eq(annotations["prometheus.io/scrape"], "true")
    t.snapshot("servicemonitor", res)

def test_service_monitor_in_another_namespace(t: T) -> None:
    values = {
        "prometheus": {
            "servicemonitor": {"enabled": True, "namespace": "monitoring"},
        },
    }
    res = _render(t, values, api_versions = [MONITORING_API])
    sm = res.find(kind = "ServiceMonitor")
    t.eq(sm.metadata.namespace, "monitoring")
    t.eq(sm.spec.namespaceSelector["matchNames"], [NS])

def test_prometheus_disabled(t: T) -> None:
    res = _render(t, {"prometheus": {"enabled": False}})
    t.eq(res.find(kind = "Service", name = "cert-manager"), None)
    t.eq(res.find(kind = "Service", name = "cert-manager-cainjector"), None)
    webhook_ports = res.find(kind = "Service", name = "cert-manager-webhook").spec.ports
    t.eq([port.name for port in webhook_ports], ["https"])
    webhook_args = _container(res, "cert-manager-webhook").args
    t.contains(webhook_args, "--metrics-listen-address=0")

def test_config_files(t: T) -> None:
    res = _render(t, {"config": {"logging": {"format": "json"}}})
    cm = res.find(kind = "ConfigMap", name = "cert-manager")
    expected = {
        "apiVersion": "controller.config.cert-manager.io/v1alpha1",
        "kind": "ControllerConfiguration",
        "logging": {"format": "json"},
    }
    t.eq(yaml.decode(cm.data["config.yaml"]), expected)
    container = _container(res, "cert-manager")
    t.contains(container.args, "--config=/var/cert-manager/config/config.yaml")
    t.eq(container.volumeMounts[0].mountPath, "/var/cert-manager/config")

def test_webhook_secure_port_from_config(t: T) -> None:
    res = _render(t, {"webhook": {"config": {"securePort": 10260}}})
    container = _container(res, "cert-manager-webhook")
    t.eq(container.ports[0].containerPort, 10260)
    t.eq([arg for arg in container.args if arg.startswith("--secure-port")], [])

def test_global_node_selector_wins(t: T) -> None:
    node_selector = {"kubernetes.io/os": "windows", "pool": "infra"}
    res = _render(t, {"global": {"nodeSelector": node_selector}})
    expected = {
        "kubernetes.io/os": "windows",
        "pool": "infra",
    }
    t.eq(_deploy(res, "cert-manager").spec.template.spec.nodeSelector, expected)

def test_image_reference(t: T) -> None:
    values = {
        "imageRegistry": "registry.example.com",
        "imageNamespace": "",
        "image": {"tag": "v1.21.2", "digest": "sha256:" + "0" * 64},
        "webhook": {"image": {"repository": "mirror/webhook"}},
    }
    res = _render(t, values)
    controller = _container(res, "cert-manager")
    digest = "sha256:" + "0" * 64
    controller_image = "registry.example.com/cert-manager-controller:v1.21.2@" + digest
    t.eq(controller.image, controller_image)
    webhook_image = "mirror/webhook:" + t.package.app_version
    t.eq(_container(res, "cert-manager-webhook").image, webhook_image)

    solver = "registry.example.com/cert-manager-acmesolver:" + t.package.app_version
    t.contains(controller.args, "--acme-http01-solver-image=" + solver)

def test_host_network_needs_another_port(t: T) -> None:
    host_network = {"webhook": {"hostNetwork": True}}
    t.fails(lambda: _render(t, host_network), "10250 is the kubelet port")
    res = _render(t, {"webhook": {"hostNetwork": True, "securePort": 10260}})
    spec = _deploy(res, "cert-manager-webhook").spec.template.spec
    t.eq((spec.hostNetwork, spec.dnsPolicy), (True, "ClusterFirstWithHostNet"))

def test_unknown_values_are_rejected(t: T) -> None:
    t.fails(lambda: _render(t, {"replicas": 2}), "replicas")

def test_component_names(t: T) -> None:
    # A long release name: component names are truncated to 63 characters.
    res = t.render(name = "x" * 60, namespace = NS)
    job = find(_phase(res, "startupapicheck").objects, kind = "Job")
    name = job.metadata.name
    t.true(len(name) <= 63, name)
    t.true(name.endswith("-startupapicheck"), name)

def test_policy(t: T) -> None:
    # Only the chart's deliberate gaps: no default resources (PIRI002) and no
    # readiness probe on the leader-elected controller and cainjector (PIRI004).
    for res in [_render(t), _render(t, {"crds": {"enabled": True}})]:
        pairs = [(violation.rule, violation.object) for violation in t.policy(res)]
        expected = [
            ("PIRI002", "apps/Deployment cert-manager/cert-manager"),
            ("PIRI002", "apps/Deployment cert-manager/cert-manager-cainjector"),
            ("PIRI002", "apps/Deployment cert-manager/cert-manager-webhook"),
            ("PIRI002", "batch/Job cert-manager/cert-manager-startupapicheck"),
            ("PIRI004", "apps/Deployment cert-manager/cert-manager"),
            ("PIRI004", "apps/Deployment cert-manager/cert-manager-cainjector"),
        ]
        t.eq(sorted(set(pairs)), expected)

def test_policy_with_resources(t: T) -> None:
    resources = {
        "requests": {"cpu": "10m", "memory": "64Mi"},
        "limits": {"memory": "256Mi"},
    }
    values = {
        "resources": resources,
        "webhook": {"resources": resources},
        "cainjector": {"resources": resources},
        "startupapicheck": {"resources": resources},
    }
    res = _render(t, values)
    t.eq(sorted(set([violation.rule for violation in t.policy(res)])), ["PIRI004"])
