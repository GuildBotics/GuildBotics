import subprocess
import sys
from pathlib import Path


def test_attachment_reader_preserves_binary_and_rejects_large_or_unreadable_files(
    tmp_path: Path,
) -> None:
    image = tmp_path / "画面 [1].png"
    content = b"\x89PNG\r\n\x1a\n\x00\xff"
    image.write_bytes(content)

    def read(path: Path, limit: int) -> subprocess.CompletedProcess[bytes]:
        return subprocess.run(
            [
                sys.executable,
                "-m",
                "guildbotics.guest.attachment_upload",
                str(path),
                str(limit),
            ],
            capture_output=True,
            check=False,
        )

    result = read(image, len(content))
    assert result.returncode == 0
    assert result.stdout == content

    oversized = read(image, len(content) - 1)
    assert oversized.returncode == 2
    assert oversized.stdout == b""
    assert read(tmp_path, len(content)).returncode == 1
    assert read(tmp_path / "missing.png", len(content)).returncode == 1
