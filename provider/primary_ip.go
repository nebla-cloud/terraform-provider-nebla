// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

type primaryIPResource struct{ base }

type primaryIPModel struct {
	ID               types.Int64  `tfsdk:"id"`
	Name             types.String `tfsdk:"name"`
	Type             types.String `tfsdk:"type"`
	Location         types.String `tfsdk:"location"`
	Description      types.String `tfsdk:"description"`
	Labels           types.Map    `tfsdk:"labels"`
	AutoDelete       types.Bool   `tfsdk:"auto_delete"`
	DeleteProtection types.Bool   `tfsdk:"delete_protection"`
	IPAddress        types.String `tfsdk:"ip_address"`
}

func newPrimaryIPResource() resource.Resource { return &primaryIPResource{base{name: "primary_ip"}} }

func (m *primaryIPModel) read(p *nebla.PrimaryIP) {
	m.ID, m.Name, m.Type = types.Int64Value(p.ID), types.StringValue(p.Name), types.StringValue(string(p.Type))
	m.Location = keepRef(m.Location, p.Location.ID, p.Location.Name)
	m.Description, m.IPAddress = types.StringValue(p.Description), types.StringValue(p.IP)
	m.Labels = labelState(m.Labels, p.Labels)
	m.AutoDelete, m.DeleteProtection = types.BoolValue(p.AutoDelete), types.BoolValue(p.Protection.Delete)
}

func ipTypeAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Required:            true,
		MarkdownDescription: "`ipv4` or `ipv6`. Changing it replaces the address.",
		Validators:          []validator.String{stringvalidator.OneOf("ipv4", "ipv6")},
		PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
	}
}

func (r *primaryIPResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A public address a server uses as its own. Give it to a server with `ipv4_primary_ip_id` or `ipv6_primary_ip_id`, " +
			"and the address stays when the server is replaced.",
		Attributes: map[string]schema.Attribute{
			"id":          idAttribute(),
			"name":        generatedNameAttribute(),
			"type":        ipTypeAttribute(),
			"location":    locationAttribute(true, "Location name or ID."),
			"description": descriptionAttribute(),
			"labels":      labelsAttribute(),
			"auto_delete": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "Delete the address when its server is deleted. Defaults to `false`, unlike the panel, so replacing a server keeps it.",
			},
			"delete_protection": protectionAttribute("address"),
			"ip_address":        computedString("The address."),
		},
	}
}

func (r *primaryIPResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m primaryIPModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	labels := labelMap(ctx, m.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := retryBusy(ctx, r.c, func() (*nebla.PrimaryIP, error) {
		return r.c.PrimaryIPs.Create(ctx, nebla.PrimaryIPCreateOpts{Name: m.Name.ValueString(), Description: m.Description.ValueString(),
			Labels: labels, Type: nebla.IPType(m.Type.ValueString()), Location: m.Location.ValueString(),
			AutoDelete: m.AutoDelete.ValueBoolPointer(), Protection: protect(m.DeleteProtection)})
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot create primary IP", err.Error())
		return
	}
	m.read(p)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *primaryIPResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m primaryIPModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := r.c.PrimaryIPs.Get(ctx, m.ID.ValueInt64())
	if isNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read primary IP", err.Error())
		return
	}
	m.read(p)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *primaryIPResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m primaryIPModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	labels := labelMap(ctx, m.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := retryBusy(ctx, r.c, func() (*nebla.PrimaryIP, error) {
		return r.c.PrimaryIPs.Update(ctx, m.ID.ValueInt64(), nebla.PrimaryIPUpdateOpts{Name: m.Name.ValueStringPointer(),
			Description: m.Description.ValueStringPointer(), Labels: &labels, AutoDelete: m.AutoDelete.ValueBoolPointer(),
			Protection: protect(m.DeleteProtection)})
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot update primary IP", err.Error())
		return
	}
	m.read(p)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *primaryIPResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m primaryIPModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.c.remove(ctx, func() (*nebla.Action, error) { return nil, r.c.PrimaryIPs.Delete(ctx, m.ID.ValueInt64()) })
	if err != nil {
		resp.Diagnostics.AddError("Cannot delete primary IP", err.Error())
	}
}

func (r *primaryIPResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByRef(ctx, req, resp, func(ctx context.Context, name string) (int64, error) {
		v, err := r.c.PrimaryIPs.GetByName(ctx, name)
		if err != nil {
			return 0, err
		}
		return v.ID, nil
	})
}
