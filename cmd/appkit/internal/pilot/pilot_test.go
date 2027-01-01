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

func TestExpoBoundary(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, name := range []string{"package.json", "package-lock.json", "progress.mjs", "app/reset-password.tsx"} {
		put(t, expoRoot+"/"+name, name)
	}
	put(t, expoRoot+"/app/index.tsx", `import "./reset-password"`)
	for _, name := range []string{"credentials/production.json", "service_account.json", "app/credentials/production.json", "app/service-account.json", "native/metadata.json", "shots/home.png"} {
		put(t, expoRoot+"/"+name, "{}")
		run(t, true, "new mobile --profile expo")
		absent(t, "mobile/"+name)
		check(t, "mobile/app/index.tsx", `import "./reset-password"`)
		check(t, "mobile/app/reset-password.tsx", "app/reset-password.tsx")
		check(t, "mobile/progress.mjs", "progress.mjs")
		if err := os.RemoveAll("mobile"); err != nil {
			t.Fatal(err)
		}
	}
	put(t, expoRoot+"/app/unknown.ts", "export default 1")
	run(t, false, "new mobile --profile expo")
	absent(t, "mobile")
	put(t, "mobile/keep", "local")
	run(t, false, "new mobile --profile expo")
	check(t, "mobile/keep", "local")
}

func TestExpoScreenCollisions(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, file := range []string{"package.json", "package-lock.json", "service_account.json", "credentials/production.json"} {
		put(t, expoRoot+"/"+file, "{}")
	}
	const cmd = "new mobile --profile expo"
	const source = "export default function Info() { return null; }"
	var imports string
	safe := []string{"reset-password", "credentialing", "service_accounts", "service-accounting"}
	for _, name := range safe {
		imports += "import \"./" + name + "\";\n"
		put(t, expoRoot+"/app/"+name+".tsx", source)
	}
	for _, name := range []string{"service_account", "credential-help", "service-account-settings", "credentials", "Service_Account", "credential.help"} {
		path := "app/" + name + ".tsx"
		put(t, expoRoot+"/"+path, source)
		put(t, expoRoot+"/app/index.tsx", "import \"./"+name+"\";\n"+imports)
		err := Run(strings.Fields(cmd), &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("expected refusal naming %s, got %v", path, err)
		}
		absent(t, "mobile")
		if err := os.Remove(expoRoot + "/" + path); err != nil {
			t.Fatal(err)
		}
	}
	put(t, expoRoot+"/app/index.tsx", imports)
	run(t, true, cmd)
	check(t, "mobile/app/index.tsx", imports)
	for _, name := range safe {
		check(t, "mobile/app/"+name+".tsx", source)
	}
	absent(t, "mobile/service_account.json")
	absent(t, "mobile/credentials")
}

func TestGoModuleNames(t *testing.T) {
	t.Chdir(t.TempDir())
	reserved := []string{"aux", "con", "prn", "nul"}
	for _, digit := range "123456789" {
		reserved = append(reserved, "com"+string(digit), "lpt"+string(digit))
	}
	for _, name := range reserved {
		run(t, false, "new "+name+" --profile go-service")
		absent(t, name)
	}
	put(t, "aux/keep", "local")
	run(t, false, "new aux --profile go-service")
	check(t, "aux/keep", "local")
	for _, name := range []string{"auxiliary", "console", "printer", "null", "com0", "com10", "lpt0", "lpt10", "com1-api"} {
		run(t, true, "new "+name+" --profile go-service")
		check(t, name+"/go.mod", "module example.com/"+name+"\n\ngo 1.26.0\n")
	}
}

func TestExpoImportedFeature(t *testing.T) {
	t.Chdir(t.TempDir())
	files := map[string]string{
		"package.json": "{}", "package-lock.json": "{}",
		"app/index.tsx": `import CacheSettings from "./cache-settings/index";
export default function Home() { return <CacheSettings />; }`,
		"app/cache-settings/index.tsx": `import { Feedback } from "../../ui";
export default function CacheSettings() { return <Feedback message="Cache settings ready" />; }`,
		"ui.tsx": `export function Feedback({message}: {message: string}) { return <div>{message}</div>; }`,
	}
	for path, data := range files {
		put(t, expoRoot+"/"+path, data)
	}
	run(t, true, "new mobile --profile expo")
	for path, data := range files {
		check(t, "mobile/"+path, data)
	}
}

func TestExpoUnsupportedImports(t *testing.T) {
	for _, path := range []string{"credential-help.ts", "credential-sample.js", "service-account-status/index.tsx", "credentials/view.tsx", "private/index.tsx", "more/other.tsx", "more/deeper/index.tsx", "profile.ts"} {
		t.Run(path, func(t *testing.T) {
			t.Chdir(t.TempDir())
			put(t, expoRoot+"/package.json", "{}")
			put(t, expoRoot+"/package-lock.json", "{}")
			put(t, expoRoot+"/app/index.tsx", `import "./`+strings.TrimSuffix(path, filepath.Ext(path))+`";`)
			put(t, expoRoot+"/app/"+path, "export default function Info() { return null; }")
			err := Run([]string{"new", "mobile", "--profile", "expo"}, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "app/"+strings.Split(path, "/")[0]) {
				t.Fatalf("expected path error for %s, got %v", path, err)
			}
			absent(t, "mobile")
		})
	}
}
