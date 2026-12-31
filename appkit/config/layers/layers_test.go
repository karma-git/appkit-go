package layers_test

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/karma-git/appkit-go/appkit/config/layers"
)

func lookup(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	}
}

func TestExplicitFlags(t *testing.T) {
	r := layers.Resolver{
		Fields: []layers.Field{
			{Key: "feature", Flag: "enable", Kind: layers.Bool, Default: new("true")},
			{Key: "count", Flag: "count", Kind: layers.Int, Default: new("4")},
			{Key: "label", Flag: "label"},
		},
	}
	for _, tc := range []struct {
		name                  string
		args                  []string
		feature, count, label any
	}{
		{"bare", []string{"--enable"}, true, 4, nil},
		{"zero", []string{"--enable=false", "--count=0", "--label="}, false, 0, ""},
		{"repeat", []string{"--enable=false", "--enable", "-count", "5", "--count=6"}, true, 6, nil},
		{"fresh", nil, true, 4, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.Resolve(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]any{"feature": tc.feature, "count": tc.count, "label": tc.label} {
				if v := got[key]; v.Present != (want != nil) || v.Decoded != want {
					t.Errorf("%s: wrong presence or value from %v", key, v)
				}
			}
			if tc.args != nil && got["feature"].Source != layers.CLI {
				t.Error("lost explicit boolean")
			}
		})
	}
}

func TestBind(t *testing.T) {
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	debug := fs.Bool("debug", false, "")
	r := layers.Resolver{Fields: []layers.Field{
		{Key: "feature", Flag: "feature", Kind: layers.Bool},
		{Key: "other", Flag: "debug"},
	}}
	if _, err := r.Bind(fs); err == nil || fs.Lookup("feature") != nil {
		t.Fatal("expected atomic rejection of conflicting application flag")
	}
	r.Fields = r.Fields[:1]
	resolve, err := r.Bind(fs)
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.Parse([]string{"--debug", "--feature", "--feature=false", "serve"}); err != nil {
		t.Fatal(err)
	}
	got, err := resolve()
	if err != nil || !*debug || fs.Arg(0) != "serve" || got["feature"].Decoded != false {
		t.Fatalf("unexpected application or config flags: %v", err)
	}
}

func TestSchemaConflicts(t *testing.T) {
	field := layers.Field{Key: "one", Flag: "one", Env: "ONE", FileKey: "one", EnvFile: true}
	for _, tc := range []struct {
		name  string
		other layers.Field
	}{
		{"empty key", layers.Field{}},
		{"field", layers.Field{Key: "one"}},
		{"flag", layers.Field{Key: "two", Flag: "one"}},
		{"env", layers.Field{Key: "two", Env: "ONE"}},
		{"file", layers.Field{Key: "two", FileKey: "one"}},
		{"flag alias", layers.Field{Key: "two", Aliases: []layers.Alias{{Flag: "one"}}}},
		{"file alias", layers.Field{Key: "two", Aliases: []layers.Alias{{FileKey: "one"}}}},
		{"secret alias", layers.Field{Key: "two", Aliases: []layers.Alias{{Env: "ONE_FILE"}}}},
		{"path flag", layers.Field{Key: "two", Flag: "config"}},
		{"path env", layers.Field{Key: "two", Env: "CONFIG"}},
		{"invalid flag", layers.Field{Key: "two", Flag: "-bad"}},
		{"unsupported kind", layers.Field{Key: "two", Kind: "bad"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := layers.Resolver{Fields: []layers.Field{field, tc.other}, ConfigFlag: "config", ConfigEnv: "CONFIG", LookupEnv: lookup(nil)}
			if _, err := r.Resolve(nil); err == nil {
				t.Fatal("accepted invalid schema")
			}
		})
	}
}

