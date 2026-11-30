load("//lib/app.star", "deployment", "service")

def main(ctx):
    return [
        deployment(ctx),
        service(ctx),
    ]
