#![cfg(unix)]

use appkit_fs::replace;
use appkit_fs_conformance::{Policy, check, staged};
use std::{
    fs,
    io::{self, Write},
    os::unix::fs::{PermissionsExt, symlink},
};

#[test]
fn tempfile_preserving_adapter() {
    let report = check(
        |path, data| {
            replace(path, |out| {
                out.write_all(data)?;
                staged()
            })
        },
        Policy::Preserve,
    );
    assert_eq!((report.exit_leftovers, report.directory_leftovers), (1, 0));
}

#[test]
fn replaces_the_link_without_copying_its_referents_permissions() -> io::Result<()> {
    let dir = tempfile::tempdir()?;
    let other = dir.path().join("other");
    let link = dir.path().join("link");
    fs::write(&other, "unchanged")?;
    fs::set_permissions(&other, fs::Permissions::from_mode(0o644))?;
    symlink(&other, &link)?;
    replace(&link, |file| {
        assert!(fs::read_dir(dir.path())?.any(|entry| {
            entry
                .unwrap()
                .path()
                .extension()
                .is_some_and(|ext| ext == "tmp")
        }));
        file.write_all(b"new")
    })?;
    assert_eq!(fs::read(other)?, b"unchanged");
    assert_eq!(fs::read(&link)?, b"new");
    assert_eq!(link.metadata()?.permissions().mode() & 0o7777, 0o600);
    Ok(())
}
