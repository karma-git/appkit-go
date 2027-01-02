//! Reusable conformance test suite for local atomic file replacement.
//!
//! This crate has zero non-`std` runtime dependencies and is intended to be added
//! under `[dev-dependencies]` in Rust products (such as Lalia, Stream Desk, and Lumo)
//! so each product can verify its file-write adapter against the shared AppKit Rust
//! scenarios without adopting a mandatory runtime library first.
//!
//! Covered scenarios (see `docs/adr/11-rust.md`):
//! 1. **Path variants:** bare filename (`name`), `./name`, and `dir/name`, verifying
//!    that `name` and `./name` behave identically (catching the `Path::parent() == Some("")` bug).
//! 2. **Write error / abort before replacement:** existing file remains completely readable
//!    and leftover temporary files are explicitly accounted for.
//! 3. **Concurrent writers replacing an existing file:** concurrent readers always observe
//!    one complete, valid version without torn reads or missing-file windows.
//! 4. **Creation and replacement permissions:** verifies new file mode and preservation or
//!    restriction policy on replacement without forcing a single default across products.

use std::collections::BTreeSet;
use std::env;
use std::fmt;
use std::fs;
use std::io::{self, Write};
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::sync::{Arc, Barrier, Mutex};
use std::thread;

static TEMP_COUNTER: AtomicU64 = AtomicU64::new(0);
static CWD_LOCK: Mutex<()> = Mutex::new(());

/// Abstraction over a product's or crate's local file replacement implementation.
pub trait AtomicFileWriter: Send + Sync {
    /// Atomically creates or replaces `path` with `bytes`.
    fn write_bytes(&self, path: &Path, bytes: &[u8]) -> io::Result<()>;

    /// Optional hook for streaming/staged writers.
    ///
    /// Implementations that stage writes through a temporary handle should open the
    /// staging file, invoke `write_fn` to populate it, and commit/persist only if
    /// `write_fn` returns `Ok(())`. If `write_fn` returns `Err` or unwinds, the
    /// existing target file must remain intact.
    ///
    /// Return `None` if the writer only exposes a slice-based `write_bytes` API.
    fn write_stream(
        &self,
        _path: &Path,
        _write_fn: &mut dyn FnMut(&mut dyn Write) -> io::Result<()>,
    ) -> Option<io::Result<()>> {
        None
    }
}

/// Adapts a plain byte-writing closure `Fn(&Path, &[u8]) -> io::Result<()>` to [`AtomicFileWriter`].
pub struct FnWriter<F>(pub F);

impl<F> FnWriter<F>
where
    F: Fn(&Path, &[u8]) -> io::Result<()> + Send + Sync,
{
    pub fn new(func: F) -> Self {
        Self(func)
    }
}

impl<F> AtomicFileWriter for FnWriter<F>
where
    F: Fn(&Path, &[u8]) -> io::Result<()> + Send + Sync,
{
    fn write_bytes(&self, path: &Path, bytes: &[u8]) -> io::Result<()> {
        (self.0)(path, bytes)
    }
}

/// Expected Unix permission behavior for newly created files.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CreationModePolicy {
    /// New files must not grant group or other permissions (`mode & 0o077 == 0`).
    OwnerOnly,
    /// New files must have an exact Unix permission mask (e.g. `0o600`).
    Exact(u32),
    /// New files must match the process default `File::create` umask mode.
    UmaskDefault,
    /// Observe and record the created file mode without asserting a fixed policy.
    ObserveOnly,
}

/// Expected Unix permission behavior when replacing an existing file.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ReplacementModePolicy {
    /// Replacing an existing file preserves its regular Unix permission bits (e.g. `0o640`).
    PreserveExisting,
    /// Replacing an existing file restricts permissions to owner-only (`mode & 0o077 == 0`).
    RestrictToOwnerOnly,
    /// Replacing an existing file applies an exact Unix permission mask.
    Exact(u32),
    /// Observe and record the replaced file mode without asserting a fixed policy.
    ObserveOnly,
}

/// Policy for temporary files left in the target directory after a failed or aborted write.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum TempFilePolicy {
    /// Fail the conformance check if any temporary file remains after an in-process error/abort.
    NoLeftovers,
    /// Record leftover file names in [`SuiteReport`] without failing the check.
    RecordOnly,
}

