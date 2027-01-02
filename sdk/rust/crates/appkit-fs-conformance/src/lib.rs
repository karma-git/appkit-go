//! Unix file replacement checks. Call [check] once from a synchronous Rust
//! test, and [staged] immediately after writing to the product's staging file.
//! Each child re-runs just that test in a disposable working directory.
#![cfg(unix)]

use std::{
    env, fs, io,
    os::unix::fs::{DirBuilderExt, PermissionsExt},
    path::{Path, PathBuf},
    process::{self, Child, Command, Stdio},
    thread,
    time::{Duration, Instant},
};

const ROLE: &str = "APPKIT_FS_CHILD";
const OK: i32 = 70; // A libtest invocation matching zero tests would exit 0.
const INTERRUPTED: i32 = 71;
const ORIGINAL: &[u8] = b"previous version";
const ROUNDS: u8 = 32;
const TIMEOUT: Duration = Duration::from_secs(20);
type Replace = fn(&Path, &[u8]) -> io::Result<()>;

/// Only the expected modes vary. The scenarios and assertions are shared.
#[derive(Clone, Copy, Debug)]
pub enum Policy {
    /// Owner-only creation, preserve ordinary access bits on replacement.
    Preserve,
    /// Owner-only creation and replacement.
    Private,
    /// Normal creation under the process umask and full mode preservation.
    System,
}

#[derive(Debug)]
pub struct Report {
    /// Created, replaced 0640 and replaced 01740, respectively.
    pub modes: [u32; 3],
    pub error_leftovers: usize,
    pub exit_leftovers: usize,
    pub directory_leftovers: usize,
    pub reads: usize,
}

/// Test-only injection point inside the writer, before publication. Propagate
/// the error to the caller. Exit deliberately skips Rust destructors.
pub fn staged() -> io::Result<()> {
    match env::var(ROLE).as_deref() {
        Ok("error") => {
            return Err(io::Error::new(
                io::ErrorKind::WriteZero,
                "injected write failure",
            ));
        }
        Ok("exit") => process::exit(INTERRUPTED),
        Ok(writer @ ("a" | "b")) => {
            let ready = Path::new("..").join(writer);
            fs::write(&ready, [])?;
            let start = Instant::now();
            while ready.try_exists()? {
                assert!(start.elapsed() < TIMEOUT, "writer timed out");
                thread::sleep(Duration::from_millis(1));
            }
        }
        _ => {}
    }
    Ok(())
}

fn version(writer: u8, round: u8) -> Vec<u8> {
    [writer, b'A' + round].repeat(32768)
}

fn mode(path: &Path) -> u32 {
    path.metadata().unwrap().permissions().mode() & 0o7777
}

fn child(role: &str, replace: Replace) -> io::Result<()> {
    let name = Path::new("name");
    match role {
        "paths" => {
            fs::create_dir("dir")?;
            for literal in ["name", "./name", "dir/name"] {
                let path = Path::new(literal);
                replace(path, b"created")?;
                assert_eq!(fs::read(path)?, b"created");
                let mut modes = vec![mode(path)];
                for bits in [0o640, 0o1740] {
                    fs::set_permissions(path, fs::Permissions::from_mode(bits))?;
                    assert_eq!(mode(path), bits);
                    let value = format!("replaced {bits}");
                    replace(path, value.as_bytes())?;
                    assert_eq!(fs::read(path)?, value.as_bytes());
                    modes.push(mode(path));
                }
                // Compare all three spellings and check for stray writes.
                let observed = format!("{} {} {}", modes[0], modes[1], modes[2]);
                if literal == "name" {
                    fs::write("../modes", &observed)?;
                }
                assert_eq!(fs::read_to_string("../modes")?, observed);
                fs::remove_file(path)?;
            }
            fs::remove_dir("dir")?;
        }
        "directory" => {
            fs::create_dir(name)?;
            fs::write(name.join("original"), ORIGINAL)?;
            replace(name, b"new").unwrap_err();
            assert_eq!(fs::read(name.join("original"))?, ORIGINAL);
            fs::remove_file(name.join("original"))?;
            fs::remove_dir(name)?;
        }
        "error" | "exit" => {
            let e = replace(name, b"partial").unwrap_err();
            assert_eq!(e.kind(), io::ErrorKind::WriteZero);
            assert_eq!(e.to_string(), "injected write failure");
        }
        "a" | "b" => {
            for round in 0..ROUNDS {
                replace(name, &version(role.as_bytes()[0], round))?;
            }
        }
        _ => panic!("unknown role"),
    }
    Ok(())
}

struct Worker(Child);

impl Worker {
    fn start(dir: &Path, role: &str) -> Self {
        let test = thread::current();
        Self(
            Command::new(env::current_exe().unwrap())
                .args([
                    "--exact",
                    test.name().expect("call from a named test"),
                    "--nocapture",
                ])
                .env_clear()
                .env(ROLE, role)
                .env("APPKIT_FS_DIR", dir.canonicalize().unwrap())
                .current_dir(dir)
                .stdout(Stdio::null())
                .spawn()
                .unwrap(),
        )
    }

    fn finished(&mut self, expected: i32, start: Instant) -> bool {
        assert!(start.elapsed() < TIMEOUT, "child timed out");
        if let Some(status) = self.0.try_wait().unwrap() {
            assert_eq!(status.code(), Some(expected), "unexpected child exit");
            return true;
        }
        false
    }
}

