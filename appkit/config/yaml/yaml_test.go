package yaml_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/karma-git/appkit-go/appkit/config/layers"
	"github.com/karma-git/appkit-go/appkit/config/yaml"
)

func writeFile(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func resolver(env map[string]string, fields ...layers.Field) layers.Resolver {
	return layers.Resolver{
		Fields:     fields,
		ConfigFlag: "config", ConfigEnv: "CONFIG",
		LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		ReadFile:  yaml.Reader{}.Read,
	}
}

func TestPrecedence(t *testing.T) {
	path := writeFile(t, "# example\nenable: true\ncount: 9\nlabel: file\n")
	other := writeFile(t, "enabled: false\nenable: true\n")
	fields := []layers.Field{
		{Key: "feature", Flag: "enable", Env: "ENABLE", FileKey: "enable", Kind: layers.Bool, Default: new("true"),
			Aliases: []layers.Alias{{Flag: "enabled", Env: "ENABLED", FileKey: "enabled"}}},
		{Key: "count", Flag: "count", Env: "COUNT", FileKey: "count", Kind: layers.Int, Default: new("1")},
		{Key: "label", Flag: "label", Env: "LABEL", FileKey: "label", Default: new("fallback")},
	}
	for _, tc := range []struct {
		name    string
		args    []string
		env     map[string]string
		source  layers.Source
		feature bool
		count   int
		label   string
	}{
		{"defaults", nil, nil, layers.Default, true, 1, "fallback"},
		{"file", nil, map[string]string{"CONFIG": path}, layers.File, true, 9, "file"},
		{"env alias", nil, map[string]string{"CONFIG": path, "ENABLED": "false", "COUNT": "0", "LABEL": ""}, layers.Env, false, 0, ""},
		{"cli", []string{"--enable=false", "--count=0", "--label="}, map[string]string{"CONFIG": path, "ENABLE": "true", "COUNT": "8", "LABEL": "env"}, layers.CLI, false, 0, ""},
		{"cli alias", []string{"--enabled=false", "--count=0", "--label="}, map[string]string{"CONFIG": path, "ENABLE": "true", "COUNT": "8", "LABEL": "env"}, layers.CLI, false, 0, ""},
		{"path flag", []string{"--config", path}, map[string]string{"CONFIG": other}, layers.File, true, 9, "file"},
		{"empty path", []string{"--config="}, map[string]string{"CONFIG": path}, "", false, 0, ""},
		{"file conflict", []string{"--enable"}, map[string]string{"CONFIG": other}, "", false, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolver(tc.env, fields...).Resolve(tc.args)
			if tc.source == "" {
				if err == nil {
					t.Fatal("expected config error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]any{"feature": tc.feature, "count": tc.count, "label": tc.label} {
				v := got[key]
				if !v.Present || v.Source != tc.source || v.Decoded != want {
					t.Errorf("%s: wrong value or source %v", key, v)
				}
			}
			if v := got["feature"]; tc.source == layers.File && (v.Line != 2 || v.Name != "enable") {
				t.Errorf("missing file provenance: %v", v)
			}
		})
	}
}

func TestEnvFile(t *testing.T) {
	path := writeFile(t, "secret: yaml\n")
	secret := writeFile(t, "SYNTHETIC_CONTENT\r\n")
	missing := filepath.Join(t.TempDir(), "SYNTHETIC_PATH")
	for _, tc := range []struct {
		name           string
		enabled        bool
		env            map[string]string
		args           []string
		want, spelling string
	}{
		{"default", true, nil, nil, "fallback", "value"},
		{"yaml", true, map[string]string{"CONFIG": path}, nil, "yaml", "secret"},
		{"inline", true, map[string]string{"CONFIG": path, "KEY": "direct"}, nil, "direct", "KEY"},
		{"ignored unless enabled", false, map[string]string{"CONFIG": path, "KEY_FILE": secret, "KEY": "direct"}, nil, "direct", "KEY"},
		{"empty file path", true, map[string]string{"CONFIG": path, "KEY_FILE": "", "KEY": ""}, nil, "", "KEY"},
		{"indirect", true, map[string]string{"CONFIG": path, "KEY": "direct", "KEY_FILE": secret}, nil, "SYNTHETIC_CONTENT", "KEY_FILE"},
		{"alias indirect", true, map[string]string{"CONFIG": path, "OLD_FILE": secret}, nil, "SYNTHETIC_CONTENT", "OLD_FILE"},
		{"cli", true, map[string]string{"CONFIG": path, "KEY": "direct", "KEY_FILE": secret}, []string{"--key=cli"}, "cli", "key"},
		{"cli skips unreadable", true, map[string]string{"CONFIG": path, "KEY": "direct", "KEY_FILE": missing}, []string{"--key="}, "", "key"},
		{"unreadable", true, map[string]string{"CONFIG": path, "KEY": "direct", "KEY_FILE": missing}, nil, "", ""},
		{"conflicting env", true, map[string]string{"KEY": "direct", "OLD_FILE": secret}, nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := resolver(tc.env, layers.Field{Key: "value", Flag: "key", Env: "KEY", FileKey: "secret", Default: new("fallback"),
				EnvFile: tc.enabled, Sensitive: true, Aliases: []layers.Alias{{Env: "OLD"}}})
			got, err := r.Resolve(tc.args)
			if tc.spelling == "" {
				if err == nil || strings.Contains(err.Error(), "SYNTHETIC") {
					t.Fatal("missing or unsafe diagnostics")
				}
				return
			}
			if v := got["value"]; err != nil || v.Decoded != tc.want || v.Name != tc.spelling || !v.Present || !v.Sensitive || strings.Contains(fmt.Sprintf("%#v", got), "SYNTHETIC") {
				t.Fatalf("wrong or unsafe selection: %v", err)
			}
		})
	}
}

func TestStructuredOverrides(t *testing.T) {
	path := writeFile(t, "items: [a, b]\nsettings: {old: true, nested: {n: 1234567890123456789012345}}\n")
	items := layers.Field{Key: "items", Flag: "items", FileKey: "items", Kind: layers.List, Decode: func(v layers.Value) (any, error) {
		var items []string
		err := json.Unmarshal([]byte(v.Raw), &items)
		return items, err
	}}
	settings := layers.Field{Key: "settings", Env: "SETTINGS", FileKey: "settings", Kind: layers.Object}
	for _, tc := range []struct {
		name         string
		args         []string
		env          map[string]string
		wantItems    []string
		wantSettings map[string]any
	}{
		{"file", nil, map[string]string{"CONFIG": path}, []string{"a", "b"}, map[string]any{"old": true, "nested": map[string]any{"n": json.Number("1234567890123456789012345")}}},
		{"replace", []string{"--items=[]"}, map[string]string{"CONFIG": path, "SETTINGS": `{"fresh":false}`}, []string{}, map[string]any{"fresh": false}},
		{"empty", nil, map[string]string{"CONFIG": writeFile(t, "items: []\nsettings: {}")}, []string{}, map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolver(tc.env, items, settings).Resolve(tc.args)
			if err != nil || !reflect.DeepEqual(got["items"].Decoded, tc.wantItems) || !reflect.DeepEqual(got["settings"].Decoded, tc.wantSettings) {
				t.Fatalf("expected whole-value replacement: %v", err)
			}
		})
	}
}