/// Configuration for running the conformance suite against a product's writer.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SuiteConfig {
    pub creation_mode: CreationModePolicy,
    pub replacement_mode: ReplacementModePolicy,
    pub temp_files_on_error: TempFilePolicy,
    pub concurrent_writers: usize,
    pub writes_per_writer: usize,
    pub payload_bytes: usize,
}

impl Default for SuiteConfig {
    fn default() -> Self {
        Self {
            creation_mode: CreationModePolicy::ObserveOnly,
            replacement_mode: ReplacementModePolicy::ObserveOnly,
            temp_files_on_error: TempFilePolicy::NoLeftovers,
            concurrent_writers: 4,
            writes_per_writer: 30,
            payload_bytes: 16 * 1024,
        }
    }
}

impl SuiteConfig {
    /// Policy matching owner-restricted creation (`0o600` / no group/other bits)
    /// while preserving existing regular Unix permission bits on replacement.
    pub fn owner_only_preserving() -> Self {
        Self {
            creation_mode: CreationModePolicy::OwnerOnly,
            replacement_mode: ReplacementModePolicy::PreserveExisting,
            ..Self::default()
        }
    }

    /// Policy requiring owner-only permissions on both creation and replacement.
    pub fn owner_only_always() -> Self {
        Self {
            creation_mode: CreationModePolicy::OwnerOnly,
            replacement_mode: ReplacementModePolicy::RestrictToOwnerOnly,
            ..Self::default()
        }
    }

    /// Policy matching umask-default creation while preserving existing permissions on replacement.
    pub fn umask_preserving() -> Self {
        Self {
            creation_mode: CreationModePolicy::UmaskDefault,
            replacement_mode: ReplacementModePolicy::PreserveExisting,
            ..Self::default()
        }
    }
}

/// Structured observations recorded during a conformance suite run.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SuiteReport {
    pub bare_and_dot_equivalent: bool,
    pub stream_error_tested: bool,
    pub invalid_target_leftover_files: Vec<String>,
    pub stream_error_leftover_files: Vec<String>,
    pub abort_leftover_files: Vec<String>,
    pub concurrent_writes_completed: usize,
    pub concurrent_reads_verified: usize,
    pub observed_umask_default_mode: Option<u32>,
    pub observed_created_mode: Option<u32>,
    pub existing_mode_before_replace: Option<u32>,
    pub observed_replaced_mode: Option<u32>,
}

/// Detailed failure from one or more conformance scenarios.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ConformanceError {
    pub scenario: &'static str,
    pub message: String,
}

impl ConformanceError {
    fn new(scenario: &'static str, message: impl Into<String>) -> Self {
        Self {
            scenario,
            message: message.into(),
        }
    }
}

impl fmt::Display for ConformanceError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "[{}] {}", self.scenario, self.message)
    }
}

impl std::error::Error for ConformanceError {}

/// Runs all four ADR conformance scenarios and returns a structured [`SuiteReport`].
pub fn run_suite<W: AtomicFileWriter + ?Sized>(
    writer: &W,
    config: &SuiteConfig,
) -> Result<SuiteReport, ConformanceError> {
    let bare_and_dot_equivalent = check_path_variants(writer)?;
    let error_obs = check_error_and_abort(writer, config)?;
    let (concurrent_writes_completed, concurrent_reads_verified) =
        check_concurrent_replacement(writer, config)?;
    let perms = check_permissions(writer, config)?;

    Ok(SuiteReport {
        bare_and_dot_equivalent,
        stream_error_tested: error_obs.stream_error_tested,
        invalid_target_leftover_files: error_obs.invalid_target_leftovers,
        stream_error_leftover_files: error_obs.stream_error_leftovers,
        abort_leftover_files: error_obs.abort_leftovers,
        concurrent_writes_completed,
        concurrent_reads_verified,
        observed_umask_default_mode: perms.umask_default_mode,
        observed_created_mode: perms.created_mode,
        existing_mode_before_replace: perms.existing_mode_before_replace,
        observed_replaced_mode: perms.replaced_mode,
    })
}

/// Convenience assertion helper for product test suites.
pub fn assert_conformance<W: AtomicFileWriter + ?Sized>(
    writer: &W,
    config: &SuiteConfig,
) -> SuiteReport {
    match run_suite(writer, config) {
        Ok(report) => report,
        Err(err) => panic!("appkit-fs-conformance failed: {err}"),
    }
}

