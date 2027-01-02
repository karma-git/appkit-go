// Package pilot implements a single-file, explicitly adopted check rule.
package pilot

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"io"
	"os"
	"strings"
)

const rule = ".appkit-check"
const usage = "usage: appkit new NAME --profile PROFILE | doctor [--diff] | adopt checks --profile PROFILE | upgrade plan [--patch] | upgrade apply TOKEN | confirm checks TOKEN"

type profile struct {
	tools, template, status, test, lint, build string
}

var profiles = map[string]profile{
	"go-service":   {"go1.26.0", "1", "tested", "go test ./...", "go vet ./...", "go build ./..."},
	"rust-desktop": {"cargo+rustc1.97.0+python3", "2", "tested headless", "cargo test --offline", "cargo clippy --offline --all-targets -- -D warnings", "cargo build --offline"},
	"expo":         {"unverified", "external", "experimental copy only", "npm run web\nnpm test", "npm run lint", "npm run web"},
}

//go:embed rust.sh
var rustChecks string

//go:embed rust-v3.sh
var rustV3 string

func latest(name string) int {
	if name == "rust-desktop" {
		return 4
	}
	return 2
}

func script(name string, version int, pending bool) string {
	p := profiles[name]
	s := fmt.Sprintf("# AppKit %s checks v%d\nset -eu\n", name, version)
	if pending {
		s += "# Manual verification pending\n"
	}
	// Versions 1 and 2 are the exact offline rules shipped before the Rust pilot.
	if name == "rust-desktop" && version >= 3 {
		checks := rustChecks
		if version == 3 {
			checks = rustV3
		}
		return s + strings.TrimPrefix(checks, "set -eu\n")
	}
	if version == 2 {
		s += p.lint + "\n"
	}
	return s + p.test + "\n"
}

func Run(args []string, out io.Writer) error {
	if len(args) == 4 && args[2] == "--profile" {
		name := args[3]
		if _, ok := profiles[name]; !ok {
			return fmt.Errorf("unknown profile %q", name)
		}
		if args[0] == "new" {
			return create(args[1], name)
		}
		if args[0] == "adopt" && args[1] == "checks" {
			return install(script(name, 1, false), "")
		}
	}
	if len(args) == 0 {
		return fmt.Errorf("%s", usage)
	}
	switch strings.Join(args, " ") {
	case "doctor --diff":
		return inspect(out, false, "local-diff", "")
	case "doctor", "upgrade plan", "upgrade plan --patch":
		return inspect(out, len(args) == 3, "", "")
	}
	if len(args) == 3 && args[2] != "" {
		if args[0] == "upgrade" && args[1] == "apply" {
			return inspect(out, false, "apply", args[2])
		}
		if args[0] == "confirm" && args[1] == "checks" {
			return inspect(out, false, "confirm", args[2])
		}
	}
	return fmt.Errorf("%s", usage)
}

func readRule() (string, error) {
	info, err := os.Lstat(rule)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || !singleLink(info) {
		return "", fmt.Errorf("unsafe checks file or hard link")
	}
	b, err := os.ReadFile(rule)
	return string(b), err
}

// Publish complete bytes in one directory operation. Adoption must never replace a file.
func install(next, old string) error {
	f, err := os.CreateTemp(".", ".checks-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(next)
	if err == nil {
		mode := os.FileMode(0644)
		if old != "" {
			info, statErr := os.Lstat(rule)
			if statErr != nil {
				return statErr
			}
			mode = info.Mode().Perm()
		}
		err = f.Chmod(mode)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if old == "" {
		return os.Link(f.Name(), rule)
	}
	if current, err := readRule(); err != nil || current != old {
		return fmt.Errorf("checks changed during upgrade")
	}
	return os.Rename(f.Name(), rule)
}

const manual = "Manual step required: run sh .appkit-check and verify your shared tasks invoke it"

func inspect(out io.Writer, patch bool, action, token string) error {
	old, err := readRule()
	if os.IsNotExist(err) && action == "" {
		if !patch {
			fmt.Fprintln(out, "Report only: checks unmanaged, versions unknown. To opt in: appkit adopt checks --profile PROFILE")
		}
		return nil
	}
	if err != nil {
		return err
	}
	for name, p := range profiles {
		current := latest(name)
		pending, done := script(name, current, true), script(name, current, false)
		version := current
		next := pending
		switch old {
		case pending:
			next = done
		case done:
		default:
			for version--; version > 0; version-- {
				if old == script(name, version, false) || (version > 1 && old == script(name, version, true)) {
					break
				}
			}
			if version == 0 {
				continue
			}
		}
		if action == "local-diff" {
			return nil
		}
		if patch {
			if version < current {
				return diff(out, old, next)
			}
			return nil
		}
		id := fmt.Sprintf("%x", sha256.Sum256([]byte(old+"\x00"+next)))
		if action != "" {
			if token != id || action == "confirm" && old != pending {
				return fmt.Errorf("stale plan or invalid confirmation")
			}
			if action == "apply" && version == current {
				if old == pending {
					fmt.Fprintln(out, manual)
				}
				return nil
			}
			if err := install(next, old); err != nil {
				return err
			}
			if next == pending {
				fmt.Fprintln(out, manual, "(run doctor for confirmation token)")
			} else {
				fmt.Fprintln(out, "Verification recorded")
			}
			return nil
		}
		fmt.Fprintf(out, "%s checks v%d -> v%d | tested baseline: CLI 1, tools %s, template %s, SDK none, chart none (%s)\n", name, version, current, p.tools, p.template, p.status)
		if old == done {
			fmt.Fprintln(out, "Current, verification recorded")
			return nil
		}
		fmt.Fprintln(out, manual)
		if old == pending {
			fmt.Fprintln(out, "After verification: appkit confirm checks", id)
			return nil
		}
		fmt.Fprintln(out, "Upgrade checks: appkit upgrade apply", id)
		return diff(out, old, next)
	}
	// Use the header to identify the comparison baseline only. Never accept
	// a modified body, even if its version and confirmation token look valid.
	for name := range profiles {
		for v := 1; v <= latest(name); v++ {
			expected := script(name, v, v > 1 && strings.Contains(old, "# Manual verification pending\n"))
			header, _, _ := strings.Cut(expected, "\n")
			if strings.Contains("\n"+old+"\n", "\n"+header+"\n") {
				if action != "local-diff" {
					return fmt.Errorf("conflict: edited checks, run appkit doctor --diff privately to inspect changes")
				}
				if err := diff(out, expected, old); err != nil {
					return err
				}
				return fmt.Errorf("conflict: edited checks, reconcile local changes before retrying")
			}
		}
	}
	return fmt.Errorf("conflict: unknown checks header or unsupported version")
}

func diff(out io.Writer, old, next string) error {
	lines := func(s, prefix string) string {
		body := prefix + strings.ReplaceAll(strings.TrimSuffix(s, "\n"), "\n", "\n"+prefix) + "\n"
		if !strings.HasSuffix(s, "\n") {
			body += "\\ No newline at end of file\n"
		}
		return body
	}
	count := func(s string) int { return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1 }
	_, err := fmt.Fprintf(out, "--- a/%s\n+++ b/%s\n@@ -1,%d +1,%d @@\n%s%s", rule, rule, count(old), count(next), lines(old, "-"), lines(next, "+"))
	return err
}
