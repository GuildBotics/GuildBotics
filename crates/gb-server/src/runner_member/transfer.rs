//! File exchange for per-run copies and the versioned guest code.
use std::io;
use std::path::{Component, Path};

pub fn pack(path: &Path) -> io::Result<Vec<u8>> {
    let gzip = flate2::write::GzEncoder::new(Vec::new(), flate2::Compression::fast());
    let mut tar = tar::Builder::new(gzip);
    tar.follow_symlinks(false);
    append(&mut tar, path, path)?;
    tar.into_inner()?.finish()
}

fn append(tar: &mut tar::Builder<impl io::Write>, root: &Path, path: &Path) -> io::Result<()> {
    for entry in std::fs::read_dir(path)? {
        let entry = entry?;
        let kind = entry.file_type()?;
        let source = entry.path();
        let name = source.strip_prefix(root).map_err(io::Error::other)?;
        if kind.is_dir() {
            tar.append_dir(name, &source)?;
            append(tar, root, &source)?;
        } else if kind.is_file() {
            let mut file = std::fs::File::open(&source)?;
            tar.append_file(name, &mut file)?;
        }
    }
    Ok(())
}

pub fn unpack(encoded: &[u8], root: &Path, max_bytes: u64) -> io::Result<()> {
    let mut archive = tar::Archive::new(flate2::read::GzDecoder::new(encoded));
    let mut remaining = max_bytes;
    let mut count = 0;
    for entry in archive.entries()? {
        let mut entry = entry?;
        let name = entry.path()?;
        count += 1;
        if count > 200_000
            || name.as_os_str().is_empty()
            || !name
                .components()
                .all(|part| matches!(part, Component::Normal(_)))
            || name.to_string_lossy().contains(['\\', ':'])
        {
            return Err(io::Error::other("invalid member archive path"));
        }
        let size = entry.size();
        remaining = remaining
            .checked_sub(size)
            .ok_or_else(|| io::Error::other("member archive exceeds size limit"))?;
        let target = root.join(name);
        let kind = entry.header().entry_type();
        if kind.is_dir() {
            std::fs::create_dir_all(&target)?;
        } else if kind.is_file() {
            let parent = target
                .parent()
                .ok_or_else(|| io::Error::other("missing archive parent"))?;
            std::fs::create_dir_all(parent)?;
            let mut output = std::fs::File::create_new(&target)?;
            io::copy(&mut entry, &mut output)?;
            #[cfg(unix)]
            {
                use std::os::unix::fs::PermissionsExt;
                output.set_permissions(std::fs::Permissions::from_mode(
                    entry.header().mode()? & 0o777,
                ))?;
            }
        } else {
            return Err(io::Error::other("invalid member archive entry"));
        }
    }
    Ok(())
}