/// Scenario A: bare filename (`name`), `./name`, and `dir/name`.
///
/// Verifies that writing and replacing by bare filename and `./name` yield identical
/// results (catching the `Path::parent() == Some("")` bug) and that `dir/name` writes
/// into the specified subdirectory with no leftover temporary files.
pub fn check_path_variants<W: AtomicFileWriter + ?Sized>(
    writer: &W,
) -> Result<bool, ConformanceError> {
    const SCENARIO: &str = "path_variants";
    let temp = TempDir::new("path-variants")
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create temp dir: {e}")))?;
    let sub = temp.path().join("nested");
    fs::create_dir(&sub)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create subdir: {e}")))?;

    let _guard = CwdGuard::enter(temp.path())
        .map_err(|e| ConformanceError::new(SCENARIO, format!("enter temp cwd: {e}")))?;

    let v1 = b"version-one-payload\n";
    let v2 = b"version-two-replacement-payload\n";

    // Bare filename: create then replace.
    writer
        .write_bytes(Path::new("bare.dat"), v1)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("bare create failed: {e}")))?;
    assert_file_bytes(SCENARIO, temp.path().join("bare.dat"), v1)?;
    writer
        .write_bytes(Path::new("bare.dat"), v2)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("bare replace failed: {e}")))?;
    assert_file_bytes(SCENARIO, temp.path().join("bare.dat"), v2)?;

    // Explicit ./name: create then replace.
    writer
        .write_bytes(Path::new("./dot.dat"), v1)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("./ create failed: {e}")))?;
    assert_file_bytes(SCENARIO, temp.path().join("dot.dat"), v1)?;
    writer
        .write_bytes(Path::new("./dot.dat"), v2)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("./ replace failed: {e}")))?;
    assert_file_bytes(SCENARIO, temp.path().join("dot.dat"), v2)?;

    // Verify bare and ./ results are equivalent (content + Unix mode if applicable).
    let bare_bytes = fs::read(temp.path().join("bare.dat"))
        .map_err(|e| ConformanceError::new(SCENARIO, format!("read bare.dat: {e}")))?;
    let dot_bytes = fs::read(temp.path().join("dot.dat"))
        .map_err(|e| ConformanceError::new(SCENARIO, format!("read dot.dat: {e}")))?;
    if bare_bytes != dot_bytes {
        return Err(ConformanceError::new(
            SCENARIO,
            "bare filename and ./filename produced different file contents",
        ));
    }

    #[cfg(unix)]
    {
        let bare_mode = file_mode(&temp.path().join("bare.dat"))
            .map_err(|e| ConformanceError::new(SCENARIO, format!("stat bare.dat: {e}")))?;
        let dot_mode = file_mode(&temp.path().join("dot.dat"))
            .map_err(|e| ConformanceError::new(SCENARIO, format!("stat dot.dat: {e}")))?;
        if bare_mode != dot_mode {
            return Err(ConformanceError::new(
                SCENARIO,
                format!(
                    "bare filename mode {bare_mode:#o} differs from ./filename mode {dot_mode:#o}"
                ),
            ));
        }
    }

    // Subdirectory path: dir/name create then replace.
    writer
        .write_bytes(Path::new("nested/item.dat"), v1)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("dir/name create failed: {e}")))?;
    assert_file_bytes(SCENARIO, sub.join("item.dat"), v1)?;
    writer
        .write_bytes(Path::new("nested/item.dat"), v2)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("dir/name replace failed: {e}")))?;
    assert_file_bytes(SCENARIO, sub.join("item.dat"), v2)?;

    // Check no leftover temporary files remain in root or nested directory.
    let root_extras = extra_entries(temp.path(), &["bare.dat", "dot.dat", "nested"])
        .map_err(|e| ConformanceError::new(SCENARIO, format!("list root dir: {e}")))?;
    if !root_extras.is_empty() {
        return Err(ConformanceError::new(
            SCENARIO,
            format!("leftover files in root directory: {root_extras:?}"),
        ));
    }
    let sub_extras = extra_entries(&sub, &["item.dat"])
        .map_err(|e| ConformanceError::new(SCENARIO, format!("list subdir: {e}")))?;
    if !sub_extras.is_empty() {
        return Err(ConformanceError::new(
            SCENARIO,
            format!("leftover files in subdir: {sub_extras:?}"),
        ));
    }

    Ok(true)
}

