package hack_test

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"testing"
)

// Keep the composed service in its own module. Its adapter dependencies must
// never become allowances for the minimal consumers.
func TestOrdersService(t *testing.T) {
	dir, goCmd := consumerModule(t, "orders")
	if err := os.CopyFS(dir, os.DirFS("testdata/orders")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"testdata/legacy.sql", "migrations/001_lease_claims.sql"} {
		sql := read(t, "../appkit/outbox/"+path)
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(path)), []byte(sql), 0600); err != nil {
			t.Fatal(err)
		}
	}
	goCmd("mod", "tidy")
	args := []string{"test", "-v", "-count=1", "-timeout=90s"}
	if os.Getenv("APPKIT_STORAGE_INTEGRATION") == "" {
		args = append(args, "-skip=^TestOutboxUpgrade$")
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "-race" && setting.Value == "true" {
				args = append(args, "-race")
			}
		}
	}
	t.Log(goCmd(args...))
}

func TestOrdersExamples(t *testing.T) {
	const fence = "```"
	blocks := regexp.MustCompile("(?ms)^" + fence + "go\\n(.*?)^" + fence + "$")
	examples := blocks.FindAllStringSubmatch(read(t, "../docs/orders.md"), -1)
	if len(examples) == 0 {
		t.Fatal("missing orders guide Go examples")
	}
	source := read(t, "testdata/orders/orders.go")
	for _, example := range examples {
		if !strings.Contains(source, example[1]) {
			t.Errorf("example differs from the tested orders fixture:\n%s", example[1])
		}
	}
}

// Check the repository's relative inline links and simple heading fragments.
func TestDocumentationLinks(t *testing.T) {
	link := regexp.MustCompile(`\]\(([^)]+)\)`)
	heading := regexp.MustCompile(`(?m)^#+ (.+)$`)
	punctuation := regexp.MustCompile(`[^a-z0-9 -]`)
	for _, pattern := range []string{"../*.md", "../docs/*.md", "../docs/adr/*.md"} {
		files, err := filepath.Glob(pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		for _, file := range files {
			for _, match := range link.FindAllStringSubmatch(read(t, file), -1) {
				if strings.Contains(match[1], "://") {
					continue
				}
				path, fragment, _ := strings.Cut(match[1], "#")
				target := file
				if path != "" {
					target = filepath.Join(filepath.Dir(file), path)
				}
				if _, err := os.Stat(target); err != nil {
					t.Errorf("%s: %v", file, err)
					continue
				}
				if fragment == "" {
					continue
				}
				found := false
				for _, h := range heading.FindAllStringSubmatch(read(t, target), -1) {
					slug := punctuation.ReplaceAllString(strings.ToLower(h[1]), "")
					if strings.ReplaceAll(slug, " ", "-") == fragment {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("%s: missing heading for %s", file, match[1])
				}
			}
		}
	}
}
