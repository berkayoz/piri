load("@crd//e2e.piri.dev/v1", "Widget")

def main(ctx):
    return [Widget(metadata = {"name": ctx.release.name}, spec = {"size": ctx.values.size})]
