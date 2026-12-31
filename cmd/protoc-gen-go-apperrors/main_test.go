package main

import "testing"

func TestSymbolNameGeneration(t *testing.T) {
	tests := []struct {
		enumName string
		rawVal   string
		want     string
	}{
		{"OrderErrorReason", "ORDER_ERROR_REASON_NOT_FOUND", "OrderNotFound"},
		{"OrderErrorReason", "ORDER_ERROR_REASON_ALREADY_PAID", "OrderAlreadyPaid"},
		{"PaymentError", "PAYMENT_ERROR_INSUFFICIENT_FUNDS", "PaymentInsufficientFunds"},
	}
	for _, tc := range tests {
		prefix := derivePrefix(tc.enumName)
		got := symbolName(prefix, tc.enumName, tc.rawVal)
		if got != tc.want {
			t.Errorf("symbolName(%q, %q) = %q, want %q", tc.enumName, tc.rawVal, got, tc.want)
		}
	}
}
