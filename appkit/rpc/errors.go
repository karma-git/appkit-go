package rpc

import (
	"errors"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
)

// ErrorMeta attaches key-value metadata to an AIP-193 google.rpc.ErrorInfo detail.
type ErrorMeta struct {
	Key   string
	Value string
}

// Meta constructs an ErrorMeta pair.
func Meta(key, value string) ErrorMeta {
	return ErrorMeta{Key: key, Value: value}
}

// NewError builds a Connect error carrying a standard AIP-193 google.rpc.ErrorInfo detail.
// The code, message, and ErrorInfo detail are serialized consistently across Connect,
// gRPC, gRPC-Web, REST (via Vanguard), and MCP.
func NewError(code connect.Code, domain, reason, msg string, meta ...ErrorMeta) *connect.Error {
	ce := connect.NewError(code, msg)
	info := &errdetails.ErrorInfo{
		Reason: reason,
		Domain: domain,
	}
	if len(meta) > 0 {
		info.Metadata = make(map[string]string, len(meta))
		for _, m := range meta {
			info.Metadata[m.Key] = m.Value
		}
	}
	if detail, err := connectproto.NewErrorDetail(info); err == nil {
		ce = ce.WithDetail(detail)
	}
	return ce
}

// ErrorInfoOf extracts the first google.rpc.ErrorInfo detail from a Connect error.
func ErrorInfoOf(err error) (*errdetails.ErrorInfo, bool) {
	if err == nil {
		return nil, false
	}
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return nil, false
	}
	for _, d := range ce.Details() {
		msg, uErr := connectproto.UnmarshalErrorDetail(d)
		if uErr != nil {
			continue
		}
		if info, ok := msg.(*errdetails.ErrorInfo); ok {
			return info, true
		}
	}
	return nil, false
}

// HasReason returns true if err carries an AIP-193 ErrorInfo matching domain and reason.
func HasReason(err error, domain, reason string) bool {
	info, ok := ErrorInfoOf(err)
	if !ok {
		return false
	}
	return info.GetDomain() == domain && info.GetReason() == reason
}
