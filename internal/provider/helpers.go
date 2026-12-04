package provider

import (
	"encoding/json"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"

	"terraform-provider-cohesity/internal/client"
)

// configureClient pulls the *client.Client out of ProviderData.
func configureClient(data any, diags *diag.Diagnostics) *client.Client {
	if data == nil { // provider not configured yet (e.g. during validate)
		return nil
	}
	c, ok := data.(*client.Client)
	if !ok {
		diags.AddError("Unexpected provider data type", fmt.Sprintf("expected *client.Client, got %T", data))
		return nil
	}
	return c
}

// dig walks nested map[string]any by key; returns nil if any step is missing.
func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func asString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	}
	return ""
}

func asInt64(v any) (int64, bool) {
	switch t := v.(type) {
	case json.Number:
		n, err := t.Int64()
		return n, err == nil
	case float64:
		return int64(t), true
	case int64:
		return t, true
	}
	return 0, false
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}