func TestStructuredCodec(t *testing.T) {
	type policy struct {
		Enabled bool `json:"enabled"`
	}
	field := layers.Field{Key: "policy", FileKey: "policy", Kind: layers.Object, Sensitive: true,
		Decode: func(v layers.Value) (any, error) {
			var p policy
			dec := json.NewDecoder(strings.NewReader(v.Raw))
			dec.DisallowUnknownFields()
			err := dec.Decode(&p)
			return p, err
		},
	}
	for _, tc := range []struct {
		name, input string
		valid       bool
	}{
		{"known member", "policy: {enabled: true}", true},
		{"unknown member", "policy: {SYNTHETIC_SECRET: false}", false},
		{"quoted bool", "policy: {enabled: 'false'}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolver(map[string]string{"CONFIG": writeFile(t, tc.input)}, field).Resolve(nil)
			if tc.valid {
				if err != nil || got["policy"].Decoded != (policy{Enabled: true}) {
					t.Fatal("expected decoded policy")
				}
			} else if err == nil || err.Error() != "file policy (line 1): decoding failed" {
				t.Fatal("missing or unsafe structured decoder error")
			}
		})
	}
}

func TestStrictDocument(t *testing.T) {
	const marker = "SYNTHETIC_SECRET"
	kinds := map[string]layers.Kind{"token": layers.String, "items": layers.List, "obj": layers.Object, "enabled": layers.Bool, "n": layers.Int}
	for _, tc := range []struct {
		name, input string
	}{
		{"empty", ""},
		{"sequence", "[1,2]"},
		{"second document", "{}\n---\n{}"},
		{"empty second document", "{}\n---"},
		{"embedded nul", "{}\x00\n---\n{}"},
		{"unknown key", marker + ": 123"},
		{"duplicate", "token: " + marker + "\n\"token\": other"},
		{"nested duplicate", "items: [{a: {b: 1, b: 2}}]"},
		{"nested duplicate null", "obj: {a: null, a: 1}"},
		{"nonfinite number", "items: [.inf]"},
		{"non-string key", "obj: {1: abc}"},
		{"anchor", "token: &" + marker + " value"},
		{"alias", "items: [*" + marker + "]"},
		{"nested anchor and alias", "items: [&a x, {b: *a}]"},
		{"merge", "obj: {child: {<<: {a: 1}}}"},
		{"quoted merge", "items: [{\"<<\": 1}]"},
		{"explicit scalar tag", "token: !!str " + marker},
		{"explicit key tag", "!!str token: abc"},
		{"root tag", "!!map {}"},
		{"deep tag", "obj: {x: [!!map {}]}"},
		{"local tag", "items: [!" + marker + " val]"},
		{"non-specific tag", "token: ! " + marker},
		{"deep non-specific tag", "\ufeffobj:\r\n  ü: [! value]"},
		{"quoted bool", "enabled: 'false'"},
		{"uppercase bool", "enabled: TRUE"},
		{"numeric bool", "enabled: 0"},
		{"string bool", "enabled: yes"},
		{"quoted int", "n: '0'"},
		{"int overflow", "n: 999999999999999999999999999999999999"},
		{"string type", "token: false"},
		{"null", "token: null"},
		{"list type", "items: {}"},
		{"object type", "obj: []"},
		{"syntax", "token: [" + marker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := yaml.Reader{}.Read(strings.NewReader(tc.input), kinds)
			if err == nil || got != nil || strings.Contains(fmt.Sprintf("%v %+v %#v", err, err, err), marker) {
				t.Fatal("expected safe YAML error")
			}
		})
	}
	for _, input := range []string{"{}", "enabled: false\nn: 0", "token: '!!tag' # !", "token: |\n  ! plain text\n", "obj: {ü: ['ok!']}"} {
		if _, err := (yaml.Reader{}).Read(strings.NewReader(input), kinds); err != nil {
			t.Errorf("rejected valid file: %v", err)
		}
	}
}

