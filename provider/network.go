// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

type networkResource struct{ base }

type networkModel struct {
	ID       types.Int64  `tfsdk:"id"`
	Name     types.String `tfsdk:"name"`
	Location types.String `tfsdk:"location"`
	IPRange  types.String `tfsdk:"ip_range"`
	Labels   types.Map    `tfsdk:"labels"`
}

func newNetworkResource() resource.Resource { return &networkResource{base{name: "network"}} }

func (m *networkModel) read(n *nebla.Network) {
	m.ID, m.Name, m.IPRange = types.Int64Value(n.ID), types.StringValue(n.Name), types.StringValue(n.IPRange)
	m.Location = keepRef(m.Location, n.Location.ID, n.Location.Name)
	m.Labels = labelState(m.Labels, n.Labels)
}

func (r *networkResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A private network that servers in one location can join. Servers join with their `networks` attribute.",
		Attributes: map[string]schema.Attribute{
			"id":       idAttribute(),
			"name":     nameAttribute(),
			"location": locationAttribute(true, "Location name or ID."),
			"ip_range": schema.StringAttribute{
				Optional: true, Computed: true,
				MarkdownDescription: "IPv4 range such as `10.1.0.0/16`, inside `10.0.0.0/8`, `172.16.0.0/12` or `192.168.0.0/16`, from `/8` to `/28`. " +
					"The panel picks a free one when left out. Changing it replaces the network, and every server has to leave the old one first.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown(), stringplanmodifier.RequiresReplaceIfConfigured()},
			},
			"labels": labelsAttribute(),
		},
	}
}

func (r *networkResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m networkModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	labels := labelMap(ctx, m.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	n, err := retryBusy(ctx, r.c, func() (*nebla.Network, error) {
		return r.c.Networks.Create(ctx, nebla.NetworkCreateOpts{Name: m.Name.ValueString(), Location: m.Location.ValueString(),
			IPRange: m.IPRange.ValueString(), Labels: labels})
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot create network", err.Error())
		return
	}
	m.read(n)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *networkResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m networkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	n, err := r.c.Networks.Get(ctx, m.ID.ValueInt64())
	if isNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read network", err.Error())
		return
	}
	m.read(n)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *networkResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m networkModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	labels := labelMap(ctx, m.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	n, err := retryBusy(ctx, r.c, func() (*nebla.Network, error) {
		return r.c.Networks.Update(ctx, m.ID.ValueInt64(), nebla.NetworkUpdateOpts{Name: m.Name.ValueStringPointer(), Labels: &labels})
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot update network", err.Error())
		return
	}
	m.read(n)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *networkResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m networkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.c.remove(ctx, func() (*nebla.Action, error) { return nil, r.c.Networks.Delete(ctx, m.ID.ValueInt64()) })
	if err != nil {
		resp.Diagnostics.AddError("Cannot delete network", err.Error())
	}
}

func (r *networkResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByRef(ctx, req, resp, func(ctx context.Context, name string) (int64, error) {
		v, err := r.c.Networks.GetByName(ctx, name)
		if err != nil {
			return 0, err
		}
		return v.ID, nil
	})
}