/// Observations recorded by [`check_error_and_abort`].
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ErrorAbortObservations {
    pub stream_error_tested: bool,
    pub invalid_target_leftovers: Vec<String>,
    pub stream_error_leftovers: Vec<String>,
    pub abort_leftovers: Vec<String>,
}

/// Scenario B: write error or abort before replacement.
///
/// Verifies that an existing file remains completely intact when a write fails or aborts
/// before replacement, and accounts for any leftover temporary files per failure mode.
pub fn check_error_and_abort<W: AtomicFileWriter + ?Sized>(
    writer: &W,
    config: &SuiteConfig,
) -> Result<ErrorAbortObservations, ConformanceError> {
    const SCENARIO: &str = "error_and_abort";
    let temp = TempDir::new("error-abort")
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create temp dir: {e}")))?;

    let original = br#"{"status":"original","complete":true}"#;

    // 1. Failing write into a missing directory or onto an existing directory (commit failure).
    let invalid_dir = temp.path().join("invalid-target");
    fs::create_dir(&invalid_dir)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create invalid-target dir: {e}")))?;
    let invalid_existing = invalid_dir.join("state.json");
    writer
        .write_bytes(&invalid_existing, original)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("seed invalid-target: {e}")))?;

    let missing_target = invalid_dir.join("does-not-exist").join("out.json");
    if writer.write_bytes(&missing_target, b"bad").is_ok() {
        return Err(ConformanceError::new(
            SCENARIO,
            "write to non-existent parent directory unexpectedly succeeded",
        ));
    }

    let dir_target = invalid_dir.join("occupied-dir");
    fs::create_dir(&dir_target)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create dir target: {e}")))?;
    if writer.write_bytes(&dir_target, b"bad").is_ok() {
        return Err(ConformanceError::new(
            SCENARIO,
            "write targeting an existing directory unexpectedly succeeded",
        ));
    }
    assert_file_bytes(SCENARIO, &invalid_existing, original)?;

    let invalid_target_leftovers = extra_entries(&invalid_dir, &["state.json", "occupied-dir"])
        .map_err(|e| ConformanceError::new(SCENARIO, format!("list invalid-target dir: {e}")))?;

    // 2. Mid-write I/O error before commit (for streaming/staged writers).
    let stream_dir = temp.path().join("stream-error");
    fs::create_dir(&stream_dir)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create stream-error dir: {e}")))?;
    let stream_target = stream_dir.join("state.json");
    writer
        .write_bytes(&stream_target, original)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("seed stream target: {e}")))?;

    let mut stream_error_tested = false;
    let mut stream_error_leftovers = Vec::new();
    let mut abort_leftovers = Vec::new();

    let mut fail_cb = |w: &mut dyn Write| -> io::Result<()> {
        w.write_all(b"CORRUPT_PARTIAL_WRITE")?;
        w.flush()?;
        Err(io::Error::new(
            io::ErrorKind::BrokenPipe,
            "simulated mid-write failure",
        ))
    };

    if let Some(stream_res) = writer.write_stream(&stream_target, &mut fail_cb) {
        stream_error_tested = true;
        if stream_res.is_ok() {
            return Err(ConformanceError::new(
                SCENARIO,
                "mid-write error callback unexpectedly committed file",
            ));
        }
        assert_file_bytes(SCENARIO, &stream_target, original)?;
        stream_error_leftovers = extra_entries(&stream_dir, &["state.json"]).map_err(|e| {
            ConformanceError::new(SCENARIO, format!("list dir after stream err: {e}"))
        })?;

        // 3. Unwind/abort before commit in an isolated directory.
        let abort_dir = temp.path().join("abort-unwind");
        fs::create_dir(&abort_dir)
            .map_err(|e| ConformanceError::new(SCENARIO, format!("create abort dir: {e}")))?;
        let abort_target = abort_dir.join("state.json");
        writer
            .write_bytes(&abort_target, original)
            .map_err(|e| ConformanceError::new(SCENARIO, format!("seed abort target: {e}")))?;

        let unwind_result = catch_unwind(AssertUnwindSafe(|| {
            let mut panic_cb = |w: &mut dyn Write| -> io::Result<()> {
                w.write_all(b"PARTIAL_BEFORE_UNWIND")?;
                w.flush()?;
                panic!("simulated abort before commit");
            };
            let _ = writer.write_stream(&abort_target, &mut panic_cb);
        }));
        if unwind_result.is_ok() {
            return Err(ConformanceError::new(
                SCENARIO,
                "simulated panic abort did not trigger unwind",
            ));
        }
        assert_file_bytes(SCENARIO, &abort_target, original)?;
        abort_leftovers = extra_entries(&abort_dir, &["state.json"])
            .map_err(|e| ConformanceError::new(SCENARIO, format!("list dir after abort: {e}")))?;
    }

    if config.temp_files_on_error == TempFilePolicy::NoLeftovers {
        if !invalid_target_leftovers.is_empty() {
            return Err(ConformanceError::new(
                SCENARIO,
                format!(
                    "leftover temp files after invalid-target write error: {invalid_target_leftovers:?}"
                ),
            ));
        }
        if !stream_error_leftovers.is_empty() {
            return Err(ConformanceError::new(
                SCENARIO,
                format!("leftover temp files after mid-write error: {stream_error_leftovers:?}"),
            ));
        }
        if !abort_leftovers.is_empty() {
            return Err(ConformanceError::new(
                SCENARIO,
                format!("leftover temp files after write abort: {abort_leftovers:?}"),
            ));
        }
    }

    Ok(ErrorAbortObservations {
        stream_error_tested,
        invalid_target_leftovers,
        stream_error_leftovers,
        abort_leftovers,
    })
}

