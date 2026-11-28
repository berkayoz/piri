load("@std//schema", "s")

schema = s.object(
    message = s.string(default = "hello", doc = "ConfigMap content; changing it is an update."),
    replicas = s.int(default = 1, minimum = 0),
    omitReplicas = s.bool(default = False, doc = "Leave spec.replicas to someone else (an autoscaler)."),
    selector = s.string(default = "a", doc = "Deployment selector label; changing it touches an immutable field."),
    extra = s.bool(default = True, doc = "Render an extra ConfigMap (turn off to test pruning)."),
    keepExtra = s.bool(default = False, doc = "Annotate the extra ConfigMap with piri.dev/prune: false."),
    password = s.string(default = "s3cr3t-value", sensitive = True),
    migrate = s.object(
        enabled = s.bool(default = True),
        sleep = s.int(default = 0, minimum = 0),
        fail = s.bool(default = False),
    ),
    smoke = s.object(
        enabled = s.bool(default = True),
        fail = s.bool(default = False),
    ),
    uninstallJob = s.bool(default = True),
)
