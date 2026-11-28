load("@monitoring", MONITORING_API = "API")
load("@std//objects", "filter", "find")
load("//lib/common.star", "component_name")

NS = "cert-manager"

def _render(t, values = {}, api_versions = None):
    if api_versions != None:
        return t.render(values = values, name = "cert-manager", namespace = NS, api_versions = api_versions)
    return t.render(values = values, name = "cert-manager", namespace = NS)

def _phase(res, name):
    for p in res.phases():
        if p.name == name:
            return p
    return None

def _container(res, name):
    return res.find(kind = "Deployment", name = name).spec.template.spec.containers[0]

def test_components(t):
    res = _render(t)
    t.eq(sorted([d.metadata.name for d in filter(res.objects(), kind = "Deployment")]), [
        "cert-manager",
        "cert-manager-cainjector",
        "cert-manager-webhook",
    ])
    t.eq(_container(res, "cert-manager").image, "quay.io/jetstack/cert-manager-controller:" + t.package.app_version)

def test_names_follow_the_release(t):
    res = t.render(name = "certs", namespace = "infra")
    t.ne(res.find(kind = "Deployment", name = "certs-cert-manager-webhook"), None)
    res = t.render(name = "certs", namespace = "infra", values = {"fullnameOverride": "cm"})
    t.ne(res.find(kind = "Deployment", name = "cm-webhook"), None)

def test_startupapicheck_runs_after_main(t):
    res = _render(t)
    t.eq([p.name for p in res.phases()], ["main", "startupapicheck"])
    p = _phase(res, "startupapicheck")
    t.true(p.order > 0, "startupapicheck must come after main")
    t.eq(p.when, ["install"])
    t.eq(p.wait, "complete")
    t.eq(p.cleanup, "on_success")
    t.eq(sorted([o.kind for o in p.objects]), ["Job", "Role", "RoleBinding", "ServiceAccount"])
    job = find(p.objects, kind = "Job")
    t.eq(job.spec.template.spec.serviceAccountName, "cert-manager-startupapicheck")
    t.eq(job.spec.template.spec.containers[0].args, ["check", "api", "--wait=1m", "-v"])

def test_startupapicheck_disabled(t):
    res = _render(t, {"startupapicheck": {"enabled": False}})
    t.eq([p.name for p in res.phases()], ["main"])
    t.eq(res.find(kind = "Job"), None)

def test_crds_toggled_by_values(t):
    t.eq(_render(t).find(kind = "CustomResourceDefinition"), None)

    res = _render(t, {"crds": {"enabled": True}})
    t.eq([p.name for p in res.phases()], ["crds", "main", "startupapicheck"])
    crds = _phase(res, "crds").objects
    t.eq(sorted([c.metadata.name for c in crds]), [
        "certificaterequests.cert-manager.io",
        "certificates.cert-manager.io",
        "challenges.acme.cert-manager.io",
        "clusterissuers.cert-manager.io",
        "issuers.cert-manager.io",
        "orders.acme.cert-manager.io",
    ])
    for c in crds:
        t.eq(c.metadata.labels["app.kubernetes.io/instance"], "cert-manager")
        t.eq(c.metadata.annotations["piri.dev/prune"], "false")

    unkept = _render(t, {"crds": {"enabled": True, "keep": False}})
    t.eq(unkept.find(kind = "CustomResourceDefinition").metadata.annotations.get("piri.dev/prune"), None)

    # The deprecated installCRDs still works.
    t.ne(_render(t, {"installCRDs": True}).find(kind = "CustomResourceDefinition"), None)

def test_installcrds_conflicts(t):
    t.fails(lambda: _render(t, {"installCRDs": True, "crds": {"enabled": True}}), "cannot be enabled at the same time")
    t.fails(lambda: _render(t, {"installCRDs": True, "crds": {"keep": False}}), "crds.keep is not compatible")

def test_webhook_configurations_point_at_the_webhook_service(t):
    res = _render(t)
    svc = res.find(kind = "Service", name = "cert-manager-webhook")
    t.ne(svc, None)
    t.eq(svc.spec.ports[0].targetPort, "https")
    for kind, path in [("MutatingWebhookConfiguration", "/mutate"), ("ValidatingWebhookConfiguration", "/validate")]:
        cfg = res.find(kind = kind)
        t.eq(cfg.metadata.annotations["cert-manager.io/inject-ca-from-secret"], NS + "/cert-manager-webhook-ca")
        ref = cfg.webhooks[0].clientConfig.service
        t.eq((ref.name, ref.namespace, ref.path), (svc.metadata.name, NS, path))

    # The webhook serves a certificate for its Service from that CA Secret.
    args = _container(res, "cert-manager-webhook").args
    t.contains(args, "--dynamic-serving-ca-secret-name=cert-manager-webhook-ca")
    t.contains(args, "--dynamic-serving-dns-names=cert-manager-webhook.$(POD_NAMESPACE).svc")