/// Scenario C: concurrent writers replacing an existing file.
///
/// Multiple writer threads continuously replace the same file with distinct multi-kilobyte
/// self-validating payloads while concurrent readers continuously read the file. Every
/// read must succeed and return exactly one complete, valid version.
pub fn check_concurrent_replacement<W: AtomicFileWriter + ?Sized>(
    writer: &W,
    config: &SuiteConfig,
) -> Result<(usize, usize), ConformanceError> {
    const SCENARIO: &str = "concurrent_replacement";
    let temp = TempDir::new("concurrent")
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create temp dir: {e}")))?;
    let target = temp.path().join("shared.dat");

    let initial = make_versioned_payload("seed", 0, config.payload_bytes);
    writer
        .write_bytes(&target, &initial)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("seed concurrent target: {e}")))?;

    let num_writers = config.concurrent_writers.max(2);
    let iterations = config.writes_per_writer.max(5);
    let num_readers = 2usize;

    let done = Arc::new(AtomicBool::new(false));
    let reads_verified = Arc::new(AtomicUsize::new(0));
    let writes_completed = Arc::new(AtomicUsize::new(0));
    let barrier = Arc::new(Barrier::new(num_writers + num_readers));
    let first_error: Arc<Mutex<Option<ConformanceError>>> = Arc::new(Mutex::new(None));

    let record_error = |slot: &Mutex<Option<ConformanceError>>, err: ConformanceError| {
        let mut guard = slot.lock().unwrap_or_else(|p| p.into_inner());
        if guard.is_none() {
            *guard = Some(err);
        }
    };

    thread::scope(|scope| {
        // Spawn readers.
        for reader_id in 0..num_readers {
            let target = &target;
            let done = Arc::clone(&done);
            let reads_verified = Arc::clone(&reads_verified);
            let barrier = Arc::clone(&barrier);
            let first_error = Arc::clone(&first_error);
            let payload_bytes = config.payload_bytes;
            scope.spawn(move || {
                barrier.wait();
                while !done.load(Ordering::Acquire) {
                    match fs::read(target) {
                        Ok(bytes) => {
                            if let Err(reason) = validate_versioned_payload(&bytes, payload_bytes) {
                                record_error(
                                    &first_error,
                                    ConformanceError::new(
                                        SCENARIO,
                                        format!("reader {reader_id} observed invalid/torn version: {reason}"),
                                    ),
                                );
                                return;
                            }
                            reads_verified.fetch_add(1, Ordering::Relaxed);
                        }
                        Err(err) => {
                            record_error(
                                &first_error,
                                ConformanceError::new(
                                    SCENARIO,
                                    format!("reader {reader_id} failed to read target during replacement: {err}"),
                                ),
                            );
                            return;
                        }
                    }
                }
            });
        }

        // Spawn writers.
        let mut writer_handles = Vec::with_capacity(num_writers);
        for writer_id in 0..num_writers {
            let target = &target;
            let writes_completed = Arc::clone(&writes_completed);
            let barrier = Arc::clone(&barrier);
            let first_error = Arc::clone(&first_error);
            let payload_bytes = config.payload_bytes;
            writer_handles.push(scope.spawn(move || {
                let tag = format!("w{writer_id:02}");
                barrier.wait();
                for iter in 1..=iterations {
                    if first_error
                        .lock()
                        .unwrap_or_else(|p| p.into_inner())
                        .is_some()
                    {
                        return;
                    }
                    let payload = make_versioned_payload(&tag, iter, payload_bytes);
                    if let Err(err) = writer.write_bytes(target, &payload) {
                        record_error(
                            &first_error,
                            ConformanceError::new(
                                SCENARIO,
                                format!("writer {writer_id} iter {iter} failed: {err}"),
                            ),
                        );
                        return;
                    }
                    writes_completed.fetch_add(1, Ordering::Relaxed);
                }
            }));
        }

        for handle in writer_handles {
            let _ = handle.join();
        }
        done.store(true, Ordering::Release);
    });

    if let Some(err) = first_error.lock().unwrap_or_else(|p| p.into_inner()).take() {
        return Err(err);
    }

    // Verify final persisted version and zero leftover temporary files.
    let final_bytes = fs::read(&target)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("read final file: {e}")))?;
    validate_versioned_payload(&final_bytes, config.payload_bytes).map_err(|reason| {
        ConformanceError::new(SCENARIO, format!("final file invalid: {reason}"))
    })?;

    let extras = extra_entries(temp.path(), &["shared.dat"]).map_err(|e| {
        ConformanceError::new(SCENARIO, format!("list dir after concurrent run: {e}"))
    })?;
    if !extras.is_empty() {
        return Err(ConformanceError::new(
            SCENARIO,
            format!("leftover temp files after concurrent replacement: {extras:?}"),
        ));
    }

    Ok((
        writes_completed.load(Ordering::Relaxed),
        reads_verified.load(Ordering::Relaxed),
    ))
}

