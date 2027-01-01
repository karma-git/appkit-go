package pilot

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func run(t *testing.T, ok bool, command string) string {
	t.Helper()
	var out bytes.Buffer
	err := Run(strings.Fields(command), &out)
	if (err == nil) != ok {
		t.Fatalf("%s: %v, %s", command, err, &out)
	}
	return out.String()
}

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("%s: %q, %v", path, got, err)
	}
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("unexpected %s", path)
	}
}

func TestLifecycle(t *testing.T) {
	check(t, "testdata/rust-v1.sh", script("rust-desktop", 1, false))
	t.Chdir(t.TempDir())
	run(t, true, "new desktop --profile rust-desktop")
	t.Chdir("desktop")
	put(t, "screen.rs", "// custom screen")
	put(t, "Taskfile.yml", "version: '3'\ntasks:\n  custom: go test ./...\n")
	for _, cmd := range []string{"doctor", "upgrade plan"} {
		if !strings.Contains(run(t, true, cmd), "Report only") {
			t.Fatal(cmd)
		}
		absent(t, rule)
	}
	run(t, true, "adopt checks --profile rust-desktop")
	run(t, false, "adopt checks --profile go-service")
	old := script("rust-desktop", 1, false)
	plan := run(t, true, "upgrade plan")
	patch := run(t, true, "upgrade plan --patch")
	if patch == "" || !strings.HasSuffix(plan, patch) || !strings.Contains(plan, manual) {
		t.Fatal(plan)
	}
	check(t, rule, old)
	apply := strings.Split(strings.Split(plan, "appkit ")[1], "\n")[0]
	put(t, rule, old+"# local")
	run(t, false, apply)
	check(t, rule, old+"# local")
	put(t, rule, script("go-service", 1, false))
	run(t, false, apply)
	put(t, rule, old)
	run(t, true, apply)
	check(t, rule, script("rust-desktop", 2, true))
	check(t, "screen.rs", "// custom screen")
	check(t, "Taskfile.yml", "version: '3'\ntasks:\n  custom: go test ./...\n")
	if run(t, true, "upgrade plan --patch") != "" {
		t.Fatal("nonempty repeat")
	}
	report := run(t, true, "doctor")
	if !strings.Contains(report, manual) {
		t.Fatal(report)
	}
	run(t, true, strings.Split(report, "appkit ")[1])
	check(t, rule, script("rust-desktop", 2, false))
	put(t, rule, strings.Replace(old, "v1", "v99", 1))
	run(t, false, "upgrade plan")
}

func TestSafety(t *testing.T) {
	t.Chdir(t.TempDir())
	run(t, false, "new ../escape --profile go-service")
	run(t, false, "new demo --profile unknown")
	run(t, true, "new demo --profile go-service")
	run(t, false, "new demo --profile go-service")
	if err := os.Symlink("demo/go.mod", rule); err != nil {
		t.Fatal(err)
	}
	run(t, false, "doctor")
	run(t, false, "upgrade apply fake")
	run(t, false, "adopt checks --profile go-service")
	check(t, "demo/go.mod", "module example.com/demo\n\ngo 1.26.0\n")
}

func TestExpoFixture(t *testing.T) {
	t.Chdir(t.TempDir())
	const cmd = "new mobile --profile expo"
	run(t, false, cmd)
	absent(t, "mobile")
	for _, path := range []string{"package.json", "package-lock.json", "app/index.tsx", ".gitignore", "NOTICE", ".nvmrc", "demo/index.tsx", "node_modules/x.js", ".git/config", ".env", ".npmrc", ".private.json", "dist/index.js", "credentials.json", "key.pem", ".expo/state.json"} {
		put(t, expoRoot+"/"+path, path)
	}
	run(t, true, cmd)
	for _, path := range []string{"package.json", "package-lock.json", "app/index.tsx", ".gitignore", "NOTICE", ".nvmrc"} {
		check(t, "mobile/"+path, path)
	}
	for _, path := range []string{"demo", "node_modules", ".git", ".env", ".npmrc", ".private.json", "dist", "credentials.json", "key.pem", ".expo"} {
		absent(t, "mobile/"+path)
	}
	if err := os.Symlink("package.json", expoRoot+"/link"); err != nil {
		t.Fatal(err)
	}
	run(t, false, "new unsafe --profile expo")
	absent(t, "unsafe")
}

func TestExpoExportBeforeBrowserTests(t *testing.T) {
	for _, version := range []int{1, 2} {
		if !strings.HasSuffix(script("expo", version, false), "npm run web\nnpm test\n") {
			t.Fatalf("checks v%d must export before testing", version)
		}
	}
}