def test_webhook_url(t):
    res = _render(t, {"webhook": {"url": {"host": "cm-webhook.example.com"}}})
    cc = res.find(kind = "ValidatingWebhookConfiguration").webhooks[0].clientConfig
    t.eq(cc.url, "https://cm-webhook.example.com/validate")
    t.eq(cc.service, None)

def test_leader_election_namespace(t):
    res = _render(t)
    roles = [o for o in res.objects() if o.kind in ("Role", "RoleBinding") and "leaderelection" in o.metadata.name]
    t.eq(len(roles), 4)
    t.eq(sorted(set([o.metadata.namespace for o in roles])), ["kube-system"])
    t.contains(_container(res, "cert-manager").args, "--leader-election-namespace=kube-system")

    res = _render(t, {"global": {"leaderElection": {"namespace": NS}}})
    t.eq(res.find(kind = "Role", name = "cert-manager:leaderelection").metadata.namespace, NS)

def test_rbac_disabled(t):
    res = _render(t, {"global": {"rbac": {"create": False}}})
    t.eq([o.kind for o in res.objects() if o.kind.endswith("Role") or o.kind.endswith("RoleBinding")], [])

def test_auto_approval(t):
    t.ne(_render(t).find(kind = "ClusterRole", name = "cert-manager-controller-approve:cert-manager-io"), None)
    res = _render(t, {"disableAutoApproval": True})
    t.eq(res.find(kind = "ClusterRole", name = "cert-manager-controller-approve:cert-manager-io"), None)
    t.contains(_container(res, "cert-manager").args, "--controllers=-certificaterequests-approver")

def test_cainjector_disabled(t):
    res = _render(t, {"cainjector": {"enabled": False}})
    t.eq([o.metadata.name for o in res.objects() if "cainjector" in o.metadata.name], [])

def test_pod_disruption_budgets(t):
    t.eq(_render(t).find(kind = "PodDisruptionBudget"), None)
    res = _render(t, {
        "podDisruptionBudget": {"enabled": True},
        "webhook": {"podDisruptionBudget": {"enabled": True, "maxUnavailable": "50%"}},
    })
    t.eq(res.find(kind = "PodDisruptionBudget", name = "cert-manager").spec.minAvailable, 1)
    pdb = res.find(kind = "PodDisruptionBudget", name = "cert-manager-webhook")
    t.eq(pdb.spec.maxUnavailable, "50%")
    t.eq(pdb.spec.minAvailable, None)
    t.eq(pdb.spec.selector.matchLabels, res.find(kind = "Deployment", name = "cert-manager-webhook").spec.selector.matchLabels)

def test_service_monitor_only_when_api_available(t):
    values = {"prometheus": {"servicemonitor": {"enabled": True}}}
    without = _render(t, values)
    t.eq(without.find(kind = "ServiceMonitor"), None)

    res = _render(t, values, api_versions = [MONITORING_API])
    sm = res.find(kind = "ServiceMonitor")
    t.ne(sm, None)
    t.eq(sm.metadata.labels["prometheus"], "default")
    t.eq(sm.spec.endpoints[0]["targetPort"], "http-metrics")

    # Every metrics Service matches the selector.
    exprs = {e["key"]: e["values"] for e in sm.spec.selector["matchExpressions"]}
    for svc in filter(res.objects(), kind = "Service"):
        for k, allowed in exprs.items():
            t.contains(allowed, svc.metadata.labels[k])

    # With a ServiceMonitor, pods drop the prometheus.io annotations.
    t.eq(res.find(kind = "Deployment", name = "cert-manager").spec.template.metadata.annotations, None)
    t.eq(without.find(kind = "Deployment", name = "cert-manager").spec.template.metadata.annotations["prometheus.io/scrape"], "true")
    t.snapshot("servicemonitor", res)

def test_service_monitor_in_another_namespace(t):
    res = _render(t, {"prometheus": {"servicemonitor": {"enabled": True, "namespace": "monitoring"}}}, api_versions = [MONITORING_API])
    sm = res.find(kind = "ServiceMonitor")
    t.eq(sm.metadata.namespace, "monitoring")
    t.eq(sm.spec.namespaceSelector["matchNames"], [NS])

