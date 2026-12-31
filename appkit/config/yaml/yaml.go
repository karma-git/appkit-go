// Package yaml supplies an optional strict file reader for config/layers.
package yaml

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/karma-git/appkit-go/appkit/config/layers"
	"go.yaml.in/yaml/v3"
)

// Reader accepts one UTF-8 YAML mapping. MaxBytes defaults to 1 MiB.
type Reader struct {
	MaxBytes int64
}

// Read implements layers.FileReader. It never includes parser errors,
// unknown keys, paths or scalar contents in diagnostics.
func (r Reader) Read(src io.Reader, kinds map[string]layers.Kind) (map[string]layers.Value, error) {
	limit := r.MaxBytes
	if limit == 0 {
		limit = 1 << 20
	}
	if limit < 0 || limit == math.MaxInt64 {
		return nil, errors.New("invalid YAML byte limit")
	}
	data, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		return nil, errors.New("cannot read YAML file")
	}
	if int64(len(data)) > limit {
		return nil, errors.New("YAML file exceeds byte limit")
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("YAML file must be UTF-8")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("expected a YAML mapping")
	}
	if err := dec.Decode(new(yaml.Node)); err != io.EOF {
		return nil, errors.New("expected a single YAML document")
	}

	root := doc.Content[0]
	decoded, err := tagPositions(data).decode(root)
	if err != nil {
		return nil, err
	}
	mapping := decoded.(map[string]any)
	values := make(map[string]layers.Value)
	for i := 0; i < len(root.Content); i += 2 {
		key, node := root.Content[i], root.Content[i+1]
		kind, known := kinds[key.Value]
		if !known {
			return nil, fmt.Errorf("YAML line %d: unknown key", key.Line)
		}
		v := layers.Value{Present: true, Source: layers.File, Name: key.Value, Line: key.Line}
		v.Raw, err = raw(node, kind, mapping[key.Value])
		if err != nil {
			return nil, fmt.Errorf("%v: invalid YAML type", v)
		}
		values[key.Value] = v
	}
	return values, nil
}

// yaml.v3 drops the non-specific "!" tag from Node.Style. Index the source
// by the parser's one-based line and rune column so quoted text, block
// scalars and comments containing exclamation marks remain valid.
type positions map[int][]rune

func tagPositions(data []byte) positions {
	if !bytes.ContainsRune(data, '!') {
		return nil
	}
	breaks := strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")
	tags := make(positions)
	line := 1
	for text := range strings.SplitSeq(breaks.Replace(string(data)), "\n") {
		if strings.ContainsRune(text, '!') {
			tags[line] = []rune(text)
		}
		line++
	}
	return tags
}

// Walk keys as well as values before decoding. Never follow alias targets
// or let the YAML decoder expand merges or coerce mapping keys.
func (tags positions) decode(n *yaml.Node) (any, error) {
	line := tags[n.Line]
	tagged := n.Style&yaml.TaggedStyle != 0 || (n.Column > 0 && n.Column <= len(line) && line[n.Column-1] == '!')
	if tagged || n.Anchor != "" || n.Kind == yaml.AliasNode {
		return nil, fmt.Errorf("YAML line %d: tags, anchors and aliases are forbidden", n.Line)
	}
	switch n.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" || k.Value == "<<" {
				return nil, fmt.Errorf("YAML line %d: expected string key, merges forbidden", k.Line)
			}
			if _, err := tags.decode(k); err != nil {
				return nil, err
			}
			if _, exists := m[k.Value]; exists {
				return nil, fmt.Errorf("YAML line %d: duplicate key", k.Line)
			}
			value, err := tags.decode(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			m[k.Value] = value
		}
		return m, nil
	case yaml.SequenceNode:
		list := make([]any, len(n.Content))
		for i, child := range n.Content {
			v, err := tags.decode(child)
			if err != nil {
				return nil, err
			}
			list[i] = v
		}
		return list, nil
	}
	switch n.Tag {
	case "!!str":
		return n.Value, nil
	case "!!bool":
		if n.Value == "true" || n.Value == "false" {
			return n.Value == "true", nil
		}
	case "!!int", "!!float":
		// Marshal validates JSON number syntax without a float64 round trip.
		return json.Number(n.Value), nil
	case "!!null":
		return nil, nil
	}
	return nil, fmt.Errorf("YAML line %d: unsupported scalar", n.Line)
}

func raw(n *yaml.Node, kind layers.Kind, value any) (string, error) {
	switch {
	case kind == layers.String && n.Tag == "!!str", kind == layers.Bool && n.Tag == "!!bool":
		return n.Value, nil
	case kind == layers.Int && n.Tag == "!!int":
		_, err := strconv.Atoi(n.Value)
		return n.Value, err
	case kind == layers.List && n.Kind == yaml.SequenceNode, kind == layers.Object && n.Kind == yaml.MappingNode:
		b, err := json.Marshal(value)
		return string(b), err
	}
	return "", errors.New("wrong YAML type")
}
