//go:build unix

package pilot

import (
	"os"
	"strings"
	"testing"
)

func TestManagedAlias(t *testing.T) {
	t.Chdir(t.TempDir())
	run(t, true, "adopt checks --profile go-service")
	plan := run(t, true, "upgrade plan")
	apply := strings.Split(strings.Split(plan, "appkit ")[1], "\n")[0]
	if err := os.Link(rule, "alias"); err != nil {
		t.Fatal(err)
	}
	run(t, false, apply)
	for _, path := range []string{rule, "alias"} {
		check(t, path, script("go-service", 1, false))
	}
}
