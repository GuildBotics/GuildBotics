"""Run the CodeQL command from the registered repository's default branch."""

COMMAND_METADATA = {
    "description": {
        "en": "Complete the CodeQL analysis, hand its findings to members, and dismiss or reopen alerts on verified grounds.",
        "ja": "CodeQL の解析を完了させ、指摘をメンバーへ渡し、確かめた根拠に基づいて Dismiss と Reopen を行います。",
    },
    "routine": True,
}

SCRIPT = ".agents/skills/resolve-codeql-alerts/resolve-codeql-alerts.py"


async def main(context):
    member = context.get_member_service()
    # Only one repository may supply code for this registration.
    [repo] = await member.registered("repositories")
    name = repo["repository"]
    tips = await member.registered("branches", repository=name)
    commit = tips[repo["branch"]]
    source = f"{name}@{commit}:{SCRIPT}"
    try:
        script = await member.registered(
            "file", repository=name, commit=commit, path=SCRIPT
        )
        if script is None:
            raise FileNotFoundError(SCRIPT)
        module = {"__name__": "resolve_codeql_alerts"}
        exec(compile(script, source, "exec"), module)
        report = await module["main"](context)
    except Exception as error:
        raise RuntimeError(f"{source}\n{error}") from error
    return f"{source}\n{report}"
