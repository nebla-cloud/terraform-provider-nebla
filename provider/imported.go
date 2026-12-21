// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
)

const (
	importedKey  = "imported"
	replaceText  = "Changing it replaces the resource, except the first value set after an import."
	importedText = "The panel does not report this value, so after an import the first value set is recorded without replacing the resource."
)

type privateReader interface {
	GetKey(ctx context.Context, key string) ([]byte, diag.Diagnostics)
}

// markImported remembers that the resource was imported, so values the API does not return can be filled in.
func markImported(ctx context.Context, resp *resource.ImportStateResponse) {
	if resp.Private != nil {
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, importedKey, []byte("true"))...)
	}
}

func wasImported(ctx context.Context, p privateReader) bool {
	v, _ := p.GetKey(ctx, importedKey)
	return len(v) > 0
}

// replaceString replaces the resource unless an import left the value unset.
func replaceString() planmodifier.String {
	return stringplanmodifier.RequiresReplaceIf(func(ctx context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
		resp.RequiresReplace = !req.StateValue.IsNull() || !wasImported(ctx, req.Private)
	}, replaceText, replaceText)
}

func replaceList() planmodifier.List {
	return listplanmodifier.RequiresReplaceIf(func(ctx context.Context, req planmodifier.ListRequest, resp *listplanmodifier.RequiresReplaceIfFuncResponse) {
		resp.RequiresReplace = !req.StateValue.IsNull() || !wasImported(ctx, req.Private)
	}, replaceText, replaceText)
}