struct PermissionObservations {
    umask_default_mode: Option<u32>,
    created_mode: Option<u32>,
    existing_mode_before_replace: Option<u32>,
    replaced_mode: Option<u32>,
}

/// Scenario D: file creation and replacement permissions.
///
/// Checks newly created file mode and replacement behavior (preserving existing mode
/// vs restricting to owner-only) according to `config`.
#[cfg(unix)]
fn check_permissions<W: AtomicFileWriter + ?Sized>(
    writer: &W,
    config: &SuiteConfig,
) -> Result<PermissionObservations, ConformanceError> {
    use std::os::unix::fs::PermissionsExt;

    const SCENARIO: &str = "permissions";
    let temp = TempDir::new("permissions")
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create temp dir: {e}")))?;

    // Measure baseline umask mode using std::fs::File::create.
    let baseline_path = temp.path().join("umask-baseline.dat");
    fs::File::create(&baseline_path)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create baseline: {e}")))?;
    let umask_default = file_mode(&baseline_path)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("stat baseline: {e}")))?;

    // 1. Check newly created file permissions.
    let created_path = temp.path().join("created.dat");
    writer
        .write_bytes(&created_path, b"new-file")
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create new file: {e}")))?;
    let created_mode = file_mode(&created_path)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("stat created file: {e}")))?;

    match config.creation_mode {
        CreationModePolicy::OwnerOnly => {
            if created_mode & 0o077 != 0 {
                return Err(ConformanceError::new(
                    SCENARIO,
                    format!(
                        "created file mode {created_mode:#o} exposes group/other bits (expected owner-only)"
                    ),
                ));
            }
        }
        CreationModePolicy::Exact(expected) => {
            if created_mode != expected {
                return Err(ConformanceError::new(
                    SCENARIO,
                    format!("created file mode {created_mode:#o}, expected {expected:#o}"),
                ));
            }
        }
        CreationModePolicy::UmaskDefault => {
            if created_mode != umask_default {
                return Err(ConformanceError::new(
                    SCENARIO,
                    format!(
                        "created file mode {created_mode:#o}, expected process umask default {umask_default:#o}"
                    ),
                ));
            }
        }
        CreationModePolicy::ObserveOnly => {}
    }

    // 2. Check replacement permissions on an existing file with mode 0o640
    //    (distinct from both 0o600 and typical 0o644 umask default).
    let replace_path = temp.path().join("existing-0640.dat");
    fs::write(&replace_path, b"before-replace")
        .map_err(|e| ConformanceError::new(SCENARIO, format!("seed existing file: {e}")))?;
    let existing_mode = 0o640;
    fs::set_permissions(&replace_path, fs::Permissions::from_mode(existing_mode))
        .map_err(|e| ConformanceError::new(SCENARIO, format!("chmod existing file: {e}")))?;

    writer
        .write_bytes(&replace_path, b"after-replace")
        .map_err(|e| ConformanceError::new(SCENARIO, format!("replace existing file: {e}")))?;
    let replaced_mode = file_mode(&replace_path)
        .map_err(|e| ConformanceError::new(SCENARIO, format!("stat replaced file: {e}")))?;

    match config.replacement_mode {
        ReplacementModePolicy::PreserveExisting => {
            if replaced_mode != existing_mode {
                return Err(ConformanceError::new(
                    SCENARIO,
                    format!(
                        "replaced file mode changed from {existing_mode:#o} to {replaced_mode:#o}"
                    ),
                ));
            }
            // Also ensure replacing an owner-only 0o600 file does not widen permissions.
            let private_path = temp.path().join("existing-0600.dat");
            fs::write(&private_path, b"secret-v1")
                .map_err(|e| ConformanceError::new(SCENARIO, format!("seed private file: {e}")))?;
            fs::set_permissions(&private_path, fs::Permissions::from_mode(0o600))
                .map_err(|e| ConformanceError::new(SCENARIO, format!("chmod private file: {e}")))?;
            writer
                .write_bytes(&private_path, b"secret-v2")
                .map_err(|e| {
                    ConformanceError::new(SCENARIO, format!("replace private file: {e}"))
                })?;
            let private_after = file_mode(&private_path)
                .map_err(|e| ConformanceError::new(SCENARIO, format!("stat private file: {e}")))?;
            if private_after != 0o600 {
                return Err(ConformanceError::new(
                    SCENARIO,
                    format!(
                        "replacing 0o600 file widened or changed permissions to {private_after:#o}"
                    ),
                ));
            }
        }
        ReplacementModePolicy::RestrictToOwnerOnly => {
            if replaced_mode & 0o077 != 0 {
                return Err(ConformanceError::new(
                    SCENARIO,
                    format!(
                        "replaced file mode {replaced_mode:#o} exposes group/other bits (expected owner-only)"
                    ),
                ));
            }
        }
        ReplacementModePolicy::Exact(expected) => {
            if replaced_mode != expected {
                return Err(ConformanceError::new(
                    SCENARIO,
                    format!("replaced file mode {replaced_mode:#o}, expected {expected:#o}"),
                ));
            }
        }
        ReplacementModePolicy::ObserveOnly => {}
    }

    Ok(PermissionObservations {
        umask_default_mode: Some(umask_default),
        created_mode: Some(created_mode),
        existing_mode_before_replace: Some(existing_mode),
        replaced_mode: Some(replaced_mode),
    })
}

