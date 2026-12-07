"""Member identifiers are directory components on every supported OS."""

import re

_RESERVED = {"con", "prn", "aux", "nul"} | {
    f"{kind}{number}" for kind in ("com", "lpt") for number in range(1, 10)
}


def validate_person_id(value: str) -> str:
    if re.fullmatch(r"[a-z0-9_-]+", value) is None or value in _RESERVED:
        from guildbotics.utils.i18n_tool import t

        raise ValueError(t("member_config.id_requirement"))
    return value
