// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

type snapshotResource struct{ base }

type snapshotModel struct {
	ID               types.Int64  `tfsdk:"id"`
	Name             types.String `tfsdk:"name"`
	ServerID         types.Int64  `tfsdk:"server_id"`
	ForceStop        types.Bool   `tfsdk:"force_stop"`
	URL              types.String `tfsdk:"url"`
	Format           types.String `tfsdk:"format"`
	Checksum         types.String `tfsdk:"checksum"`
	OSFlavor         types.String `tfsdk:"os_flavor"`
	OSVersion        types.String `tfsdk:"os_version"`
	Location         types.String `tfsdk:"location"`
	Description      types.String `tfsdk:"description"`
	Labels           types.Map    `tfsdk:"labels"`
	DeleteProtection types.Bool   `tfsdk:"delete_protection"`
	Size             types.Int64  `tfsdk:"size"`
}

func newSnapshotResource() resource.Resource { return &snapshotResource{base{name: "snapshot"}} }

func (m *snapshotModel) read(s *nebla.Snapshot) {
	m.ID, m.Name, m.Size = types.Int64Value(s.ID), types.StringValue(s.Name), types.Int64Value(int64(s.Size))
	// The API forgets the server once it is deleted; the snapshot is still from it.
	if s.Server != nil {
		m.ServerID = types.Int64Value(*s.Server)
	}
	m.Location = keepRef(m.Location, s.Location.ID, s.Location.Name)
	m.Description, m.Labels = types.StringValue(s.Description), labelState(m.Labels, s.Labels)
	m.DeleteProtection = types.BoolValue(s.Protection.Delete)
}

func (r *snapshotResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A saved copy of a server's boot disk, or a disk image imported from a URL. Servers can be created from it with `snapshot`.",
		Attributes: map[string]schema.Attribute{
			"id":   idAttribute(),
			"name": generatedNameAttribute(),
			"server_id": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "ID of the server to copy. The server is shut down for the copy and started again. Give this or `url`. Changing it replaces the snapshot.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplaceIf(
					func(ctx context.Context, req planmodifier.Int64Request, resp *int64planmodifier.RequiresReplaceIfFuncResponse) {
						resp.RequiresReplace = !req.StateValue.IsNull() || !wasImported(ctx, req.Private)
					}, replaceText, replaceText)},
			},
			"force_stop": schema.BoolAttribute{Optional: true, MarkdownDescription: "Power the server off if it does not shut down in time. Only used when the snapshot is taken."},
			"url": schema.StringAttribute{Optional: true, PlanModifiers: []planmodifier.String{replaceString()},
				MarkdownDescription: "The http(s) address of a disk image to import. Give this or `server_id`. " + replaceText + " " + importedText},
			"format": schema.StringAttribute{Optional: true, PlanModifiers: []planmodifier.String{replaceString()},
				Validators:          []validator.String{stringvalidator.OneOf("qcow2", "raw", "vmdk"), stringvalidator.AlsoRequires(path.MatchRoot("url"))},
				MarkdownDescription: "Image format: `qcow2`, `raw` or `vmdk`. Read from the end of the URL when left out. " + replaceText},
			"checksum": schema.StringAttribute{Optional: true, PlanModifiers: []planmodifier.String{replaceString()},
				Validators:          []validator.String{stringvalidator.AlsoRequires(path.MatchRoot("url"))},
				MarkdownDescription: "Expected checksum, `sha256:<hex>` or `sha512:<hex>`. " + replaceText},
			"os_flavor": schema.StringAttribute{Optional: true, PlanModifiers: []planmodifier.String{replaceString()},
				Validators:          []validator.String{stringvalidator.AlsoRequires(path.MatchRoot("url"))},
				MarkdownDescription: "Operating system in an imported image, such as `debian`. " + replaceText},
			"os_version": schema.StringAttribute{Optional: true, PlanModifiers: []planmodifier.String{replaceString()},
				Validators:          []validator.String{stringvalidator.AlsoRequires(path.MatchRoot("url"))},
				MarkdownDescription: "Operating system version in an imported image. " + replaceText},
			"location":          locationAttribute(false, "Location name or ID. Required with `url`; otherwise it is the server's location."),
			"description":       descriptionAttribute(),
			"labels":            labelsAttribute(),
			"delete_protection": protectionAttribute("snapshot"),
			"size": schema.Int64Attribute{Computed: true, MarkdownDescription: "Disk size in GB.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
		},
	}
}

