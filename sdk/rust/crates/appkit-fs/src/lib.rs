//! Experimental same-directory replacement for a trusted local directory.
//! No locking, conflict detection, no-overwrite import or power-loss guarantee.

use std::{fs::File, io, path::Path};

/// Write a private sibling ending in `.tmp`, sync it and publish by rename.
/// On Unix, inherit only the ordinary access bits of a regular destination.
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
    #[cfg(unix)]
    copy_access_bits(target, file)?;
    file.sync_all()?;
    pending.persist(target).map_err(|failure| failure.error)?;
    Ok(())
}

#[cfg(unix)]
fn copy_access_bits(target: &Path, file: &File) -> io::Result<()> {
    use std::{fs::Permissions, os::unix::fs::PermissionsExt};

    let metadata = match target.symlink_metadata() {
        Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(()),
        result => result?,
    };
    if metadata.is_file() {
        file.set_permissions(Permissions::from_mode(
            metadata.permissions().mode() & 0o777,
        ))?;
    }
    Ok(())
}
