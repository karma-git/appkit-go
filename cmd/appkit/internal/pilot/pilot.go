// Package pilot implements a single-file, explicitly adopted check rule.
package pilot

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"strings"
)

const rule = ".appkit-check"
const usage = "usage: appkit new NAME --profile PROFILE | doctor | adopt checks --profile PROFILE | upgrade plan [--patch] | upgrade apply TOKEN | confirm checks TOKEN"

type profile struct {
	tools, template, status, test, lint, build string
}

var profiles = map[string]profile{
	"go-service": {"go1.26.0", "1", "tested", "go test ./...", "go vet ./...", "go build ./..."},
	"rust-desktop": {
		tools:    "cargo+rustc1.97.0",
		template: "2",
		status:   "tested headless",
		test:     "cargo test --workspace --locked\ncargo build --workspace --locked",
		lint: "cargo fmt --all -- --check\n" +
			"cargo clippy --workspace --all-targets --locked -- -D warnings\n" +
			"tree=$(cargo tree --locked --no-default-features -e features)\n" +
			"if printf '%s\\n' \"$tree\" | grep -Eq '(^|[[:space:]])(iced|iced_core|iced_winit|gpui|winit|wgpu)[[:space:]]v'; then\n" +
			"  echo 'unexpected GUI dependency in headless cargo tree' >&2\n" +
			"  exit 1\n" +
			"fi",
		build: "cargo build --workspace --locked",
	},
	"expo": {"unverified", "external", "experimental copy only", "npm run web\nnpm test", "npm run lint", "npm run web"},
}

func script(name string, version int, pending bool) string {
	p := profiles[name]
	s := fmt.Sprintf("# AppKit %s checks v%d\nset -eu\n", name, version)
	if pending {
		s += "# Manual verification pending\n"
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
		v1, pending, done := script(name, 1, false), script(name, 2, true), script(name, 2, false)
		version := 2
		next := pending
		switch old {
		case v1:
			version = 1
		case pending:
			next = done
		case done:
		default:
			continue
		}
		if patch {
			if version == 1 {
				return diff(out, old, next)
			}
			return nil
		}
		id := fmt.Sprintf("%x", sha256.Sum256([]byte(old+"\x00"+next)))
		if action != "" {
			if token != id || action == "confirm" && old != pending {
				return fmt.Errorf("stale plan or invalid confirmation")
			}
			if action == "apply" && version == 2 {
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
		fmt.Fprintf(out, "%s checks v%d -> v2 | unchanged baseline: CLI 1, tools %s, template %s, SDK none, chart none (%s)\n", name, version, p.tools, p.template, p.status)
		if old == done {
			fmt.Fprintln(out, "Current, verification recorded")
			return nil
		}
		fmt.Fprintln(out, manual)
		if old == pending {
			fmt.Fprintln(out, "After verification: appkit confirm checks", id)
			return nil
		}
		fmt.Fprintln(out, "Add lint before tests: appkit upgrade apply", id)
		return diff(out, old, next)
	}
	return fmt.Errorf("conflict: edited checks or unsupported version, expected exact v1 or v2")
}

func diff(out io.Writer, old, next string) error {
	lines := func(s, prefix string) string {
		return prefix + strings.ReplaceAll(strings.TrimSuffix(s, "\n"), "\n", "\n"+prefix) + "\n"
	}
	_, err := fmt.Fprintf(out, "--- a/%s\n+++ b/%s\n@@ -1,%d +1,%d @@\n%s%s", rule, rule, strings.Count(old, "\n"), strings.Count(next, "\n"), lines(old, "-"), lines(next, "+"))
	return err
}
