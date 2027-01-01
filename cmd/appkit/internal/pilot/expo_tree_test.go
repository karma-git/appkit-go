package pilot

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestExpoTemplateTree(t *testing.T) {
	public := map[string]string{
		"package.json": "{}", "package-lock.json": "{}",
		"app/index.tsx":                `import CacheSettings from "./cache-settings/index";`,
		"app/cache-settings/index.tsx": `import { Feedback } from "../../ui";`,
		"ui.tsx":                       "export const Feedback = () => null;", "docs/README.md": "Starter",
	}
	fixture := func(t *testing.T) {
		t.Chdir(t.TempDir())
		for path, data := range public {
			put(t, expoRoot+"/"+path, data)
		}
	}
	const cmd = "new mobile --profile expo"
	t.Run("public and reserved", func(t *testing.T) {
		fixture(t)
		ignored := []string{".git/hooks/example.js", ".expo/state.json", ".cache/output.js", "demo/index.tsx", "node_modules/pkg/main.js", "dist/assets/main.js", "private/local.json", "credentials/key.json", "service_account.json", ".env.local", ".npmrc"}
		for _, path := range ignored {
			put(t, expoRoot+"/"+path, "synthetic")
		}
		run(t, true, cmd)
		for path, data := range public {
			check(t, "mobile/"+path, data)
		}
		for _, path := range ignored {
			absent(t, "mobile/"+path)
		}
	})
	paths := []string{"credential-help.tsx", "credential-badge.ts", "credential-badge.tsx", "cache-panel/index.tsx", "CacheMonitor/index.tsx", "docs/dist/index.js", "docs/.cache/index.ts", "app/cache-settings/.local.js", "docs/.draft.json", "DIST/index.js", "unknown.config"}
	for _, prefix := range []string{"", "docs/", "app/", "private/", "credentials/", "Service_Account-Data/sub/", ".hidden/", "cache-tools/"} {
		for _, file := range []string{"Credential-Panel.JS", ".helper.mjs", "service_account.ts", "nested/view.tsx"} {
			paths = append(paths, prefix+file)
		}
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture(t)
			switch path {
			case "credential-help.tsx":
				put(t, expoRoot+"/app/index.tsx", `import "../credential-help";`)
			case "credential-badge.ts", "credential-badge.tsx":
				put(t, expoRoot+"/ui.tsx", `import "./credential-badge";`)
			case "cache-panel/index.tsx":
				put(t, expoRoot+"/app/index.tsx", `import "../cache-panel/index";`)
			}
			put(t, expoRoot+"/"+path, "export default 1;")
			err := Run(strings.Fields(cmd), &bytes.Buffer{})
			if err == nil {
				t.Fatalf("silently accepted %s", path)
			}
			named := false
			for p := path; p != "."; p = filepath.Dir(p) {
				if strings.Contains(err.Error(), p) {
					named = true
					break
				}
			}
			if !named {
				t.Fatalf("missing offending path for %s: %v", path, err)
			}
			absent(t, "mobile")
			put(t, "mobile/keep", "local")
			run(t, false, cmd)
			check(t, "mobile/keep", "local")
		})
	}
}
