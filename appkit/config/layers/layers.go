// Package layers resolves explicitly supplied flags, environment variables,
// one optional file and defaults, in that order. Each Resolve call is independent.
package layers

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// Kind describes the wire type before any consumer-specific decoding.
type Kind string

const (
	String Kind = "" // The zero value.
	Bool   Kind = "bool"
	Int    Kind = "int"
	List   Kind = "list"
	Object Kind = "object"
)

// Alias provides alternative names for a field in one or more sources.
type Alias struct {
	Flag, Env, FileKey string
}

// Field describes a single logical key. Empty source names disable that
// binding. A nil Default is absent, even for strings. EnvFile explicitly
// enables ENV_FILE indirection for each environment binding.
type Field struct {
	Key, Flag, Env, FileKey string
	Aliases                 []Alias
	Kind                    Kind
	Default                 *string `json:"-" yaml:"-"`
	Sensitive               bool
	EnvFile                 bool
	// Decode can replace Decoded after all built-in type checks succeed.
	// Only the winning value is passed to the callback.
	Decode func(Value) (any, error) `json:"-" yaml:"-"`
}

func (f Field) names() []Alias {
	return append([]Alias{{Flag: f.Flag, Env: f.Env, FileKey: f.FileKey}}, f.Aliases...)
}

// Source identifies the layer that supplied a value.
type Source string

const (
	CLI     Source = "CLI"
	Env     Source = "ENV"
	File    Source = "file"
	Default Source = "default"
)

// Value records the winning spelling and file line (zero outside files).
// Raw is text for scalars and JSON for structured values. Decoded holds a
// string, bool, int, []any, map[string]any, or the result of Field.Decode.
type Value struct {
	Raw       string `json:"-" yaml:"-"`
	Decoded   any    `json:"-" yaml:"-"`
	Present   bool
	Source    Source
	Name      string
	Line      int
	Sensitive bool
}

// Format omits payloads for all verbs, including %#v. This also protects
// values before a reader has associated them with a sensitive field.
func (v Value) Format(s fmt.State, _ rune) {
	fmt.Fprintf(s, "%s %s", v.Source, v.Name)
	if v.Line != 0 {
		fmt.Fprintf(s, " (line %d)", v.Line)
	}
}

// FileReader validates a complete document against the allowed file names
// and returns raw values indexed by spelling. Errors must omit input data.
type FileReader func(io.Reader, map[string]Kind) (map[string]Value, error)

// Resolver selects a single file by ConfigFlag then ConfigEnv. No file is
// searched for. LookupEnv defaults to os.LookupEnv.
type Resolver struct {
	Fields                []Field
	LookupEnv             func(string) (string, bool)
	ConfigFlag, ConfigEnv string
	ReadFile              FileReader
}

// Resolve parses args without a program name. Missing fields have Present
// false. A malformed file fails even if every field is overridden.
func (r Resolver) Resolve(args []string) (map[string]Value, error) {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	resolve, err := r.Bind(fs)
	if err != nil {
		return nil, err
	}
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return nil, errors.New("invalid config arguments")
	}
	return resolve()
}

func (r Resolver) resolve(flags map[string]string, kinds map[string]Kind) (map[string]Value, error) {
	if r.LookupEnv == nil {
		r.LookupEnv = os.LookupEnv
	}
	file, err := r.readConfig(flags, kinds)
	if err != nil {
		return nil, err
	}

	result := make(map[string]Value, len(r.Fields))
	for _, f := range r.Fields {
		v, err := r.selectValue(f, flags, file)
		if err != nil {
			return nil, err
		}
		v.Sensitive = f.Sensitive || f.EnvFile
		if v.Present {
			v.Decoded, err = parse(f.Kind, v.Raw)
			if err != nil {
				return nil, fmt.Errorf("%v: invalid %s", v, f.Kind)
			}
		}
		result[f.Key] = v
	}

	// Run callbacks in schema order, only after validating every input.
	for _, f := range r.Fields {
		v := result[f.Key]
		if f.Decode != nil && v.Present {
			v.Decoded, err = f.Decode(v)
			if err != nil {
				return nil, fmt.Errorf("%v: decoding failed", v)
			}
			result[f.Key] = v
		}
	}
	return result, nil
}

func (r Resolver) readConfig(flags map[string]string, kinds map[string]Kind) (map[string]Value, error) {
	path, explicit := flags[r.ConfigFlag]
	if explicit && strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("CLI %s: empty config path", r.ConfigFlag)
	}
	if !explicit && r.ConfigEnv != "" {
		var ok bool
		path, ok = r.LookupEnv(r.ConfigEnv)
		if !ok {
			return nil, nil
		}
	}
	if path == "" {
		return nil, nil
	}
	if r.ReadFile == nil {
		return nil, errors.New("config path supplied without a file reader")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open config file")
	}
	defer file.Close()
	return r.ReadFile(file, kinds)
}

