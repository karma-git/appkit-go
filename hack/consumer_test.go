package hack_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"
)

const appkit = "github.com/karma-git/appkit-go"

func TestExternalConsumers(t *testing.T) {
	core := []string{appkit + "/appkit", appkit + "/appkit/config"}
	t.Run("core", func(t *testing.T) {
		checkConsumer(t, "minimal-consumer", read(t, "testdata/core/main.go"), nil, core)
	})
	t.Run("httpserver", func(t *testing.T) {
		checkConsumer(t, "http-consumer", read(t, "testdata/httpserver/main.go"), nil,
			[]string{appkit + "/appkit/httpserver", appkit + "/appkit/internal/background"})
	})
	t.Run("redis", func(t *testing.T) {
		checkConsumer(t, "redis-consumer", read(t, "testdata/redis/main.go"),
			strings.Fields(read(t, "testdata/redis/modules.txt")),
			strings.Fields(read(t, "testdata/redis/packages.txt")))
	})
	t.Run("README", func(t *testing.T) {
		const fence = "```"
		block := regexp.MustCompile("(?ms)^## Quick Start \\(Minimal Core\\)\\s+" + fence + "go\\n(.*?)^" + fence + "$")
		match := block.FindStringSubmatch(read(t, "../README.md"))
		if match == nil {
			t.Fatal("missing README Quick Start Go example")
		}
		checkConsumer(t, "service", match[1], nil, core, "serve")
	})
}

// Include the relay fakes so testing Outbox cannot pull in a broker either.
func TestOutboxPublisherBoundary(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-test", "../appkit/outbox")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s failed: %v\n%s", cmd, err, out)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if pkg == appkit+"/appkit/kafka" || strings.HasPrefix(pkg, "github.com/twmb/franz-go/") ||
			strings.HasPrefix(pkg, "github.com/ThreeDotsLabs/watermill") {
			t.Errorf("Outbox depends on %q", pkg)
		}
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func consumerModule(t *testing.T, name string) (string, func(...string) string) {
	t.Helper()
	t.Setenv("GOWORK", "off")
	// The temporary module is independent of any VCS checkout above TMPDIR.
	t.Setenv("GOFLAGS", strings.TrimSpace(os.Getenv("GOFLAGS")+" -buildvcs=false"))
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	goCmd := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = dir
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s failed: %v\n%s%s", cmd, err, out, stderr.String())
		}
		return string(out)
	}

	module := "example.com/" + name
	goCmd("mod", "init", module)
	goCmd("mod", "edit", "-replace", appkit+"="+repo)
	return dir, goCmd
}

func checkConsumer(t *testing.T, name, source string, indirect, packages []string, args ...string) {
	dir, goCmd := consumerModule(t, name)
	module := "example.com/" + name
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	goCmd("mod", "tidy")
	var mod struct {
		Require []struct {
			Path     string
			Indirect bool
		}
	}
	if err := json.Unmarshal([]byte(goCmd("mod", "edit", "-json")), &mod); err != nil {
		t.Fatal(err)
	}
	var direct, transitive []string
	for _, req := range mod.Require {
		if req.Indirect {
			transitive = append(transitive, req.Path)
		} else {
			direct = append(direct, req.Path)
		}
	}
	checkPaths(t, "go mod tidy (direct)", direct, []string{appkit})
	checkPaths(t, "go mod tidy (indirect)", transitive, indirect)

	nonStd := strings.Fields(goCmd("list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "."))
	checkPaths(t, "go list -deps", nonStd, append([]string{module}, packages...))

	goCmd("build", "-trimpath", "-o", "consumer", ".")
	var info debug.BuildInfo
	if err := json.Unmarshal([]byte(goCmd("version", "-m", "-json", "consumer")), &info); err != nil {
		t.Fatal(err)
	}
	if info.Main.Path != module {
		t.Fatalf("unexpected main module %q", info.Main.Path)
	}
	var deps []string
	for _, dep := range info.Deps {
		deps = append(deps, dep.Path)
	}
	checkPaths(t, "go version -m", deps, append([]string{appkit}, indirect...))

	// The runtime can define stdlib symbols (e.g. runtime/debug.SetTraceback)
	// without importing their packages, so allow the toolchain's full stdlib.
	std := strings.Fields(goCmd("list", "std"))
	checkSymbols(t, goCmd("tool", "nm", "consumer"), append(std, nonStd...))
	runConsumer(t, dir, args)
}

// Keep unrelated adapters and Kubernetes dependencies out even if an allowance is expanded.
var forbidden = regexp.MustCompile(`(?i)k8s\.io/|` +
	`appkit-go/appkit/(postgres|kafka|cassandra|s3|obs|mcp|rpc|outbox|realtime)|` +
	`jackc/pgx|pressly/goose|franz-go|watermill|gocql|aws-sdk|modelcontextprotocol|` +
	`connectrpc\.com|vanguard|google\.golang\.org/(grpc|protobuf)|protovalidate|prometheus/client_golang`)

func checkPaths(t *testing.T, stage string, got, want []string) {
	t.Helper()
	for _, path := range got {
		if forbidden.MatchString(path) {
			t.Fatalf("%s includes forbidden dependency %q", stage, path)
		}
		if !slices.Contains(want, path) {
			t.Fatalf("%s includes unexpected dependency %q", stage, path)
		}
	}
	for _, path := range want {
		if !slices.Contains(got, path) {
			t.Fatalf("%s is missing expected dependency %q", stage, path)
		}
	}
}

func checkSymbols(t *testing.T, symbols string, packages []string) {
	t.Helper()
	if !strings.Contains(symbols, "main.main") {
		t.Fatal("go tool nm did not report main.main")
	}
	if match := forbidden.FindString(symbols); match != "" {
		t.Fatalf("go tool nm includes forbidden reference %q", match)
	}
	allowed := make(map[string]bool)
	for _, pkg := range packages {
		allowed[pkg] = true
	}
	// Include paths embedded in wrappers, interface tables and type arguments.
	// Go escapes dots in the last path segment (e.g. semconv/v1%2e24%2e0).
	prefixes := strings.NewReplacer("type:.eq.", "", "type:.hash.", "", "type:.gcmask.", "", "go:itab.", "")
	path := regexp.MustCompile(`[\w.%~-]+(/[\w.%~-]+)*/[\w%~-]+`)
	for _, match := range path.FindAllString(prefixes.Replace(symbols), -1) {
		pkg := strings.ReplaceAll(match, "%2e", ".")
		if !allowed[pkg] {
			t.Fatalf("go tool nm references unexpected package %q", pkg)
		}
	}
}

func runConsumer(t *testing.T, dir string, args []string) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "consumer"), args...)
	cmd.Dir = dir
	cmd.Env = []string{} // Use the documented defaults regardless of the developer's environment.
	if len(args) == 0 {
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("consumer failed: %v\n%s", err, out)
		}
		return
	}

	// The README example waits for Ctrl-C. Run installs signal handlers before logging startup.
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	started := false
	log := bufio.NewScanner(stderr)
	for log.Scan() {
		t.Log(log.Text())
		if !started && strings.Contains(log.Text(), "application started") {
			started = true
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Error(err)
			}
		}
	}
	if err := log.Err(); err != nil {
		t.Error(err)
	}
	if err := cmd.Wait(); err != nil || !started {
		t.Fatalf("README serve failed (started=%v): %v", started, err)
	}
}