#[cfg(not(unix))]
fn check_permissions<W: AtomicFileWriter + ?Sized>(
    writer: &W,
    _config: &SuiteConfig,
) -> Result<PermissionObservations, ConformanceError> {
    const SCENARIO: &str = "permissions";
    let temp = TempDir::new("permissions")
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create temp dir: {e}")))?;
    let path = temp.path().join("created.dat");
    writer
        .write_bytes(&path, b"new-file")
        .map_err(|e| ConformanceError::new(SCENARIO, format!("create new file: {e}")))?;
    writer
        .write_bytes(&path, b"after-replace")
        .map_err(|e| ConformanceError::new(SCENARIO, format!("replace file: {e}")))?;
    Ok(PermissionObservations {
        umask_default_mode: None,
        created_mode: None,
        existing_mode_before_replace: None,
        replaced_mode: None,
    })
}

#[cfg(unix)]
fn file_mode(path: &Path) -> io::Result<u32> {
    use std::os::unix::fs::PermissionsExt;
    Ok(fs::metadata(path)?.permissions().mode() & 0o777)
}

fn assert_file_bytes(
    scenario: &'static str,
    path: impl AsRef<Path>,
    expected: &[u8],
) -> Result<(), ConformanceError> {
    let path = path.as_ref();
    let actual = fs::read(path)
        .map_err(|e| ConformanceError::new(scenario, format!("read {}: {e}", path.display())))?;
    if actual != expected {
        return Err(ConformanceError::new(
            scenario,
            format!(
                "content mismatch for {}: got {} bytes, expected {} bytes",
                path.display(),
                actual.len(),
                expected.len()
            ),
        ));
    }
    Ok(())
}