func (r Resolver) selectValue(f Field, flags map[string]string, file map[string]Value) (Value, error) {
	var cli, env, doc Value
	var indirect bool
	for _, name := range f.names() {
		if raw, ok := flags[name.Flag]; ok {
			if cli.Present {
				return Value{}, fmt.Errorf("CLI %s: conflicting names", f.Key)
			}
			cli = Value{Raw: raw, Present: true, Source: CLI, Name: name.Flag}
		}
		if v, ok := file[name.FileKey]; ok {
			if doc.Present {
				return Value{}, fmt.Errorf("file %s (line %d): conflicting names", f.Key, v.Line)
			}
			doc = v
		}
		if name.Env == "" {
			continue
		}
		key := name.Env
		raw, ok := r.LookupEnv(key)
		if f.EnvFile {
			if path, set := r.LookupEnv(key + "_FILE"); set && strings.TrimSpace(path) != "" {
				key, raw, ok = key+"_FILE", strings.TrimSpace(path), true
				indirect = true
			}
		}
		if ok {
			if env.Present {
				return Value{}, fmt.Errorf("ENV %s: conflicting names", f.Key)
			}
			env = Value{Raw: raw, Present: true, Source: Env, Name: key}
		}
	}

	switch {
	case cli.Present:
		return cli, nil
	case env.Present:
		if indirect {
			data, err := os.ReadFile(env.Raw)
			if err != nil {
				return Value{}, fmt.Errorf("%v: cannot read secret file", env)
			}
			env.Raw = strings.TrimRight(string(data), "\r\n")
		}
		return env, nil
	case doc.Present:
		return doc, nil
	case f.Default != nil:
		return Value{Raw: *f.Default, Present: true, Source: Default, Name: f.Key}, nil
	default:
		return Value{}, nil
	}
}

func parse(kind Kind, raw string) (any, error) {
	switch kind {
	case String:
		return raw, nil
	case Bool:
		return strconv.ParseBool(raw)
	case Int:
		return strconv.Atoi(raw)
	}
	var value any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&value); err == nil && dec.Decode(new(any)) == io.EOF {
		switch value.(type) {
		case []any:
			if kind == List {
				return value, nil
			}
		case map[string]any:
			if kind == Object {
				return value, nil
			}
		}
	}
	return nil, errors.New("wrong structured value")
}

// Bind registers config flags alongside the application's own flags.
// Call the returned function after fs.Parse succeeds. Use a fresh FlagSet
// per invocation. The caller controls parser errors, output and usage.
func (r Resolver) Bind(fs *flag.FlagSet) (func() (map[string]Value, error), error) {
	bindings := make(map[string]Kind)
	bind := func(name string, kind Kind) error {
		if name == "" {
			return nil
		}
		_, exists := bindings[name]
		if strings.HasPrefix(name, "-") || strings.Contains(name, "=") || exists || fs.Lookup(name) != nil {
			return fmt.Errorf("invalid or duplicate flag %q", name)
		}
		bindings[name] = kind
		return nil
	}

	if err := bind(r.ConfigFlag, String); err != nil {
		return nil, err
	}
	keys := make(map[string]bool)
	env := map[string]bool{r.ConfigEnv: true}
	kinds := make(map[string]Kind)
	for _, f := range r.Fields {
		if f.Key == "" || keys[f.Key] {
			return nil, fmt.Errorf("empty or duplicate field key %q", f.Key)
		}
		keys[f.Key] = true
		switch f.Kind {
		case String, Bool, Int, List, Object:
		default:
			return nil, fmt.Errorf("%s: unsupported kind", f.Key)
		}
		for _, name := range f.names() {
			if err := bind(name.Flag, f.Kind); err != nil {
				return nil, err
			}
			if key := name.Env; key != "" {
				if env[key] || (f.EnvFile && env[key+"_FILE"]) {
					return nil, fmt.Errorf("%s: duplicate environment binding", f.Key)
				}
				env[key] = true
				if f.EnvFile {
					env[key+"_FILE"] = true
				}
			}
			if key := name.FileKey; key != "" {
				if _, exists := kinds[key]; exists {
					return nil, fmt.Errorf("%s: duplicate file binding", f.Key)
				}
				kinds[key] = f.Kind
			}
		}
	}

	// Validate the full schema before modifying the caller's FlagSet. Defer
	// conversion so the flag package never echoes an invalid field value.
	flags := make(map[string]string)
	for name, kind := range bindings {
		set := func(value string) error {
			flags[name] = value
			return nil
		}
		if kind == Bool {
			fs.BoolFunc(name, "", set)
		} else {
			fs.Func(name, "", set)
		}
	}
	return func() (map[string]Value, error) { return r.resolve(flags, kinds) }, nil
}