func (r *snapshotResource) ConfigValidators(context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{
		resourcevalidator.ExactlyOneOf(path.MatchRoot("server_id"), path.MatchRoot("url")),
		resourcevalidator.Conflicting(path.MatchRoot("server_id"), path.MatchRoot("location")),
	}
}

func (r *snapshotResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m snapshotModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if !m.URL.IsNull() && m.Location.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("location"), "Missing location", "Set location to import an image from a URL.")
	}
}

func (r *snapshotResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	ctx, cancel := context.WithTimeout(ctx, 3*operationTimeout)
	defer cancel()
	var m snapshotModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	labels := labelMap(ctx, m.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	res, err := retryBusy(ctx, r.c, func() (nebla.SnapshotCreateResult, error) {
		if !m.URL.IsNull() {
			return r.c.Snapshots.Import(ctx, nebla.SnapshotImportOpts{URL: m.URL.ValueString(), Location: m.Location.ValueString(),
				Name: m.Name.ValueString(), Format: m.Format.ValueString(), Checksum: m.Checksum.ValueString(),
				OSFlavor: m.OSFlavor.ValueString(), OSVersion: m.OSVersion.ValueString(),
				Description: m.Description.ValueString(), Labels: labels, Protection: protect(m.DeleteProtection)})
		}
		return r.c.Snapshots.Create(ctx, nebla.SnapshotCreateOpts{Server: idRef(m.ServerID), Name: m.Name.ValueString(),
			Description: m.Description.ValueString(), Labels: labels, ForceStop: m.ForceStop.ValueBool(), Protection: protect(m.DeleteProtection)})
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot create snapshot", err.Error())
		return
	}
	m.read(&res.Snapshot)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if err := r.c.wait(ctx, res.Action); err != nil {
		resp.Diagnostics.AddError("Cannot create snapshot", err.Error())
		return
	}
	s, err := r.c.Snapshots.Get(ctx, res.Snapshot.ID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read snapshot", err.Error())
		return
	}
	m.read(s)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snapshotResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m snapshotModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.c.Snapshots.Get(ctx, m.ID.ValueInt64())
	if isNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read snapshot", err.Error())
		return
	}
	m.read(s)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snapshotResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m snapshotModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	labels := labelMap(ctx, m.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := retryBusy(ctx, r.c, func() (*nebla.Snapshot, error) {
		return r.c.Snapshots.Update(ctx, m.ID.ValueInt64(), nebla.SnapshotUpdateOpts{Name: m.Name.ValueStringPointer(),
			Description: m.Description.ValueStringPointer(), Labels: &labels, Protection: protect(m.DeleteProtection)})
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot update snapshot", err.Error())
		return
	}
	m.read(s)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snapshotResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var m snapshotModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.c.remove(ctx, func() (*nebla.Action, error) { return r.c.Snapshots.Delete(ctx, m.ID.ValueInt64()) })
	if err != nil {
		resp.Diagnostics.AddError("Cannot delete snapshot", err.Error())
	}
}

func (r *snapshotResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByRef(ctx, req, resp, func(ctx context.Context, name string) (int64, error) {
		v, err := r.c.Snapshots.GetByName(ctx, name)
		if err != nil {
			return 0, err
		}
		return v.ID, nil
	})
	markImported(ctx, resp)
}
