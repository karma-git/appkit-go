//! Pilot comparison tests for AppKit-11 (`docs/adr/11-rust.md`).
//!
//! Runs the exact same `appkit-fs-conformance` suite against:
//! 1. Buggy baseline writers (proving the suite catches real defects).
//! 2. `tempfile::NamedTempFile::persist` (raw with bare-path normalization, and adapted).
//! 3. `atomic_write_file::AtomicWriteFile` (raw, and adapted for owner-only creation + cleanup).

use std::fs;
use std::io::{self, Write};
use std::path::Path;

use appkit_fs_conformance::{
    AtomicFileWriter, CreationModePolicy, FnWriter, ReplacementModePolicy, SuiteConfig,
    TempFilePolicy, assert_conformance, check_error_and_abort, check_path_variants, run_suite,
};
use atomic_write_file::AtomicWriteFile;
use tempfile::NamedTempFile;

/// Resolves the directory in which a sibling temp file should be created.
///
/// `Path::parent()` returns `Some("")` (not `None`) for bare filenames like `session.json`
/// or `out.svg`. Passing `""` to `fs::create_dir_all`, `fs::metadata`, or directory `open`
/// fails with `ENOENT`. Both Lalia (PR #33) and Stream Desk (PR #16) hit this edge case.
fn parent_dir_normalized(path: &Path) -> &Path {
    match path.parent() {
        Some(parent) if !parent.as_os_str().is_empty() => parent,
        _ => Path::new("."),
    }
}

/// Raw `tempfile` adapter: normalizes bare parent paths; uses `NamedTempFile::new_in`
/// and `persist` directly without permission-preservation logic.
struct TempfileRawWriter;

impl AtomicFileWriter for TempfileRawWriter {
    fn write_bytes(&self, path: &Path, bytes: &[u8]) -> io::Result<()> {
        let dir = parent_dir_normalized(path);
        let mut tmp = NamedTempFile::new_in(dir)?;
        tmp.write_all(bytes)?;
        tmp.flush()?;
        tmp.persist(path).map_err(|e| e.error)?;
        Ok(())
    }

    fn write_stream(
        &self,
        path: &Path,
        write_fn: &mut dyn FnMut(&mut dyn Write) -> io::Result<()>,
    ) -> Option<io::Result<()>> {
        let dir = parent_dir_normalized(path);
        let res = (|| {
            let mut tmp = NamedTempFile::new_in(dir)?;
            write_fn(tmp.as_file_mut())?;
            tmp.flush()?;
            tmp.persist(path).map_err(|e| e.error)?;
            Ok(())
        })();
        Some(res)
    }
}

/// Adapted `tempfile` writer: adds bare-path normalization AND preserves regular Unix
/// permission bits when replacing an existing file while keeping new files `0o600`.
struct TempfilePreservingWriter;

impl TempfilePreservingWriter {
    fn copy_existing_permissions(target: &Path, tmp: &NamedTempFile) -> io::Result<()> {
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            if let Ok(meta) = fs::metadata(target) {
                let mode = meta.permissions().mode() & 0o777;
                tmp.as_file()
                    .set_permissions(fs::Permissions::from_mode(mode))?;
            }
        }
        #[cfg(not(unix))]
        {
            let _ = (target, tmp);
        }
        Ok(())
    }
}

impl AtomicFileWriter for TempfilePreservingWriter {
    fn write_bytes(&self, path: &Path, bytes: &[u8]) -> io::Result<()> {
        let dir = parent_dir_normalized(path);
        let mut tmp = NamedTempFile::new_in(dir)?;
        Self::copy_existing_permissions(path, &tmp)?;
        tmp.write_all(bytes)?;
        tmp.flush()?;
        tmp.persist(path).map_err(|e| e.error)?;
        Ok(())
    }

    fn write_stream(
        &self,
        path: &Path,
        write_fn: &mut dyn FnMut(&mut dyn Write) -> io::Result<()>,
    ) -> Option<io::Result<()>> {
        let dir = parent_dir_normalized(path);
        let res = (|| {
            let mut tmp = NamedTempFile::new_in(dir)?;
            Self::copy_existing_permissions(path, &tmp)?;
            write_fn(tmp.as_file_mut())?;
            tmp.flush()?;
            tmp.persist(path).map_err(|e| e.error)?;
            Ok(())
        })();
        Some(res)
    }
}

/// Raw `atomic-write-file` adapter: calls `AtomicWriteFile::open` and `commit()` directly
/// without any custom path, permission, or commit-error cleanup logic.
struct AtomicWriteFileRawWriter;

impl AtomicFileWriter for AtomicWriteFileRawWriter {
    fn write_bytes(&self, path: &Path, bytes: &[u8]) -> io::Result<()> {
        let mut file = AtomicWriteFile::open(path)?;
        file.write_all(bytes)?;
        file.commit()
    }

    fn write_stream(
        &self,
        path: &Path,
        write_fn: &mut dyn FnMut(&mut dyn Write) -> io::Result<()>,
    ) -> Option<io::Result<()>> {
        let res = (|| {
            let mut file = AtomicWriteFile::open(path)?;
            write_fn(&mut file)?;
            file.commit()
        })();
        Some(res)
    }
}

