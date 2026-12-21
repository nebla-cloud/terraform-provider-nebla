// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

type floatingIPResource struct{ base }

type floatingIPModel struct {
	ID               types.Int64  `tfsdk:"id"`
	Name             types.String `tfsdk:"name"`
	Type             types.String `tfsdk:"type"`
	Location         types.String `tfsdk:"location"`
	ServerID         types.Int64  `tfsdk:"server_id"`
	Description      types.String `tfsdk:"description"`
	Labels           types.Map    `tfsdk:"labels"`
	DeleteProtection types.Bool   `tfsdk:"delete_protection"`
	IPAddress        types.String `tfsdk:"ip_address"`
}

func newFloatingIPResource() resource.Resource { return &floatingIPResource{base{name: "floating_ip"}} }

func bareIP(s string) string {
	ip, _, _ := strings.Cut(s, "/")
	return ip
}

func (m *floatingIPModel) read(f *nebla.FloatingIP) {
	m.ID, m.Name, m.Type = types.Int64Value(f.ID), types.StringValue(f.Name), types.StringValue(string(f.Type))
	m.Location = keepRef(m.Location, f.Location.ID, f.Location.Name)
	m.ServerID = types.Int64PointerValue(f.Server)
	m.Description, m.IPAddress = types.StringValue(f.Description), types.StringValue(bareIP(f.IP))
	m.Labels = labelState(m.Labels, f.Labels)
	m.DeleteProtection = types.BoolValue(f.Protection.Delete)
}

func (r *floatingIPResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A public address that can move between running servers. The operating system inside the server also has to be told about it; " +
			"new servers are not configured automatically when the address moves. See the [floating IP guide](https://nebla.dev/docs/floating-ips).",
		Attributes: map[string]schema.Attribute{
			"id":                idAttribute(),
			"name":              generatedNameAttribute(),
			"type":              ipTypeAttribute(),
			"location":          locationAttribute(false, "Location name or ID. Can be left out when `server_id` is set."),
			"server_id":         schema.Int64Attribute{Optional: true, MarkdownDescription: "ID of the server the address is assigned to. Unassigned when left out."},
			"description":       descriptionAttribute(),
			"labels":            labelsAttribute(),
			"delete_protection": protectionAttribute("address"),
			"ip_address":        computedString("The address."),
		},
	}
}

func (r *floatingIPResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m floatingIPModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if m.Location.IsNull() && m.ServerID.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("location"), "Missing location", "Set location or server_id.")
	}
}

func (r *floatingIPResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var m floatingIPModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	labels := labelMap(ctx, m.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	res, err := retryBusy(ctx, r.c, func() (nebla.FloatingIPCreateResult, error) {
		return r.c.FloatingIPs.Create(ctx, nebla.FloatingIPCreateOpts{Name: m.Name.ValueString(), Description: m.Description.ValueString(),
			Labels: labels, Type: nebla.IPType(m.Type.ValueString()), Location: m.Location.ValueString(), Server: idRef(m.ServerID),
			Protection: protect(m.DeleteProtection)})
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot create floating IP", err.Error())
		return
	}
	m.read(&res.FloatingIP)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if res.Action != nil {
		if err := r.c.wait(ctx, *res.Action); err != nil {
			resp.Diagnostics.AddError("Cannot assign floating IP", err.Error())
		}
	}
}

func (r *floatingIPResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m floatingIPModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	f, err := r.c.FloatingIPs.Get(ctx, m.ID.ValueInt64())
	if isNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read floating IP", err.Error())
		return
	}
	m.read(f)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *floatingIPResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var m floatingIPModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	labels := labelMap(ctx, m.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := m.ID.ValueInt64()
	f, err := retryBusy(ctx, r.c, func() (*nebla.FloatingIP, error) {
		return r.c.FloatingIPs.Update(ctx, id, nebla.FloatingIPUpdateOpts{Name: m.Name.ValueStringPointer(),
			Description: m.Description.ValueStringPointer(), Labels: &labels, Protection: protect(m.DeleteProtection)})
	})
	if err == nil && !types.Int64PointerValue(f.Server).Equal(m.ServerID) {
		err = r.c.act(ctx, func() (*nebla.Action, error) {
			if m.ServerID.IsNull() {
				return r.c.FloatingIPs.Unassign(ctx, id)
			}
			return r.c.FloatingIPs.Assign(ctx, id, nebla.FloatingIPAssignOpts{Server: idRef(m.ServerID)})
		})
		if err == nil {
			f, err = r.c.FloatingIPs.Get(ctx, id)
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot update floating IP", err.Error())
		return
	}
	m.read(f)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *floatingIPResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var m floatingIPModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.c.remove(ctx, func() (*nebla.Action, error) { return r.c.FloatingIPs.Delete(ctx, m.ID.ValueInt64()) })
	if err != nil {
		resp.Diagnostics.AddError("Cannot delete floating IP", err.Error())
	}
}

func (r *floatingIPResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByRef(ctx, req, resp, func(ctx context.Context, name string) (int64, error) {
		v, err := r.c.FloatingIPs.GetByName(ctx, name)
		if err != nil {
			return 0, err
		}
		return v.ID, nil
	})
}
