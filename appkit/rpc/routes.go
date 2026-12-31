package rpc

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/vanguard"
	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Visibility selects a REST listener. It never grants direct RPC access.
type Visibility string

const (
	Public   Visibility = "public"
	Internal Visibility = "internal"
)

// RESTMethod classifies a registered Connect procedure, e.g. "/orders.v1.Orders/Get".
type RESTMethod struct {
	Procedure  string
	Visibility Visibility
}

type rawRoute struct {
	visibility Visibility
	pattern    string
	handler    http.Handler
}

type restRouter struct {
	listener *http.Server
	mux      *http.ServeMux
	methods  *connect.Server
	bindings []binding
}

// Build the routers privately so a failed registration cannot leave a
// partially mounted server. Neither HTTP router ever mounts connecthttp.
func (s *Server) ensureMounted() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mounted {
		return nil
	}

	routers := map[Visibility]*restRouter{
		Public:   {listener: s.publicSrv, mux: http.NewServeMux(), methods: connect.NewServer()},
		Internal: {listener: s.internalSrv, mux: http.NewServeMux(), methods: connect.NewServer()},
	}
	patterns, err := s.classify(routers)
	if err != nil {
		return err
	}
	for visibility, router := range routers {
		for _, b := range router.bindings {
			patterns = append(patterns, routePattern{visibility: visibility, method: b.method, path: b.template})
		}
	}
	for _, raw := range s.raw {
		if err := mountRaw(routers[raw.visibility].mux, raw); err != nil {
			return err
		}
		patterns = append(patterns, raw.routePattern())
	}
	if err := validatePatterns(patterns); err != nil {
		return err
	}

	docs := http.NewServeMux()
	for visibility, router := range routers {
		if len(router.bindings) == 0 {
			continue
		}
		if err := vanguard.Mount(router.mux, router.methods); err != nil {
			return fmt.Errorf("mount %s Vanguard REST routes: %w", visibility, err)
		}
		if router.listener != nil {
			if err := mountOpenAPI(docs, visibility, router.bindings); err != nil {
				return err
			}
		}
	}

	if s.grpcSrv != nil {
		direct := http.NewServeMux()
		connecthttp.Mount(direct, s.connectServer)
		connecthttp.Mount(direct, s.internalConnectServer)
		s.grpcSrv.Handler = direct
	}
	for _, router := range routers {
		if router.listener != nil {
			router.listener.Handler = router.mux
		}
	}
	s.openAPI = docs
	s.mounted = true
	return nil
}

// classify checks the configured inventory against both Connect registries
// and reserves direct procedure paths even when GRPCAddr is disabled.
func (s *Server) classify(routers map[Visibility]*restRouter) ([]routePattern, error) {
	pending := make(map[string]Visibility)
	for _, m := range s.cfg.REST {
		if m.Visibility != Public && m.Visibility != Internal {
			return nil, fmt.Errorf("invalid REST visibility %q for %q", m.Visibility, m.Procedure)
		}
		if _, ok := pending[m.Procedure]; ok {
			return nil, fmt.Errorf("duplicate REST visibility for %q", m.Procedure)
		}
		pending[m.Procedure] = m.Visibility
	}

	services := make(map[string]*connect.Server)
	var patterns []routePattern
	restEnabled := !s.cfg.DisableREST && (s.publicSrv != nil || s.internalSrv != nil)
	for _, owner := range []*connect.Server{s.connectServer, s.internalConnectServer} {
		for spec := range owner.Specs() {
			service, method, _ := strings.Cut(strings.TrimPrefix(spec.Procedure, "/"), "/")
			if !strings.HasPrefix(spec.Procedure, "/") || !protoreflect.FullName(service).IsValid() || !protoreflect.Name(method).IsValid() {
				return nil, fmt.Errorf("invalid RPC procedure %q", spec.Procedure)
			}
			// connecthttp owns an unknown-method subtree per service.
			if prev := services[service]; prev != nil && prev != owner {
				return nil, fmt.Errorf("ambiguous RPC service %q registered on both servers", service)
			}
			services[service] = owner
			patterns = append(patterns, routePattern{path: spec.Procedure})

			rule, err := httpRule(spec)
			if err != nil {
				return nil, err
			}
			if rule == nil {
				continue
			}
			visibility, classified := pending[spec.Procedure]
			if restEnabled && !classified {
				return nil, fmt.Errorf("missing REST visibility for %q", spec.Procedure)
			}
			if owner == s.internalConnectServer && visibility == Public {
				return nil, fmt.Errorf("internal-only procedure %q cannot have public REST visibility", spec.Procedure)
			}
			delete(pending, spec.Procedure)
			if !restEnabled {
				continue
			}
			if err := routers[visibility].register(owner, spec, rule); err != nil {
				return nil, err
			}
		}
	}
	for procedure := range pending {
		return nil, fmt.Errorf("REST visibility for %q does not match a registered google.api.http binding", procedure)
	}

	return patterns, nil
}

func (r *restRouter) register(owner *connect.Server, spec connect.Spec, rule *annotations.HttpRule) error {
	r.methods.Register(connect.Method{
		Spec: spec,
		Handler: func(ctx context.Context, method connect.Spec, stream connect.ServerStream) error {
			// Preserve Vanguard's CallInfo and run the owner's interceptors once.
			info, _ := connect.CallInfoForServerContext(ctx)
			return owner.Call(ctx, method.Procedure, info, stream)
		},
	})
	r.bindings = append(r.bindings, newBinding(spec.Procedure, rule))
	for _, extra := range rule.GetAdditionalBindings() {
		if len(extra.GetAdditionalBindings()) != 0 {
			return fmt.Errorf("nested additional bindings for %q", spec.Procedure)
		}
		r.bindings = append(r.bindings, newBinding(spec.Procedure, extra))
	}
	return nil
}

// Convert ServeMux's invalid or conflicting pattern panics into setup errors.
func mountRaw(mux *http.ServeMux, raw rawRoute) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("mount %s HTTP pattern %q: %v", raw.visibility, raw.pattern, r)
		}
	}()
	mux.Handle(raw.pattern, raw.handler)
	return nil
}

func httpRule(spec connect.Spec) (*annotations.HttpRule, error) {
	desc, ok := spec.Schema.(protoreflect.MethodDescriptor)
	if !ok {
		return nil, nil
	}
	if want := "/" + string(desc.Parent().FullName()) + "/" + string(desc.Name()); spec.Procedure != want {
		return nil, fmt.Errorf("RPC procedure %q does not match descriptor %q", spec.Procedure, want)
	}
	options := desc.Options().ProtoReflect()
	ext := annotations.E_Http.TypeDescriptor()
	if !options.Has(ext) {
		return nil, nil
	}
	value := options.Get(ext).Message().Interface()
	if rule, ok := value.(*annotations.HttpRule); ok {
		return rule, nil
	}
	// A dynamically loaded descriptor may carry a dynamic message extension.
	data, err := proto.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("read HTTP rule for %s: %w", spec.Procedure, err)
	}
	var rule annotations.HttpRule
	if err := proto.Unmarshal(data, &rule); err != nil {
		return nil, fmt.Errorf("decode HTTP rule for %s: %w", spec.Procedure, err)
	}
	return &rule, nil
}