/// Adapted `atomic-write-file` writer:
/// 1. Rejects directory targets before opening a staging file (working around the
///    leftover temp file observed when `AtomicWriteFile::commit` fails with `EISDIR`).
/// 2. Restricts newly created files to `0o600` while letting `atomic-write-file`
///    preserve existing permissions on replacement.
struct AtomicWriteFileAdaptedWriter;

impl AtomicWriteFileAdaptedWriter {
    fn prepare(target: &Path) -> io::Result<AtomicWriteFile> {
        if let Ok(meta) = fs::metadata(target)
            && meta.is_dir()
        {
            return Err(io::Error::new(
                io::ErrorKind::IsADirectory,
                "target path is a directory",
            ));
        }
        let existed = target.exists();
        let file = AtomicWriteFile::open(target)?;
        #[cfg(unix)]
        if !existed {
            use std::os::unix::fs::PermissionsExt;
            file.as_file()
                .set_permissions(fs::Permissions::from_mode(0o600))?;
        }
        #[cfg(not(unix))]
        let _ = existed;
        Ok(file)
    }
}

impl AtomicFileWriter for AtomicWriteFileAdaptedWriter {
    fn write_bytes(&self, path: &Path, bytes: &[u8]) -> io::Result<()> {
        let mut file = Self::prepare(path)?;
        file.write_all(bytes)?;
        file.commit()
    }

    fn write_stream(
        &self,
        path: &Path,
        write_fn: &mut dyn FnMut(&mut dyn Write) -> io::Result<()>,
    ) -> Option<io::Result<()>> {
        let res = (|| {
            let mut file = Self::prepare(path)?;
            write_fn(&mut file)?;
            file.commit()
        })();
        Some(res)
    }
}

/// Self-test: a writer using `path.parent().unwrap_or(Path::new("."))` and checking
/// parent directory metadata/existence fails on bare filenames because
/// `Path::new("bare.dat").parent()` returns `Some("")`, not `None`.
#[test]
fn catches_bare_filename_empty_parent_bug() {
    let buggy = FnWriter::new(|path: &Path, bytes: &[u8]| {
        let dir = path.parent().unwrap_or_else(|| Path::new("."));
        // Mirrors the exact Lalia PR #33 / Stream Desk PR #16 failure mode:
        // calling fs::create_dir_all / fs::metadata on Some("") fails with ENOENT.
        fs::metadata(dir)?;
        let mut tmp = NamedTempFile::new_in(dir)?;
        tmp.write_all(bytes)?;
        tmp.persist(path).map_err(|e| e.error)?;
        Ok(())
    });

    let err = check_path_variants(&buggy)
        .expect_err("expected conformance suite to catch Path::parent() == Some(\"\") bug");
    assert_eq!(err.scenario, "path_variants");
    assert!(
        err.message.contains("bare create failed"),
        "unexpected error: {err}"
    );
}

/// Self-test: a naive truncate-in-place writer fails scenario B when a mid-write error occurs.
#[test]
fn catches_non_atomic_truncate_on_write_error() {
    struct NaiveTruncateWriter;

    impl AtomicFileWriter for NaiveTruncateWriter {
        fn write_bytes(&self, path: &Path, bytes: &[u8]) -> io::Result<()> {
            fs::write(path, bytes)
        }

        fn write_stream(
            &self,
            path: &Path,
            write_fn: &mut dyn FnMut(&mut dyn Write) -> io::Result<()>,
        ) -> Option<io::Result<()>> {
            let res = (|| {
                let mut f = fs::File::create(path)?;
                write_fn(&mut f)
            })();
            Some(res)
        }
    }

    let err = check_error_and_abort(&NaiveTruncateWriter, &SuiteConfig::default())
        .expect_err("expected conformance suite to catch corrupted target on mid-write error");
    assert_eq!(err.scenario, "error_and_abort");
    assert!(
        err.message.contains("content mismatch"),
        "unexpected error: {err}"
    );
}

/// Pilot comparison: raw `tempfile` (`NamedTempFile::persist`) with parent normalization.
#[test]
fn pilot_tempfile_raw_behavior() {
    // Passes owner-only-always policy: NamedTempFile always creates 0o600 files,
    // cleans up its temp file on drop AND on persist failure, and replaces existing
    // files with the 0o600 temp file mode.
    let report = assert_conformance(&TempfileRawWriter, &SuiteConfig::owner_only_always());
    assert!(report.bare_and_dot_equivalent);
    assert!(report.stream_error_tested);
    assert!(report.invalid_target_leftover_files.is_empty());
    assert!(report.stream_error_leftover_files.is_empty());
    assert!(report.abort_leftover_files.is_empty());
    assert!(report.concurrent_writes_completed >= 120);
    assert!(report.concurrent_reads_verified > 0);

    #[cfg(unix)]
    {
        assert_eq!(report.observed_created_mode, Some(0o600));
        assert_eq!(report.existing_mode_before_replace, Some(0o640));
        // Raw tempfile tightens existing 0o640 permissions to 0o600 unless adapted.
        assert_eq!(report.observed_replaced_mode, Some(0o600));

        let err = run_suite(&TempfileRawWriter, &SuiteConfig::owner_only_preserving())
            .expect_err("raw tempfile must fail PreserveExisting without adapter permission copy");
        assert_eq!(err.scenario, "permissions");
    }
}