fn extra_entries(dir: &Path, expected: &[&str]) -> io::Result<Vec<String>> {
    let allowed: BTreeSet<&str> = expected.iter().copied().collect();
    let mut extras = Vec::new();
    for entry in fs::read_dir(dir)? {
        let entry = entry?;
        let name = entry.file_name().to_string_lossy().into_owned();
        if !allowed.contains(name.as_str()) {
            extras.push(name);
        }
    }
    extras.sort();
    Ok(extras)
}

/// Builds a self-validating payload of at least `min_bytes` bytes where the header,
/// repeated body lines, and footer all carry the same version tag.
fn make_versioned_payload(tag: &str, seq: usize, min_bytes: usize) -> Vec<u8> {
    let id = format!("{tag}-{seq:06}");
    let header = format!("BEGIN:{id}\n");
    let line = format!("DATA:{id}:0123456789abcdef0123456789abcdef\n");
    let footer = format!("END:{id}\n");

    let body_target = min_bytes.saturating_sub(header.len() + footer.len());
    let repeat = body_target.div_ceil(line.len()).max(1);

    let mut buf = Vec::with_capacity(header.len() + repeat * line.len() + footer.len());
    buf.extend_from_slice(header.as_bytes());
    for _ in 0..repeat {
        buf.extend_from_slice(line.as_bytes());
    }
    buf.extend_from_slice(footer.as_bytes());
    buf
}

fn validate_versioned_payload(bytes: &[u8], min_bytes: usize) -> Result<(), String> {
    if bytes.len() < min_bytes {
        return Err(format!(
            "truncated payload: {} bytes < expected minimum {min_bytes}",
            bytes.len()
        ));
    }
    let text = std::str::from_utf8(bytes).map_err(|e| format!("non-utf8 payload: {e}"))?;
    let mut lines = text.lines();
    let first = lines.next().ok_or_else(|| "empty file".to_string())?;
    let id = first
        .strip_prefix("BEGIN:")
        .ok_or_else(|| format!("invalid header: {first:?}"))?;
    let expected_data = format!("DATA:{id}:0123456789abcdef0123456789abcdef");
    let expected_end = format!("END:{id}");

    let mut saw_end = false;
    let mut data_lines = 0usize;
    for line in lines {
        if saw_end {
            return Err(format!("trailing line after footer: {line:?}"));
        }
        if line == expected_end {
            saw_end = true;
        } else if line == expected_data {
            data_lines += 1;
        } else {
            return Err(format!("mismatched/torn line for {id}: {line:?}"));
        }
    }
    if !saw_end || data_lines == 0 {
        return Err(format!("missing footer or data lines for {id}"));
    }
    Ok(())
}

struct TempDir {
    path: PathBuf,
}

impl TempDir {
    fn new(prefix: &str) -> io::Result<Self> {
        let base = env::temp_dir();
        let pid = std::process::id();
        for _ in 0..64 {
            let n = TEMP_COUNTER.fetch_add(1, Ordering::Relaxed);
            let candidate = base.join(format!("appkit-fs-conf-{prefix}-{pid}-{n}"));
            match fs::create_dir(&candidate) {
                Ok(()) => return Ok(Self { path: candidate }),
                Err(err) if err.kind() == io::ErrorKind::AlreadyExists => continue,
                Err(err) => return Err(err),
            }
        }
        Err(io::Error::new(
            io::ErrorKind::AlreadyExists,
            "failed to allocate unique temporary directory",
        ))
    }

    fn path(&self) -> &Path {
        &self.path
    }
}

impl Drop for TempDir {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.path);
    }
}

struct CwdGuard<'a> {
    _lock: std::sync::MutexGuard<'a, ()>,
    previous: PathBuf,
}

impl<'a> CwdGuard<'a> {
    fn enter(dir: &Path) -> io::Result<Self> {
        let lock = CWD_LOCK.lock().unwrap_or_else(|p| p.into_inner());
        let previous = env::current_dir()?;
        env::set_current_dir(dir)?;
        Ok(Self {
            _lock: lock,
            previous,
        })
    }
}

impl Drop for CwdGuard<'_> {
    fn drop(&mut self) {
        let _ = env::set_current_dir(&self.previous);
    }
}
