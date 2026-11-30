//! File exchange for per-run copies and the versioned guest code.
use cap_fs_ext::{DirExt, FollowSymlinks, OpenOptionsFollowExt};
use cap_std::fs::{Dir, OpenOptions};
use std::io;
use std::path::{Component, Path};

pub fn pack(path: &Path) -> io::Result<Vec<u8>> {
    let gzip = flate2::write::GzEncoder::new(Vec::new(), flate2::Compression::fast());
    let mut tar = tar::Builder::new(gzip);
    tar.follow_symlinks(false);
    let directory = gb_base::host_path::open_directory(path, false).map_err(io::Error::other)?;
    append(&mut tar, &directory, Path::new(""))?;
    tar.into_inner()?.finish()
}

fn append(tar: &mut tar::Builder<impl io::Write>, dir: &Dir, path: &Path) -> io::Result<()> {
    for entry in dir.entries()? {
        let entry = entry?;
        let kind = entry.file_type()?;
        let leaf = entry.file_name();
        let name = path.join(&leaf);
        if kind.is_dir() {
            let directory = dir.open_dir_nofollow(&leaf)?;
            let mut header = tar::Header::new_gnu();
            header.set_entry_type(tar::EntryType::Directory);
            header.set_size(0);
            header.set_mode(0o755);
            tar.append_data(&mut header, &name, io::empty())?;
            append(tar, &directory, &name)?;
        } else if kind.is_file() {
            let mut file = open_regular(dir, Path::new(&leaf))?;
            tar.append_file(name, &mut file)?;
        }
    }
    Ok(())
}

pub(super) fn open_regular(dir: &Dir, path: &Path) -> io::Result<std::fs::File> {
    let mut options = OpenOptions::new();
    options.read(true).follow(FollowSymlinks::No);
    #[cfg(unix)]
    {
        use cap_std::fs::OpenOptionsExt;
        options.custom_flags(libc::O_NONBLOCK);
    }
    let file = dir.open_with(path, &options)?;
    if !file.metadata()?.is_file() {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "expected a regular file",
        ));
    }
    Ok(file.into_std())
}

pub(super) fn copy_session(
    source: &Path,
    target: &Path,
    patterns: &[String],
    id: &str,
) -> io::Result<bool> {
    let directory =
        gb_base::host_path::open_directory(source, false).map_err(std::io::Error::other)?;
    copy_selected_session(&directory, target, patterns, id)
}

fn copy_selected_session(
    source: &cap_std::fs::Dir,
    target: &Path,
    patterns: &[String],
    id: &str,
) -> io::Result<bool> {
    let mut copied = false;
    for entry in source.entries()? {
        let entry = entry?;
        let kind = entry.file_type()?;
        let name = entry.file_name();
        let dest = target.join(&name);
        let matches = patterns.iter().any(|pattern| {
            session_path_matches(pattern, &name.to_string_lossy(), id, kind.is_dir())
        });
        if kind.is_dir() {
            let dir = source.open_dir_nofollow(&name)?;
            if matches {
                copied |= copy_directory(&dir, &dest)?;
            } else {
                copied |= copy_selected_session(&dir, &dest, patterns, id)?;
            }
        } else if matches && kind.is_file() {
            copied |= copy_input_file(source, Path::new(&name), &dest)?;
        }
    }
    Ok(copied)
}

pub(super) fn session_path_matches(pattern: &str, name: &str, id: &str, directory: bool) -> bool {
    if directory != pattern.ends_with('/') {
        return false;
    }
    let pattern = pattern.trim_end_matches('/').replace("{id}", id);
    match pattern.split_once('*') {
        Some((prefix, suffix)) => name
            .strip_prefix(prefix)
            .is_some_and(|rest| rest.ends_with(suffix)),
        None => name == pattern,
    }
}

#[cfg(feature = "server")]
pub(super) fn copy(source: &Path, target: &Path) -> std::io::Result<()> {
    let metadata = std::fs::symlink_metadata(source)?;
    if metadata.is_dir() {
        let dir =
            gb_base::host_path::open_directory(source, false).map_err(std::io::Error::other)?;
        copy_directory(&dir, target)?;
    } else if metadata.is_file() {
        let parent = source
            .parent()
            .ok_or_else(|| std::io::Error::other("missing source directory"))?;
        let name = source
            .file_name()
            .ok_or_else(|| std::io::Error::other("missing source filename"))?;
        let dir =
            gb_base::host_path::open_directory(parent, false).map_err(std::io::Error::other)?;
        copy_input_file(&dir, Path::new(name), target)?;
    }
    Ok(())
}

fn copy_directory(dir: &Dir, target: &Path) -> io::Result<bool> {
    std::fs::create_dir_all(target)?;
    let mut copied = false;
    for entry in dir.entries()? {
        let entry = entry?;
        let name = entry.file_name();
        let target = target.join(&name);
        let kind = entry.file_type()?;
        if kind.is_dir() {
            copied |= copy_directory(&dir.open_dir_nofollow(name)?, &target)?;
        } else if kind.is_file() {
            copied |= copy_input_file(dir, Path::new(&name), &target)?;
        }
    }
    Ok(copied)
}

fn copy_input_file(dir: &Dir, name: &Path, target: &Path) -> io::Result<bool> {
    let mut source = open_regular(dir, name)?;
    std::fs::create_dir_all(
        target
            .parent()
            .ok_or_else(|| std::io::Error::other("missing input directory"))?,
    )?;
    let mut output = std::fs::File::create_new(target)?;
    let copied = io::copy(&mut source, &mut output)?;
    output.set_permissions(source.metadata()?.permissions())?;
    Ok(copied > 0)
}

pub fn copy_state_file(source: &Path, target: &Path) -> io::Result<()> {
    let result = (|| -> io::Result<()> {
        let parent = source.parent().expect("state file parent");
        let leaf = source.file_name().expect("state file name");
        let dir = gb_base::host_path::open_directory(parent, false).map_err(io::Error::other)?;
        if !dir.symlink_metadata(leaf)?.is_file() {
            return Ok(());
        }
        let mut source = open_regular(&dir, Path::new(leaf))?;
        io::copy(&mut source, &mut std::fs::File::create_new(target)?)?;
        Ok(())
    })();
    match result {
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
        result => result,
    }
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

#[cfg(all(test, unix))]
mod tests {
    use super::*;

    #[test]
    fn transfers_only_regular_files_and_keeps_the_archive_within_its_directory() {
        let root = tempfile::tempdir().unwrap();
        let source = root.path().join("source");
        let target = root.path().join("target");
        std::fs::create_dir_all(source.join("state")).unwrap();
        std::fs::create_dir(&target).unwrap();
        std::fs::write(source.join("state/log"), b"session state").unwrap();
        std::os::unix::fs::symlink("state/log", source.join("alias")).unwrap();
        let returned = pack(&source).unwrap();
        unpack(&returned, &target, 100).unwrap();
        assert_eq!(
            std::fs::read(target.join("state/log")).unwrap(),
            b"session state"
        );
        assert!(!target.join("alias").exists());
        copy_state_file(&source.join("alias"), &target.join("alias")).unwrap();
        assert!(!target.join("alias").exists());
    }
}
