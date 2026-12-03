load("//lib/app.star", "deployment", "service")

def main(ctx: Ctx) -> list[Any]:
    return [
        deployment(ctx),
        service(ctx),
    ]
