package main

import (
	"strings"
	"testing"

	mcpv1 "github.com/karma-git/appkit-go/gen/appkit/mcp/v1"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"google.golang.org/protobuf/types/pluginpb"
)

func TestCamelToLowerSnakeAndSchema(t *testing.T) {
	if got := camelToLowerSnake("GetOrder"); got != "get_order" {
		t.Fatalf("got %q, want get_order", got)
	}
	if got := camelToLowerSnake("GetHTTPStatus"); got != "get_http_status" {
		t.Fatalf("got %q, want get_http_status", got)
	}

	schema := buildMessageSchema((&wrapperspb.StringValue{}).ProtoReflect().Descriptor(), 0)
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("expected properties map, got %+v", schema)
	}
	valSchema, ok := props["value"].(map[string]any)
	if !ok || valSchema["type"] != "string" {
		t.Fatalf("unexpected value schema: %+v", props["value"])
	}
}

func TestGenerateFileStrictOptIn(t *testing.T) {
	optInOpts := &descriptorpb.MethodOptions{}
	proto.SetExtension(optInOpts, mcpv1.E_Tool, &mcpv1.ToolOptions{
		Enabled:     true,
		Name:        "get_order",
		Description: "Fetch an order by ID",
		ReadOnly:    true,
		Scopes:      []string{"orders:read"},
	})
	optOutOpts := &descriptorpb.MethodOptions{}
	proto.SetExtension(optOutOpts, mcpv1.E_Tool, &mcpv1.ToolOptions{
		Enabled: false,
	})

	fdp := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("orders/v1/orders.proto"),
		Package: proto.String("orders.v1"),
		Syntax:  proto.String("proto3"),
		Options: &descriptorpb.FileOptions{
			GoPackage: proto.String("example.com/orders/gen/proto/orders/v1;ordersv1"),
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("GetOrderRequest"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("id"),
						JsonName: proto.String("id"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
					},
				},
			},
			{Name: proto.String("GetOrderResponse")},
		},
		Service: []*descriptorpb.ServiceDescriptorProto{
			{
				Name: proto.String("OrderService"),
				Method: []*descriptorpb.MethodDescriptorProto{
					{
						Name:       proto.String("GetOrder"),
						InputType:  proto.String(".orders.v1.GetOrderRequest"),
						OutputType: proto.String(".orders.v1.GetOrderResponse"),
						Options:    optInOpts,
					},
					{
						Name:       proto.String("DeleteOrder"),
						InputType:  proto.String(".orders.v1.GetOrderRequest"),
						OutputType: proto.String(".orders.v1.GetOrderResponse"),
					},
					{
						Name:       proto.String("DisabledOrder"),
						InputType:  proto.String(".orders.v1.GetOrderRequest"),
						OutputType: proto.String(".orders.v1.GetOrderResponse"),
						Options:    optOutOpts,
					},
				},
			},
		},
	}

	req := &pluginpb.CodeGeneratorRequest{
		FileToGenerate: []string{"orders/v1/orders.proto"},
		ProtoFile:      []*descriptorpb.FileDescriptorProto{fdp},
	}
	plugin, err := protogen.Options{}.New(req)
	if err != nil {
		t.Fatalf("protogen.New: %v", err)
	}
	for _, f := range plugin.Files {
		generateFile(plugin, f)
	}
	resp := plugin.Response()
	if resp.Error != nil {
		t.Fatalf("plugin error: %s", *resp.Error)
	}
	if len(resp.File) != 1 {
		t.Fatalf("got %d generated files, want 1", len(resp.File))
	}
	content := resp.File[0].GetContent()
	for _, mustContain := range []string{
		"RegisterOrderServiceMCPTools",
		`"get_order"`,
		"ReadOnly:",
		`"orders:read"`,
		"impl.GetOrder",
	} {
		if !strings.Contains(content, mustContain) {
			t.Errorf("generated file missing %q:\n%s", mustContain, content)
		}
	}
	for _, mustNotContain := range []string{"DeleteOrder", "DisabledOrder"} {
		if strings.Contains(content, mustNotContain) {
			t.Errorf("non-opt-in method %q must not be generated:\n%s", mustNotContain, content)
		}
	}
}