def test_prometheus_disabled(t):
    res = _render(t, {"prometheus": {"enabled": False}})
    t.eq(res.find(kind = "Service", name = "cert-manager"), None)
    t.eq(res.find(kind = "Service", name = "cert-manager-cainjector"), None)
    t.eq([p.name for p in res.find(kind = "Service", name = "cert-manager-webhook").spec.ports], ["https"])
    t.contains(_container(res, "cert-manager-webhook").args, "--metrics-listen-address=0")

def test_config_files(t):
    res = _render(t, {"config": {"logging": {"format": "json"}}})
    cm = res.find(kind = "ConfigMap", name = "cert-manager")
    t.eq(yaml.decode(cm.data["config.yaml"]), {
        "apiVersion": "controller.config.cert-manager.io/v1alpha1",
        "kind": "ControllerConfiguration",
        "logging": {"format": "json"},
    })
    c = _container(res, "cert-manager")
    t.contains(c.args, "--config=/var/cert-manager/config/config.yaml")
    t.eq(c.volumeMounts[0].mountPath, "/var/cert-manager/config")

def test_webhook_secure_port_from_config(t):
    res = _render(t, {"webhook": {"config": {"securePort": 10260}}})
    c = _container(res, "cert-manager-webhook")
    t.eq(c.ports[0].containerPort, 10260)
    t.eq([a for a in c.args if a.startswith("--secure-port")], [])

def test_global_node_selector_wins(t):
    res = _render(t, {"global": {"nodeSelector": {"kubernetes.io/os": "windows", "pool": "infra"}}})
    t.eq(res.find(kind = "Deployment", name = "cert-manager").spec.template.spec.nodeSelector, {
        "kubernetes.io/os": "windows",
        "pool": "infra",
    })

def test_image_reference(t):
    res = _render(t, {
        "imageRegistry": "registry.example.com",
        "imageNamespace": "",
        "image": {"tag": "v1.21.2", "digest": "sha256:" + "0" * 64},
        "webhook": {"image": {"repository": "mirror/webhook"}},
    })
    t.eq(_container(res, "cert-manager").image, "registry.example.com/cert-manager-controller:v1.21.2@sha256:" + "0" * 64)
    t.eq(_container(res, "cert-manager-webhook").image, "mirror/webhook:" + t.package.app_version)
    t.contains(_container(res, "cert-manager").args, "--acme-http01-solver-image=registry.example.com/cert-manager-acmesolver:" + t.package.app_version)

def test_host_network_needs_another_port(t):
    t.fails(lambda: _render(t, {"webhook": {"hostNetwork": True}}), "10250 is the kubelet port")
    res = _render(t, {"webhook": {"hostNetwork": True, "securePort": 10260}})
    spec = res.find(kind = "Deployment", name = "cert-manager-webhook").spec.template.spec
    t.eq((spec.hostNetwork, spec.dnsPolicy), (True, "ClusterFirstWithHostNet"))

def test_unknown_values_are_rejected(t):
    t.fails(lambda: _render(t, {"replicas": 2}), "replicas")

def test_component_names(t):
    # Unit test of a helper with a fake ctx.
    ctx = struct(
        release = struct(name = "x" * 60),
        package = struct(name = "cert-manager"),
        values = struct(fullnameOverride = None),
    )
    name = component_name(ctx, "startupapicheck")
    t.true(len(name) <= 63, name)
    t.true(name.endswith("-startupapicheck"), name)

def test_policy(t):
    # Only the chart's deliberate gaps: no default resources (PIRI002) and no
    # readiness probe on the leader-elected controller and cainjector (PIRI004).
    for res in [_render(t), _render(t, {"crds": {"enabled": True}})]:
        found = sorted(set([(v.rule, v.object) for v in t.policy(res)]))
        t.eq(found, [
            ("PIRI002", "apps/Deployment cert-manager/cert-manager"),
            ("PIRI002", "apps/Deployment cert-manager/cert-manager-cainjector"),
            ("PIRI002", "apps/Deployment cert-manager/cert-manager-webhook"),
            ("PIRI002", "batch/Job cert-manager/cert-manager-startupapicheck"),
            ("PIRI004", "apps/Deployment cert-manager/cert-manager"),
            ("PIRI004", "apps/Deployment cert-manager/cert-manager-cainjector"),
        ])

def test_policy_with_resources(t):
    r = {"requests": {"cpu": "10m", "memory": "64Mi"}, "limits": {"memory": "256Mi"}}
    res = _render(t, {
        "resources": r,
        "webhook": {"resources": r},
        "cainjector": {"resources": r},
        "startupapicheck": {"resources": r},
    })
    t.eq(sorted(set([v.rule for v in t.policy(res)])), ["PIRI004"])
