package pilot

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var validName = regexp.MustCompile("^[a-z][a-z0-9-]{0,62}$")

// Go rejects these module path elements on every host.
var reservedGoName = regexp.MustCompile(`^(aux|con|prn|nul|com[1-9]|lpt[1-9])$`)

func create(dir, name string) error {
	if name == "go-service" && reservedGoName.MatchString(dir) {
		return fmt.Errorf("reserved Go module path element %q", dir)
	}
	if !validName.MatchString(dir) {
		return fmt.Errorf("expected a lowercase project slug")
	}
	if err := os.Mkdir(dir, 0755); err != nil {
		return err
	}
	var err error
	if name == "expo" {
		err = copyExpo(dir)
	} else {
		for path, data := range starter(dir, name) {
			if err = os.WriteFile(filepath.Join(dir, path), []byte(data), 0644); err != nil {
				break
			}
		}
	}
	if err != nil {
		if cleanup := os.RemoveAll(dir); cleanup != nil {
			return fmt.Errorf("%w (cleanup failed: %v)", err, cleanup)
		}
	}
	return err
}

func starter(dir, name string) map[string]string {
	p := profiles[name]
	files := map[string]string{"Taskfile.yml": fmt.Sprintf("version: '3'\ntasks:\n  lint:\n    cmds: ['%s']\n  test:\n    cmds: ['%s']\n  build:\n    cmds: ['%s']\n", p.lint, p.test, p.build)}
	if name == "rust-desktop" {
		files[".gitignore"] = "/target/\n"
		files["Cargo.toml"] = fmt.Sprintf("[package]\nname = %q\nedition = \"2024\"\n\n[[bin]]\nname = \"desktop\"\npath = \"main.rs\"\n", dir)
		files["main.rs"] = `mod screen;

fn main() {
    println!("{}", screen::title(env!("CARGO_PKG_NAME")));
}
`
		files["screen.rs"] = `pub fn title(project: &str) -> String {
    format!("Welcome to {project}")
}

#[test]
fn renders_title() {
    assert_eq!(title("demo"), "Welcome to demo");
}
`
		return files
	}
	files[".gitignore"] = "/" + dir + "\n/" + dir + ".exe\n"
	files["go.mod"] = "module example.com/" + dir + "\n\ngo 1.26.0\n"
	files["main.go"] = `package main

import (
	"fmt"
	"log"
	"net/http"
	"time"
)

func health(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprintln(w, "ok")
}

func main() {
	http.HandleFunc("GET /health", health)
	server := http.Server{Addr: "127.0.0.1:8080", ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(server.ListenAndServe())
}
`
	files["main_test.go"] = `package main

import (
	"net/http/httptest"
	"testing"
)

func TestHealth(t *testing.T) {
	w := httptest.NewRecorder()
	health(w, httptest.NewRequest("GET", "/health", nil))
	if w.Body.String() != "ok\n" {
		t.Fatal(w.Body.String())
	}
}
`
	return files
}

const expoRoot = "templates/expo"

func copyExpo(dir string) error {
	for _, path := range []string{"templates", expoRoot} {
		if info, err := os.Lstat(path); err != nil || !info.IsDir() {
			return fmt.Errorf("missing or unsafe standalone templates/expo directory")
		}
	}
	err := filepath.WalkDir(expoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == expoRoot {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsafe template link %s", path)
		}
		rel, err := filepath.Rel(expoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !d.IsDir() && !d.Type().IsRegular() {
			return fmt.Errorf("unsafe template entry %s", path)
		}
		if !publicFile(rel, d.IsDir()) {
			// A screen may be imported even when its name resembles a credential.
			if !d.IsDir() && strings.EqualFold(filepath.Ext(rel), ".tsx") {
				return fmt.Errorf("unsupported or ambiguous Expo screen %q", rel)
			}
			if !excluded(d.Name(), d.IsDir()) {
				return fmt.Errorf("unsupported Expo template path %q", rel)
			}
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !singleLink(info) {
			return fmt.Errorf("unsafe template hard link %s", path)
		}
		dest := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0644)
	})
	if err != nil {
		return err
	}
	for _, file := range []string{"package.json", "package-lock.json"} {
		if info, err := os.Stat(filepath.Join(dir, file)); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("standalone Expo starter requires %s", file)
		}
	}
	return nil
}

// Allow only reviewed starter paths and flat application screens.
// Unknown inputs fail the copy so newly required modules cannot disappear silently.
func publicFile(rel string, dir bool) bool {
	if dir {
		return rel == "app" || rel == "docs"
	}
	switch rel {
	case ".gitignore", ".nvmrc", "NOTICE", "app.json", "browser.test.mjs",
		"docs/README.md", "eslint.config.js", "global.css", "metro.config.js",
		"package-lock.json", "package.json", "progress.mjs", "tsconfig.json",
		"ui.tsx", "uniwind-types.d.ts":
		return true
	}
	return screen.MatchString(rel) && !sensitive.MatchString(filepath.Base(rel))
}

var screen = regexp.MustCompile(`^app/[A-Za-z0-9_+-][A-Za-z0-9_+-]*[.]tsx$`)
var sensitive = regexp.MustCompile(`(?i)^(credentials?|service[-_]?account)([._-]|$)`)

func excluded(name string, dir bool) bool {
	base := strings.ToLower(name)
	if strings.HasPrefix(base, ".") || sensitive.MatchString(base) {
		return true
	}
	if !dir {
		return filepath.Ext(base) == ".pem"
	}
	switch base {
	case "node_modules", "dist", "target", "build", "coverage", "demo", "examples", "private", "android", "ios", "web-build", "out", "vendor", "__pycache__", "native", "shots":
		return true
	}
	return strings.Contains(base, "cache")
}
