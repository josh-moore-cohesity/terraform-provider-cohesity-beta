package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// Every resource's schema must be valid for the framework (defaults on computed attributes, plan modifiers, ...), and its
// model structs must line up with the schema -- the latter is checked by building an empty state from the schema.
func TestResourceSchemasAreValid(t *testing.T) {
	ctx := context.Background()
	for _, p := range (&CohesityProvider{}).Resources(ctx) {
		r := p()
		var meta resource.MetadataResponse
		r.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "cohesity"}, &meta)
		var sr resource.SchemaResponse
		r.Schema(ctx, resource.SchemaRequest{}, &sr)
		if sr.Diagnostics.HasError() {
			t.Errorf("%s: %v", meta.TypeName, sr.Diagnostics)
			continue
		}
		if d := sr.Schema.ValidateImplementation(ctx); d.HasError() {
			t.Errorf("%s: %v", meta.TypeName, d)
		}
	}
}

// An object of the schema's type with every attribute null must decode into the model struct: catches a tfsdk tag or type that doesn't match the schema.
func TestModelsMatchSchemas(t *testing.T) {
	ctx := context.Background()
	models := map[string]any{
		"cohesity_policy":                  &policyModel{},
		"cohesity_protection_group":        &pgModel{},
		"cohesity_protection_group_member": &pgMemberModel{},
	}
	for _, p := range (&CohesityProvider{}).Resources(ctx) {
		r := p()
		var meta resource.MetadataResponse
		r.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "cohesity"}, &meta)
		model, ok := models[meta.TypeName]
		if !ok {
			continue
		}
		var sr resource.SchemaResponse
		r.Schema(ctx, resource.SchemaRequest{}, &sr)
		ot := sr.Schema.Type().TerraformType(ctx).(tftypes.Object)
		vals := map[string]tftypes.Value{}
		for name, at := range ot.AttributeTypes {
			vals[name] = tftypes.NewValue(at, nil)
		}
		st := tfsdk.State{Schema: sr.Schema, Raw: tftypes.NewValue(ot, vals)}
		if d := st.Get(ctx, model); d.HasError() {
			t.Errorf("%s: %v", meta.TypeName, d)
		}
	}
}