func TestYAMLSize(t *testing.T) {
	for _, tc := range []struct {
		limit int64
		size  int
		valid bool
	}{
		{2, 2, true}, {2, 3, false}, {0, 1 << 20, true}, {0, 1<<20 + 1, false}, {-1, 2, false},
	} {
		input := strings.NewReader("{}" + strings.Repeat(" ", tc.size-2))
		_, err := (yaml.Reader{MaxBytes: tc.limit}).Read(input, nil)
		if (err == nil) != tc.valid {
			t.Errorf("limit %d, size %d: %v", tc.limit, tc.size, err)
		}
	}
}

func TestFileBeforeConsumerDecode(t *testing.T) {
	const marker = "SYNTHETIC_SECRET"
	for _, tc := range []struct{ extra, want string }{
		{"enabled: 'false'", "line 2"},
		{"enabled: true\nenabled: true", "line 3"},
		{"unrecognized: x", "line 2"},
		{"enabled: true", "file token (line 1)"},
	} {
		called := false
		r := resolver(map[string]string{"CONFIG": writeFile(t, "token: "+marker+"\n"+tc.extra)},
			layers.Field{Key: "token", FileKey: "token", Sensitive: true, Decode: func(v layers.Value) (any, error) {
				called = true
				return nil, errors.New(v.Raw)
			}},
			layers.Field{Key: "enable", FileKey: "enabled", Flag: "enable", Kind: layers.Bool})
		_, err := r.Resolve([]string{"--enable"})
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), marker) || called != (tc.extra == "enabled: true") {
			t.Fatalf("wrong validation order or unsafe diagnostic, called=%t", called)
		}
	}
}
