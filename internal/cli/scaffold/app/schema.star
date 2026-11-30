load("@std//schema", "s")

schema = s.object(
    replicas = s.int(default = 1, minimum = 0, doc = "Number of pods."),
    image = s.object(
        repository = s.string(default = "nginx"),
        tag = s.string(
            default = "",
            doc = "Image tag. Empty means the package appVersion.",
        ),
    ),
    port = s.int(default = 8080, minimum = 1, maximum = 65535, doc = "Container port."),
    resources = s.k8s(
        "core/v1",
        "ResourceRequirements",
        default = {
            "requests": {"cpu": "50m", "memory": "64Mi"},
            "limits": {"memory": "128Mi"},
        },
    ),
)
