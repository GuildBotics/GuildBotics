use std::{
    fs,
    path::{Path, PathBuf},
    process::Command,
    sync::Mutex,
};

pub struct OutputMarker {
    marker: &'static [u8],
    pending: Mutex<Option<Vec<u8>>>,
}

impl OutputMarker {
    pub fn new(marker: &'static [u8]) -> Self {
        Self {
            marker,
            pending: Mutex::new(Some(Vec::new())),
        }
    }

    pub fn observed(&self, chunk: &[u8]) -> bool {
        let mut state = self.pending.lock().unwrap();
        let Some(pending) = &mut *state else {
            return false;
        };
        pending.extend_from_slice(chunk);
        if pending
            .windows(self.marker.len())
            .any(|part| part == self.marker)
        {
            *state = None;
            true
        } else {
            let discard = pending.len().saturating_sub(self.marker.len() - 1);
            pending.drain(..discard);
            false
        }
    }
}

pub fn sandboxes(home: &Path) -> Vec<PathBuf> {
    match fs::read_dir(home.join("sandboxes")) {
        Ok(entries) => entries
            .map(|entry| entry.unwrap().path())
            .filter(|path| {
                path.file_name()
                    .unwrap()
                    .to_string_lossy()
                    .starts_with("guildbotics-")
            })
            .collect(),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => vec![],
        Err(error) => panic!("cannot inspect runtime VM directories: {error}"),
    }
}

/// Lists the regular files under `root` that hold any of `marks`. The runtime's disks
/// are large sparse files: their holes read as zeros, so only their data is
/// read, in blocks overlapping by the longest mark's length.
const SCAN: &str = r#"
import errno, os, sys
marks = [mark.encode() for mark in sys.argv[1:-1]]
keep = max(map(len, marks)) - 1
def holds(path):
    f = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    try:
        size, pos = os.fstat(f).st_size, 0
        while pos < size:
            try:
                start = os.lseek(f, pos, os.SEEK_DATA)
            except OSError as error:
                if error.errno == errno.ENXIO:
                    return False
                raise
            pos = os.lseek(f, start, os.SEEK_HOLE)
            os.lseek(f, start, os.SEEK_SET)
            tail = b""
            while start < pos:
                data = os.read(f, min(64 << 20, pos - start))
                if not data:
                    break
                block = tail + data
                if any(mark in block for mark in marks):
                    return True
                start += len(data)
                tail = block[max(len(block) - keep, 0):]
        return False
    finally:
        os.close(f)
for root, _, files in os.walk(sys.argv[-1]):
    for name in files:
        path = os.path.join(root, name)
        if os.path.isfile(path) and not os.path.islink(path) and holds(path):
            print(path)
"#;

pub fn disk_matches(root: &Path, mark: &str) -> Vec<PathBuf> {
    disk_matches_any(root, &[mark.to_owned()])
}

pub fn disk_matches_any(root: &Path, marks: &[String]) -> Vec<PathBuf> {
    assert!(marks.iter().all(|mark| !mark.is_empty()));
    let output = Command::new("python3")
        .args(["-I", "-c", SCAN])
        .args(marks)
        .arg(root)
        .output()
        .unwrap();
    assert!(
        output.status.success(),
        "disk scan failed under {}: {}",
        root.display(),
        String::from_utf8_lossy(&output.stderr),
    );
    String::from_utf8(output.stdout)
        .unwrap()
        .lines()
        .map(PathBuf::from)
        .collect()
}

/// Waits for the one live VM's exec log and hard-links it into `into`: the
/// link keeps what the runtime writes to it, before and after, once the VM's
/// directory is removed. `None` when the run ended before a VM wrote one.
pub fn hold_exec_log(
    home: &Path,
    into: &Path,
    ended: &std::sync::atomic::AtomicBool,
) -> Option<PathBuf> {
    loop {
        let finished = ended.load(std::sync::atomic::Ordering::Acquire);
        let live = sandboxes(home);
        assert!(live.len() <= 1, "expected one VM while holding its log");
        if let Some(vm) = live.first()
            && fs::hard_link(vm.join("logs/exec.log"), into.join("exec.log")).is_ok()
        {
            return Some(into.join("exec.log"));
        }
        if finished {
            return None;
        }
        std::thread::sleep(std::time::Duration::from_millis(10));
    }
}

/// A held exec log's chunks, of one output stream or of all lines, joined so
/// that a value split across chunks is found whole.
pub fn log_text(path: &Path, stream: Option<&str>) -> String {
    String::from_utf8_lossy(&fs::read(path).unwrap())
        .lines()
        .filter_map(
            |line| match serde_json::from_str::<serde_json::Value>(line) {
                Ok(entry) if stream.is_none_or(|stream| entry["s"] == stream) => {
                    entry["d"].as_str().map(str::to_owned)
                }
                Ok(_) => None,
                Err(_) => stream.is_none().then(|| format!("{line}\n")),
            },
        )
        .collect()
}

/// While a VM is live, the positive control is on its writable disk alone and
/// no form of the login is anywhere in the runtime's storage.
pub fn assert_private_disk(home: &Path, canary: &str, logins: &[String]) {
    let live = sandboxes(home);
    assert_eq!(live.len(), 1, "expected one VM while scanning");
    // The VM's writable disk, which a boot from a checkpoint names after it.
    let found = disk_matches(&live[0], canary);
    assert!(
        matches!(&found[..], [disk] if disk.parent() == Some(&*live[0])
            && disk.file_name().unwrap().to_string_lossy().starts_with("upper")),
        "the disk canary is not on the VM's writable disk alone: {found:?}"
    );
    assert!(
        disk_matches_any(home, logins).is_empty(),
        "a login reached the runtime disk"
    );
}