impl Drop for Worker {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}

struct Scratch(PathBuf);

impl Drop for Scratch {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

fn count(dir: &Path) -> usize {
    fs::read_dir(dir)
        .unwrap()
        .collect::<io::Result<Vec<_>>>()
        .unwrap()
        .len()
}

fn run(root: &Path, role: &str) -> usize {
    let dir = root.join(role);
    fs::create_dir(&dir).unwrap();
    let target = dir.join("name");
    let interrupt = matches!(role, "error" | "exit");
    if interrupt {
        fs::write(&target, ORIGINAL).unwrap();
    }
    let mut worker = Worker::start(&dir, role);
    let start = Instant::now();
    let code = if role == "exit" { INTERRUPTED } else { OK };
    while !worker.finished(code, start) {
        thread::sleep(Duration::from_millis(1));
    }
    if interrupt {
        assert_eq!(
            fs::read(&target).unwrap(),
            ORIGINAL,
            "original lost on {role}"
        );
        fs::remove_file(target).unwrap();
    }
    count(&dir)
}

// Both writers must have staged the next version before either can publish.
// Force the reader to see each writer in turn, then release them together.
fn race(root: &Path) -> usize {
    let dir = root.join("race");
    fs::create_dir(&dir).unwrap();
    let target = dir.join("name");
    fs::write(&target, ORIGINAL).unwrap();
    let mut a = Worker::start(&dir, "a");
    let mut b = Worker::start(&dir, "b");
    let start = Instant::now();
    let mut reads = 0;
    let mut previous = ORIGINAL.to_vec();
    let mut read = || {
        reads += 1;
        fs::read(&target).expect("missing during replacement")
    };
    let ready = [root.join("a"), root.join("b")];
    for round in 0..ROUNDS {
        let versions = [version(b'a', round), version(b'b', round)];
        for marker in &ready {
            while !marker.try_exists().unwrap() {
                assert!(
                    !a.finished(OK, start) && !b.finished(OK, start),
                    "missing staging hook"
                );
                assert!(read() == previous, "partial staged version visible");
                thread::sleep(Duration::from_micros(50));
            }
        }
        assert!(read() == previous, "published before release");
        fs::remove_file(&ready[0]).unwrap();
        if round == 0 {
            while !ready[0].try_exists().unwrap() {
                assert!(!a.finished(OK, start));
                let bytes = read();
                assert!(
                    bytes == previous || bytes == versions[0],
                    "unknown first version"
                );
            }
            previous = versions[0].clone();
            assert!(
                read() == previous,
                "unknown first version or missing publication"
            );
        }
        fs::remove_file(&ready[1]).unwrap();
        loop {
            let bytes = read();
            assert!(
                bytes == previous || versions.contains(&bytes),
                "torn or unknown version"
            );
            let done = if round + 1 == ROUNDS {
                a.finished(OK, start) && b.finished(OK, start)
            } else {
                assert!(!a.finished(OK, start) && !b.finished(OK, start));
                ready.iter().all(|m| m.try_exists().unwrap())
            };
            if done {
                break;
            }
            thread::sleep(Duration::from_micros(50));
        }
        previous = read();
        assert!(versions.contains(&previous), "no complete new version");
        if round == 0 {
            assert!(previous == versions[1], "second writer did not publish");
        }
    }
    assert_eq!(count(&dir), 1, "successful writes left files");
    assert!(reads >= usize::from(ROUNDS) * 3);
    reads
}

/// Run in a normal synchronous `#[test]`. The caller checks the separately
/// reported process-exit and invalid-directory residue for its implementation.
pub fn check(replace: Replace, policy: Policy) -> Report {
    if let Ok(role) = env::var(ROLE) {
        assert_eq!(
            env::current_dir().unwrap(),
            PathBuf::from(env::var_os("APPKIT_FS_DIR").unwrap())
        );
        child(&role, replace).unwrap();
        process::exit(OK);
    }
    let path = env::temp_dir().join(format!(
        "appkit-{}-{:?}",
        process::id(),
        thread::current().id()
    ));
    fs::DirBuilder::new().mode(0o700).create(&path).unwrap();
    let scratch = Scratch(path);
    let root = &scratch.0;
    assert_eq!(run(root, "paths"), 0, "path leftovers");
    let modes: Vec<u32> = fs::read_to_string(root.join("modes"))
        .unwrap()
        .split_whitespace()
        .map(|s| s.parse().unwrap())
        .collect();
    let probe = root.join("probe");
    fs::write(&probe, []).unwrap();
    let expected = match policy {
        Policy::Private => [0o600; 3],
        Policy::Preserve => [0o600, 0o640, 0o740],
        Policy::System => [mode(&probe), 0o640, 0o1740],
    };
    assert_eq!(modes, expected, "permission policy {policy:?}");
    let report = Report {
        modes: modes.try_into().unwrap(),
        error_leftovers: run(root, "error"),
        exit_leftovers: run(root, "exit"),
        directory_leftovers: run(root, "directory"),
        reads: race(root),
    };
    assert_eq!(report.error_leftovers, 0, "error cleanup");
    eprintln!("{policy:?} {report:?}");
    report
}