func TestAliases(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		env      map[string]string
		wantName string
	}{
		{"cli alias beats env", []string{"--old="}, map[string]string{"NEW": "value"}, "old"},
		{"cli beats env alias", []string{"--new="}, map[string]string{"OLD": "value"}, "new"},
		{"env empty", nil, map[string]string{"OLD": ""}, "OLD"},
		{"two flags", []string{"--new=x", "--old=x"}, nil, ""},
		{"two variables", nil, map[string]string{"NEW": "", "OLD": "y"}, ""},
		{"shadowed conflict", []string{"--new=x"}, map[string]string{"NEW": "x", "OLD": "y"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := layers.Resolver{Fields: []layers.Field{{
				Key: "field", Flag: "new", Env: "NEW", Default: new("fallback"),
				Aliases: []layers.Alias{{Env: "OLD", Flag: "old"}},
			}}, LookupEnv: lookup(tc.env)}
			got, err := r.Resolve(tc.args)
			if tc.wantName == "" {
				if err == nil || !strings.Contains(err.Error(), "conflicting") {
					t.Fatal("expected alias conflict")
				}
				return
			}
			if err != nil || got["field"].Name != tc.wantName || got["field"].Decoded != "" {
				t.Fatalf("wrong selection: %v, %v", got, err)
			}
		})
	}
}

func TestSensitiveDiagnostics(t *testing.T) {
	const marker = "SYNTHETIC_PRIVATE_INPUT"
	missing := filepath.Join(t.TempDir(), marker)
	fail := func(v layers.Value) (any, error) { return nil, errors.New(v.Raw) }
	for _, tc := range []struct {
		name  string
		args  []string
		field layers.Field
		env   map[string]string
	}{
		{"integer", []string{"--secret=" + marker}, layers.Field{Flag: "secret", Kind: layers.Int}, nil},
		{"boolean", []string{"--secret=" + marker}, layers.Field{Flag: "secret", Kind: layers.Bool}, nil},
		{"default", nil, layers.Field{Default: new(marker), Decode: fail}, nil},
		{"environment", nil, layers.Field{Env: "SECRET", Decode: fail}, map[string]string{"SECRET": marker}},
		{"file path", nil, layers.Field{Env: "SECRET", EnvFile: true}, map[string]string{"SECRET_FILE": missing, "SECRET": marker}},
		{"bad flag", []string{"---" + marker}, layers.Field{}, nil},
		{"unknown flag", []string{"--" + marker + "=x"}, layers.Field{}, nil},
		{"config path", []string{"--config=" + missing}, layers.Field{}, nil},
		{"list", nil, layers.Field{Default: new(marker), Kind: layers.List}, nil},
		{"object", nil, layers.Field{Default: new("{} " + marker), Kind: layers.Object}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.field.Key, tc.field.Sensitive = "secret", true
			r := layers.Resolver{Fields: []layers.Field{tc.field}, LookupEnv: lookup(tc.env), ConfigFlag: "config",
				ReadFile: func(_ io.Reader, _ map[string]layers.Kind) (map[string]layers.Value, error) {
					t.Fatal("should not read missing file")
					return nil, nil
				}}
			got, err := r.Resolve(tc.args)
			if err == nil || got != nil || strings.Contains(fmt.Sprintf("%v %+v %#v", err, err, err), marker) {
				t.Fatal("missing or unsafe diagnostics")
			}
		})
	}
	r := layers.Resolver{Fields: []layers.Field{{Key: "secret", Default: new(marker), Sensitive: true}}}
	values, err := r.Resolve(nil)
	if err != nil || !values["secret"].Sensitive || values["secret"].Raw != marker {
		t.Fatal("missing sensitive value")
	}
	for _, v := range []any{r.Fields, values, values["secret"]} {
		encoded, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(fmt.Sprintf("%v %+v %#v %q %s", v, v, v, v, encoded), marker) {
			t.Fatal("unsafe formatting")
		}
	}
}

func TestNoProcessMutation(t *testing.T) {
	const key = "APPKIT_LAYERS_TEST_EXPLICIT_ENV"
	t.Setenv(key, "untouched")
	r := layers.Resolver{Fields: []layers.Field{{Key: "name", Flag: "name", Env: key}}}
	if _, err := r.Resolve([]string{"--name=cli"}); err != nil {
		t.Fatal(err)
	}
	second, err := r.Resolve(nil)
	if err != nil || second["name"].Decoded != "untouched" || os.Getenv(key) != "untouched" {
		t.Fatal("state leaked across parses")
	}
}
