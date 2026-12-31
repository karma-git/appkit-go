package rpc

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"google.golang.org/genproto/googleapis/api/annotations"
)

// OpenAPI validates and freezes registration. Pass the returned handler to
// obs.AdminConfig.OpenAPI. Only enabled REST listeners with bindings have a
// description, at /openapi/public.json or /openapi/internal.json.
func (s *Server) OpenAPI() (http.Handler, error) {
	if err := s.ensureMounted(); err != nil {
		return nil, err
	}
	return s.openAPI, nil
}

type binding struct {
	procedure, method, template string
}

func newBinding(procedure string, rule *annotations.HttpRule) binding {
	b := binding{procedure: procedure}
	switch p := rule.GetPattern().(type) {
	case *annotations.HttpRule_Get:
		b.method, b.template = http.MethodGet, p.Get
	case *annotations.HttpRule_Post:
		b.method, b.template = http.MethodPost, p.Post
	case *annotations.HttpRule_Put:
		b.method, b.template = http.MethodPut, p.Put
	case *annotations.HttpRule_Delete:
		b.method, b.template = http.MethodDelete, p.Delete
	case *annotations.HttpRule_Patch:
		b.method, b.template = http.MethodPatch, p.Patch
	case *annotations.HttpRule_Custom:
		b.method, b.template = p.Custom.GetKind(), p.Custom.GetPath()
	}
	return b
}

// Generate route descriptions, retaining the exact Google template for
// multi-segment captures and custom verbs that OpenAPI cannot express.
func mountOpenAPI(mux *http.ServeMux, visibility Visibility, bindings []binding) error {
	paths := map[string]map[string]any{}
	for _, b := range bindings {
		path, params := openAPIPath(b.template)
		if paths[path] == nil {
			paths[path] = map[string]any{}
		}
		op := map[string]any{
			"x-rpc-procedure":        b.procedure,
			"x-google-http-template": b.template,
			"responses":              map[string]any{"default": map[string]string{"description": "RPC response"}},
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		method := strings.ToLower(b.method)
		switch b.method {
		case "GET", "PUT", "POST", "DELETE", "OPTIONS", "HEAD", "PATCH", "TRACE":
		default:
			method = "x-http-method-" + b.method
		}
		if _, duplicate := paths[path][method]; duplicate {
			return fmt.Errorf("ambiguous OpenAPI binding %s %s", method, path)
		}
		paths[path][method] = op
	}
	data, err := json.Marshal(map[string]any{
		"openapi": "3.1.0",
		"info":    map[string]string{"title": string(visibility) + " REST API", "version": "1"},
		"paths":   paths,
	})
	if err != nil {
		return err
	}
	mux.HandleFunc("GET /openapi/"+string(visibility)+".json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	})
	return nil
}

func openAPIPath(template string) (string, []map[string]any) {
	var params []map[string]any
	segments := strings.Split(expandTemplate(template), "/")
	for i, segment := range segments {
		value, suffix, _ := strings.Cut(segment, ":")
		if value != "*" && value != "**" {
			continue
		}
		// Positional names keep multiple verbs on the same path together,
		// even when their protobuf input fields have different names.
		name := fmt.Sprintf("param%d", len(params)+1)
		segments[i] = "{" + name + "}"
		if suffix != "" {
			segments[i] += ":" + suffix
		}
		params = append(params, map[string]any{
			"in": "path", "name": name, "required": true,
			"schema": map[string]string{"type": "string"},
		})
	}
	return strings.Join(segments, "/"), params
}
