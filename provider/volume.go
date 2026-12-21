// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

type volumeResource struct{ base }

type volumeModel struct {
	ID               types.Int64  `tfsdk:"id"`
	Name             types.String `tfsdk:"name"`
	Size             types.Int64  `tfsdk:"size"`
	Location         types.String `tfsdk:"location"`
	ServerID         types.Int64  `tfsdk:"server_id"`
	Labels           types.Map    `tfsdk:"labels"`
	DeleteProtection types.Bool   `tfsdk:"delete_protection"`
	LinuxDevice      types.String `tfsdk:"linux_device"`
}

func newVolumeResource() resource.Resource { return &volumeResource{base{name: "volume"}} }

func (m *volumeModel) read(v *nebla.Volume) {
	m.ID, m.Name, m.Size = types.Int64Value(v.ID), types.StringValue(v.Name), types.Int64Value(int64(v.Size))
	m.Location = keepRef(m.Location, v.Location.ID, v.Location.Name)
	m.ServerID = types.Int64PointerValue(v.Server)
	m.Labels = labelState(m.Labels, v.Labels)
	m.DeleteProtection, m.LinuxDevice = types.BoolValue(v.Protection.Delete), types.StringValue(v.LinuxDevice)
}

func (r *volumeResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Extra disk space for a server. It keeps its data when it is detached or its server is replaced. " +
			"Unmount it inside the server before you detach or move it.",
		Attributes: map[string]schema.Attribute{
			"id":   idAttribute(),
			"name": nameAttribute(),
			"size": schema.Int64Attribute{Required: true, MarkdownDescription: "Size in GB, 10 to 10240. It can only grow.",
				Validators: []validator.Int64{int64validator.Between(10, 10240)}},
			"location":          locationAttribute(false, "Location name or ID. Can be left out when `server_id` is set."),
			"server_id":         schema.Int64Attribute{Optional: true, MarkdownDescription: "ID of the server the volume is attached to. Detached when left out."},
			"labels":            labelsAttribute(),
			"delete_protection": protectionAttribute("volume"),
			"linux_device":      computedString("Stable device path inside a Linux server."),
		},
	}
}

func (r *volumeResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m volumeModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if m.Location.IsNull() && m.ServerID.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("location"), "Missing location", "Set location or server_id.")
	}
}

func (r *volumeResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() || len(resp.RequiresReplace) > 0 {
		return
	}
	var from, to types.Int64
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("size"), &from)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("size"), &to)...)
	if !to.IsUnknown() && to.ValueInt64() < from.ValueInt64() {
		resp.Diagnostics.AddAttributeError(path.Root("size"), "Volumes can only grow",
			fmt.Sprintf("The volume is %d GB and cannot shrink to %d GB. To start over with a smaller volume and lose its data, replace the resource.",
				from.ValueInt64(), to.ValueInt64()))
	}
}

func (r *volumeResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var m volumeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	labels := labelMap(ctx, m.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	res, err := retryBusy(ctx, r.c, func() (nebla.VolumeCreateResult, error) {
		return r.c.Volumes.Create(ctx, nebla.VolumeCreateOpts{Name: m.Name.ValueString(), Size: int(m.Size.ValueInt64()),
			Location: m.Location.ValueString(), Server: idRef(m.ServerID), Labels: labels, Protection: protect(m.DeleteProtection)})
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot create volume", err.Error())
		return
	}
	m.read(&res.Volume)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if err := r.c.wait(ctx, res.Action); err != nil {
		resp.Diagnostics.AddError("Cannot create volume", err.Error())
		return
	}
	v, err := r.c.Volumes.Get(ctx, res.Volume.ID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read volume", err.Error())
		return
	}
	m.read(v)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *volumeResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m volumeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	v, err := r.c.Volumes.Get(ctx, m.ID.ValueInt64())
	if isNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read volume", err.Error())
		return
	}
	m.read(v)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *volumeResource) detach(ctx context.Context, id int64) error {
	err := r.c.act(ctx, func() (*nebla.Action, error) { return r.c.Volumes.Detach(ctx, id) })
	if nebla.IsCode(err, nebla.CodeVolumeNotAttached) {
		return nil
	}
	return err
}

func (r *volumeResource) update(ctx context.Context, m *volumeModel, labels map[string]string) (*nebla.Volume, error) {
	id := m.ID.ValueInt64()
	v, err := retryBusy(ctx, r.c, func() (*nebla.Volume, error) {
		return r.c.Volumes.Update(ctx, id, nebla.VolumeUpdateOpts{Name: m.Name.ValueStringPointer(), Labels: &labels, Protection: protect(m.DeleteProtection)})
	})
	if err != nil {
		return nil, err
	}
	move := !types.Int64PointerValue(v.Server).Equal(m.ServerID)
	if move && v.Server != nil {
		if err := r.detach(ctx, id); err != nil {
			return nil, err
		}
	}
	if size := int(m.Size.ValueInt64()); size != v.Size {
		if err := r.c.act(ctx, func() (*nebla.Action, error) { return r.c.Volumes.Resize(ctx, id, nebla.VolumeResizeOpts{Size: size}) }); err != nil {
			return nil, err
		}
	}
	if move && !m.ServerID.IsNull() {
		if err := r.c.act(ctx, func() (*nebla.Action, error) {
			return r.c.Volumes.Attach(ctx, id, nebla.VolumeAttachOpts{Server: idRef(m.ServerID)})
		}); err != nil {
			return nil, err
		}
	}
	return r.c.Volumes.Get(ctx, id)
}

func (r *volumeResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var m volumeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	labels := labelMap(ctx, m.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	v, err := r.update(ctx, &m, labels)
	if err != nil {
		resp.Diagnostics.AddError("Cannot update volume", err.Error())
		return
	}
	m.read(v)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *volumeResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var m volumeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := m.ID.ValueInt64()
	v, err := r.c.Volumes.Get(ctx, id)
	if isNotFound(err) {
		return
	}
	// A protected volume stays attached: the delete below is refused.
	if err == nil && v.Server != nil && !v.Protection.Delete {
		err = r.detach(ctx, id)
	}
	if err == nil {
		err = r.c.remove(ctx, func() (*nebla.Action, error) { return r.c.Volumes.Delete(ctx, id) })
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot delete volume", err.Error())
	}
}

func (r *volumeResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByRef(ctx, req, resp, func(ctx context.Context, name string) (int64, error) {
		v, err := r.c.Volumes.GetByName(ctx, name)
		if err != nil {
			return 0, err
		}
		return v.ID, nil
	})
}
