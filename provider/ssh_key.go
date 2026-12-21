// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

type sshKeyResource struct{ base }

type sshKeyModel struct {
	ID          types.Int64  `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	PublicKey   types.String `tfsdk:"public_key"`
	Fingerprint types.String `tfsdk:"fingerprint"`
}

func newSSHKeyResource() resource.Resource { return &sshKeyResource{base{name: "ssh_key"}} }

func sameKey(a, b string) bool {
	return strings.Join(strings.Fields(a), " ") == strings.Join(strings.Fields(b), " ")
}

func (m *sshKeyModel) read(k *nebla.SSHKey) {
	m.ID, m.Name, m.Fingerprint = types.Int64Value(k.ID), types.StringValue(k.Name), types.StringValue(k.Fingerprint)
	if !sameKey(m.PublicKey.ValueString(), k.PublicKey) {
		m.PublicKey = types.StringValue(k.PublicKey)
	}
}

func (r *sshKeyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An SSH public key that new servers can be created with.",
		Attributes: map[string]schema.Attribute{
			"id":   idAttribute(),
			"name": schema.StringAttribute{Required: true, MarkdownDescription: "Name, 1 to 100 characters."},
			"public_key": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "One OpenSSH public key. Changing it replaces the resource.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplaceIf(
					func(_ context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
						resp.RequiresReplace = !sameKey(req.StateValue.ValueString(), req.PlanValue.ValueString())
					}, "Replaces the key when it changes.", "Replaces the key when it changes.")},
			},
			"fingerprint": computedString("MD5 fingerprint of the key."),
		},
	}
}

func (r *sshKeyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m sshKeyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	k, err := r.c.SSHKeys.Create(ctx, nebla.SSHKeyCreateOpts{Name: m.Name.ValueString(), PublicKey: m.PublicKey.ValueString()})
	if err != nil {
		resp.Diagnostics.AddError("Cannot create SSH key", err.Error())
		return
	}
	m.read(k)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *sshKeyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m sshKeyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	k, err := r.c.SSHKeys.Get(ctx, m.ID.ValueInt64())
	if isNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read SSH key", err.Error())
		return
	}
	m.read(k)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *sshKeyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m sshKeyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	k, err := r.c.SSHKeys.Update(ctx, m.ID.ValueInt64(), nebla.SSHKeyUpdateOpts{Name: m.Name.ValueStringPointer()})
	if err != nil {
		resp.Diagnostics.AddError("Cannot update SSH key", err.Error())
		return
	}
	m.read(k)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *sshKeyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m sshKeyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.SSHKeys.Delete(ctx, m.ID.ValueInt64()); err != nil && !isNotFound(err) {
		resp.Diagnostics.AddError("Cannot delete SSH key", err.Error())
	}
}

func (r *sshKeyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByRef(ctx, req, resp, func(ctx context.Context, name string) (int64, error) {
		v, err := r.c.SSHKeys.GetByName(ctx, name)
		if err != nil {
			return 0, err
		}
		return v.ID, nil
	})
}
