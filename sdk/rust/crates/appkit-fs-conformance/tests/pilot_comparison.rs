//! Same checks for unmodified crates, policy adapters and negative controls.
#![cfg(unix)]

use appkit_fs_conformance::{Policy, check, staged};
use atomic_write_file::AtomicWriteFile;
use std::{
    fs,
    io::{self, Write},
    os::unix::fs::{OpenOptionsExt, PermissionsExt},
    path::Path,
};
use tempfile::NamedTempFile;

fn raw_tempfile(path: &Path, data: &[u8]) -> io::Result<()> {
    // Deliberately pass the empty parent through for the bare name.
    let mut tmp = NamedTempFile::new_in(path.parent().unwrap())?;
    tmp.write_all(data)?;
    staged()?;
    tmp.persist(path)?;
    Ok(())
}

#[test]
fn tempfile_raw() {
    let report = check(raw_tempfile, Policy::Private);
    assert_eq!((report.exit_leftovers, report.directory_leftovers), (1, 0));
}

#[test]
fn atomic_write_file_raw() {
    let report = check(
        |path, data| {
            let mut file = AtomicWriteFile::open(path)?;
            file.write_all(data)?;
            staged()?;
            file.commit()
        },
        Policy::System,
    );
    // Record the failed-commit leak independently of normal drop cleanup.
    assert_eq!((report.exit_leftovers, report.directory_leftovers), (1, 1));
}

#[test]
fn atomic_write_file_adapted() {
    let report = check(
        |path, data| {
            if path.is_dir() {
                return Err(io::ErrorKind::IsADirectory.into());
            }
            let mut file = AtomicWriteFile::options().mode(0o600).open(path)?;
            file.write_all(data)?;
            staged()?;
            let bits = file.as_file().metadata()?.permissions().mode() & 0o777;
            file.as_file()
                .set_permissions(fs::Permissions::from_mode(bits))?;
            file.commit()
        },
        Policy::Preserve,
    );
    assert_eq!((report.exit_leftovers, report.directory_leftovers), (1, 0));
}

#[test]
#[should_panic(expected = "unexpected child exit")]
fn rejects_empty_parent_lookup() {
    check(
        |path, data| {
            fs::metadata(path.parent().unwrap_or(Path::new(".")))?;
            raw_tempfile(path, data)
        },
        Policy::Private,
    );
}

#[test]
#[should_panic(expected = "original lost on error")]
fn rejects_in_place_write() {
    check(
        |path, data| {
            if data == b"partial" {
                fs::write(path, data)?;
                return staged();
            }
            raw_tempfile(path, data)
        },
        Policy::Private,
    );
}

#[test]
#[should_panic(expected = "permission policy")]
fn rejects_lost_permissions() {
    check(raw_tempfile, Policy::Preserve);
}

#[test]
#[should_panic(expected = "unknown first version")]
fn rejects_unknown_concurrent_content() {
    check(
        |path, data| {
            if data.len() > 1024 {
                staged()?;
                fs::write(path, b"invalid")?;
                return Ok(());
            }
            raw_tempfile(path, data)
        },
        Policy::Private,
    );
}