/// Pilot comparison: adapted `tempfile` with parent normalization + permission preservation.
#[test]
fn pilot_tempfile_adapted_passes_owner_only_preserving() {
    let report = assert_conformance(
        &TempfilePreservingWriter,
        &SuiteConfig::owner_only_preserving(),
    );
    assert!(report.bare_and_dot_equivalent);
    assert!(report.stream_error_tested);
    assert!(report.invalid_target_leftover_files.is_empty());
    assert!(report.stream_error_leftover_files.is_empty());
    assert!(report.abort_leftover_files.is_empty());
    assert!(report.concurrent_writes_completed >= 120);
    assert!(report.concurrent_reads_verified > 0);

    #[cfg(unix)]
    {
        assert_eq!(report.observed_created_mode, Some(0o600));
        assert_eq!(report.observed_replaced_mode, Some(0o640));
    }
}

/// Pilot comparison: raw `atomic-write-file` (`AtomicWriteFile::open` + `commit`).
#[test]
fn pilot_atomic_write_file_raw_behavior() {
    // Raw atomic-write-file handles bare filenames natively, cleans up temp files on
    // mid-write errors and panic unwinds before commit(), passes concurrent replacement,
    // creates files with umask default, and preserves existing permissions on replacement.
    //
    // Finding: when commit() itself fails on rename (e.g. target is an existing directory),
    // atomic-write-file v0.3.1 leaves its hidden temp file (`.occupied-dir.<rand>`) behind.
    let mut observe_leftovers = SuiteConfig::umask_preserving();
    observe_leftovers.temp_files_on_error = TempFilePolicy::RecordOnly;
    let report = assert_conformance(&AtomicWriteFileRawWriter, &observe_leftovers);
    assert!(report.bare_and_dot_equivalent);
    assert!(report.stream_error_tested);
    assert!(
        report.stream_error_leftover_files.is_empty(),
        "mid-write drop cleaned up temp file"
    );
    assert!(
        report.abort_leftover_files.is_empty(),
        "panic unwind drop cleaned up temp file"
    );
    assert!(
        !report.invalid_target_leftover_files.is_empty(),
        "expected atomic-write-file v0.3.1 to leave temp file on failed commit() onto directory"
    );
    assert!(report.concurrent_writes_completed >= 120);
    assert!(report.concurrent_reads_verified > 0);

    // Strict NoLeftovers catches the leaked temp file on failed commit().
    let leftover_err = run_suite(&AtomicWriteFileRawWriter, &SuiteConfig::umask_preserving())
        .expect_err("strict NoLeftovers must catch atomic-write-file commit() leftover");
    assert_eq!(leftover_err.scenario, "error_and_abort");

    #[cfg(unix)]
    {
        assert_eq!(
            report.observed_created_mode,
            report.observed_umask_default_mode
        );
        assert_eq!(report.observed_replaced_mode, Some(0o640));

        // When process umask exposes group/other bits (e.g. 0o022 -> 0o644), raw
        // atomic-write-file fails OwnerOnly creation policy without adapter logic.
        if report
            .observed_umask_default_mode
            .is_some_and(|m| m & 0o077 != 0)
        {
            let err = run_suite(
                &AtomicWriteFileRawWriter,
                &SuiteConfig {
                    creation_mode: CreationModePolicy::OwnerOnly,
                    replacement_mode: ReplacementModePolicy::PreserveExisting,
                    temp_files_on_error: TempFilePolicy::RecordOnly,
                    ..SuiteConfig::default()
                },
            )
            .expect_err("raw atomic-write-file should fail OwnerOnly under permissive umask");
            assert_eq!(err.scenario, "permissions");
        }
    }
}

/// Pilot comparison: adapted `atomic-write-file` restricting new files to `0o600`
/// and guarding against directory target commits.
#[test]
fn pilot_atomic_write_file_adapted_passes_owner_only_preserving() {
    let report = assert_conformance(
        &AtomicWriteFileAdaptedWriter,
        &SuiteConfig::owner_only_preserving(),
    );
    assert!(report.bare_and_dot_equivalent);
    assert!(report.stream_error_tested);
    assert!(report.invalid_target_leftover_files.is_empty());
    assert!(report.stream_error_leftover_files.is_empty());
    assert!(report.abort_leftover_files.is_empty());
    assert!(report.concurrent_writes_completed >= 120);
    assert!(report.concurrent_reads_verified > 0);

    #[cfg(unix)]
    {
        assert_eq!(report.observed_created_mode, Some(0o600));
        assert_eq!(report.observed_replaced_mode, Some(0o640));
    }
}
