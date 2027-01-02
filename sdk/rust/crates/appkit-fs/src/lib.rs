//! Experimental same-directory replacement for a trusted local directory.
//! No locking, conflict detection, no-overwrite import or power-loss guarantee.

use std::{fs::File, io, path::Path};

/// Write a private sibling ending in `.tmp`, sync it and publish by rename.
/// On Unix, inherit only the ordinary access bits of a regular destination.
/// A symlink is replaced as a directory entry without following the link.
/// Refuse observed directories and special files. The caller must prevent
/// changes to the destination type between inspection and publication.
/// Ownership, ACLs and extended attributes are outside this prototype.
pub fn replace<E: From<io::Error>>(
    target: &Path,
    write: impl FnOnce(&mut File) -> Result<(), E>,
) -> Result<(), E> {
    let directory = match target.parent() {
        Some(dir) if !dir.as_os_str().is_empty() => dir,
        _ => Path::new("."),
    };
    let mut pending = tempfile::Builder::new()
        .suffix(".tmp")
        .tempfile_in(directory)?;
    let file = pending.as_file_mut();
    write(file)?;
    check_destination(target, file)?;
    file.sync_all()?;
    pending.persist(target).map_err(|failure| failure.error)?;
    Ok(())
}

fn check_destination(target: &Path, _file: &File) -> io::Result<()> {
    let metadata = match target.symlink_metadata() {
        Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(()),
        result => result?,
    };
    if metadata.is_symlink() {
        return Ok(());
    }
    if !metadata.is_file() {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "replacement requires a regular file or symlink",
        ));
    }
    #[cfg(unix)]
    {
        use std::{fs::Permissions, os::unix::fs::PermissionsExt};
        _file.set_permissions(Permissions::from_mode(
            metadata.permissions().mode() & 0o777,
        ))?;
    }
    Ok(())
}
