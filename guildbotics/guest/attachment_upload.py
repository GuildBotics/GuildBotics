"""Read a ticket image inside the command's isolated environment."""

import os
import stat
import sys


def main(path: str, limit: int) -> int:
    try:
        descriptor = os.open(path, os.O_RDONLY | os.O_NONBLOCK)
        with os.fdopen(descriptor, "rb") as source:
            if not stat.S_ISREG(os.fstat(source.fileno()).st_mode):
                return 1
            content = source.read(limit + 1)
    except OSError:
        return 1
    if len(content) > limit:
        return 2
    sys.stdout.buffer.write(content)
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1], int(sys.argv[2])))
