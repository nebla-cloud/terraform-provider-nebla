// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

type serverResource struct{ base }

type serverModel struct {
	ID                types.Int64          `tfsdk:"id"`
	Name              types.String         `tfsdk:"name"`
	ServerType        types.String         `tfsdk:"server_type"`
	UpgradeDisk       types.Bool           `tfsdk:"upgrade_disk"`
	Image             types.String         `tfsdk:"image"`
	Snapshot          types.String         `tfsdk:"snapshot"`
	Location          types.String         `tfsdk:"location"`
	SSHKeys           types.List           `tfsdk:"ssh_keys"`
	UserData          types.String         `tfsdk:"user_data"`
	IPv4Enabled       types.Bool           `tfsdk:"ipv4_enabled"`
	IPv4PrimaryIPID   types.Int64          `tfsdk:"ipv4_primary_ip_id"`
	IPv4Address       types.String         `tfsdk:"ipv4_address"`
	IPv6Enabled       types.Bool           `tfsdk:"ipv6_enabled"`
	IPv6PrimaryIPID   types.Int64          `tfsdk:"ipv6_primary_ip_id"`
	IPv6Address       types.String         `tfsdk:"ipv6_address"`
	Networks          []serverNetworkModel `tfsdk:"networks"`
	FirewallIDs       types.Set            `tfsdk:"firewall_ids"`
	Labels            types.Map            `tfsdk:"labels"`
	Backups           *serverBackupsModel  `tfsdk:"backups"`
	DeleteProtection  types.Bool           `tfsdk:"delete_protection"`
	RebuildProtection types.Bool           `tfsdk:"rebuild_protection"`
	ForceStop         types.Bool           `tfsdk:"force_stop"`
	Cores             types.Int64          `tfsdk:"cores"`
	MemoryMB          types.Int64          `tfsdk:"memory_mb"`
	DiskGB            types.Int64          `tfsdk:"disk_gb"`
	Status            types.String         `tfsdk:"status"`
	RootPassword      types.String         `tfsdk:"root_password"`
}

type serverNetworkModel struct {
	NetworkID types.Int64  `tfsdk:"network_id"`
	IP        types.String `tfsdk:"ip"`
}

type serverBackupsModel struct {
	Keep types.Int64 `tfsdk:"keep"`
}

func newServerResource() resource.Resource { return &serverResource{base{name: "server"}} }

func ipState(ip *nebla.ServerIP) (types.Bool, types.Int64, types.String) {
	if ip == nil {
		return types.BoolValue(false), types.Int64Null(), types.StringNull()
	}
	return types.BoolValue(true), types.Int64Value(ip.ID), types.StringValue(ip.IP)
}

func directFirewalls(s *nebla.Server) []int64 {
	var ids []int64
	for _, f := range s.Firewalls {
		if f.Via == "direct" {
			ids = append(ids, f.ID)
		}
	}
	return ids
}

// networkState keeps the order the user wrote and puts networks joined elsewhere last.
func networkState(prior []serverNetworkModel, live []nebla.ServerPrivateNet) []serverNetworkModel {
	out := make([]serverNetworkModel, 0, len(live))
	for _, p := range prior {
		if i := slices.IndexFunc(live, func(n nebla.ServerPrivateNet) bool { return n.Network == p.NetworkID.ValueInt64() }); i >= 0 {
			out = append(out, serverNetworkModel{NetworkID: p.NetworkID, IP: types.StringValue(live[i].IP)})
		}
	}
	for _, n := range live {
		if !slices.ContainsFunc(prior, func(p serverNetworkModel) bool { return n.Network == p.NetworkID.ValueInt64() }) {
			out = append(out, serverNetworkModel{NetworkID: types.Int64Value(n.Network), IP: types.StringValue(n.IP)})
		}
	}
	return out
}

func (m *serverModel) read(s *nebla.Server) {
	m.ID, m.Name, m.Status = types.Int64Value(s.ID), types.StringValue(s.Name), types.StringValue(string(s.Status))
	m.ServerType = keepRef(m.ServerType, s.ServerType.ID, s.ServerType.Name)
	m.Location = keepRef(m.Location, s.Location.ID, s.Location.Name)
	// The API forgets a deleted snapshot, so the source is only filled in, never cleared.
	switch {
	case s.Snapshot != nil && m.Image.IsNull():
		m.Snapshot = keepRef(m.Snapshot, s.Snapshot.ID, s.Snapshot.Name)
	case s.Image != nil && m.Snapshot.IsNull():
		m.Image = keepRef(m.Image, s.Image.ID, s.Image.Name)
	}
	m.IPv4Enabled, m.IPv4PrimaryIPID, m.IPv4Address = ipState(s.PublicNet.IPv4)
	m.IPv6Enabled, m.IPv6PrimaryIPID, m.IPv6Address = ipState(s.PublicNet.IPv6)
	if m.Networks != nil {
		m.Networks = networkState(m.Networks, s.PrivateNet)
	}
	if !m.FirewallIDs.IsNull() {
		m.FirewallIDs = int64Set(directFirewalls(s))
	}
	m.Labels = labelState(m.Labels, s.Labels)
	m.Backups = nil
	if s.Backups.Enabled {
		m.Backups = &serverBackupsModel{Keep: types.Int64Value(int64(s.Backups.Keep))}
	}
	m.DeleteProtection, m.RebuildProtection = types.BoolValue(s.Protection.Delete), types.BoolValue(s.Protection.Rebuild)
	m.Cores, m.MemoryMB, m.DiskGB = types.Int64Value(int64(s.ServerType.Cores)), types.Int64Value(int64(s.ServerType.MemoryMB)), types.Int64Value(int64(s.DiskGB))
}

func (r *serverResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	stops := " Changing it stops the server and starts it again."
	family := func(f, def string) (schema.BoolAttribute, schema.Int64Attribute, schema.StringAttribute) {
		return schema.BoolAttribute{Optional: true, Computed: true, MarkdownDescription: "Give the server a public " + f + " address. Defaults to `" + def + "` for a new server." + stops},
			schema.Int64Attribute{Optional: true, Computed: true, MarkdownDescription: "ID of the `nebla_primary_ip` to use as the " + f + " address. A new one is made when left out." + stops},
			schema.StringAttribute{Computed: true, MarkdownDescription: "The public " + f + " address."}
	}
	v4on, v4id, v4 := family("IPv4", "true")
	v6on, v6id, v6 := family("IPv6", "false")
	resp.Schema = schema.Schema{
		MarkdownDescription: "A virtual machine.",
		Attributes: map[string]schema.Attribute{
			"id":          idAttribute(),
			"name":        nameAttribute(),
			"server_type": schema.StringAttribute{Required: true, MarkdownDescription: "Server type name or ID." + stops},
			"upgrade_disk": schema.BoolAttribute{Optional: true,
				MarkdownDescription: "Grow the disk to the server type's size when the type changes. A disk can't shrink again, so the server can't go back to a type with a smaller disk while this is on. Defaults to `false`."},
			"image": schema.StringAttribute{Optional: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				MarkdownDescription: "Image name or ID. Give this or `snapshot`. Changing it replaces the server."},
			"snapshot": schema.StringAttribute{Optional: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				MarkdownDescription: "Snapshot name or ID to create the server from. Give this or `image`. Changing it replaces the server."},
			"location": locationAttribute(false, "Location name or ID. Required with `image`; defaults to the snapshot's location."),
			"ssh_keys": schema.ListAttribute{Optional: true, ElementType: types.StringType, PlanModifiers: []planmodifier.List{replaceList()},
				MarkdownDescription: "Names or IDs of the project's SSH keys to log in with. " + replaceText + " " + importedText},
			"user_data": schema.StringAttribute{Optional: true, PlanModifiers: []planmodifier.String{replaceString()},
				MarkdownDescription: "Cloud-init user data, at most 32 KiB. It is stored in the state as plain text. " + replaceText + " " + importedText},
			"ipv4_enabled": v4on, "ipv4_primary_ip_id": v4id, "ipv4_address": v4,
			"ipv6_enabled": v6on, "ipv6_primary_ip_id": v6id, "ipv6_address": v6,
			"networks": schema.ListNestedAttribute{Optional: true, Validators: []validator.List{listvalidator.SizeAtMost(3)},
				MarkdownDescription: "Private networks to join, at most 3. New servers set the addresses up on their own; on a running server see the [private network guide](https://nebla.dev/docs/networks). Not managed when left out; removing it later undoes what it attached.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"network_id": schema.Int64Attribute{Required: true, MarkdownDescription: "ID of the network."},
					"ip":         schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "Address on the network. The lowest free one when left out."},
				}}},
			"firewall_ids": schema.SetAttribute{Optional: true, ElementType: types.Int64Type,
				MarkdownDescription: "IDs of the firewalls applied directly to this server; a new server boots with their rules in place. Not managed when left out; removing it later undoes what it attached."},
			"labels": labelsAttribute(),
			"backups": schema.SingleNestedAttribute{Optional: true, MarkdownDescription: "Turns on automatic backups. They are off when left out.",
				Attributes: map[string]schema.Attribute{
					"keep": schema.Int64Attribute{Required: true, MarkdownDescription: "Backups to keep, 1 to 14.", Validators: []validator.Int64{int64validator.Between(1, 14)}},
				}},
			"delete_protection":  protectionAttribute("server"),
			"rebuild_protection": protectionAttribute("server"),
			"force_stop": schema.BoolAttribute{Optional: true,
				MarkdownDescription: "When a change needs the server stopped and it does not shut down in time, power it off. Data that is not written yet can be lost. Defaults to `false`."},
			"cores":     schema.Int64Attribute{Computed: true, MarkdownDescription: "CPU cores."},
			"memory_mb": schema.Int64Attribute{Computed: true, MarkdownDescription: "Memory in MB."},
			"disk_gb":   schema.Int64Attribute{Computed: true, MarkdownDescription: "Disk size in GB."},
			"status":    schema.StringAttribute{Computed: true, MarkdownDescription: "Status, such as `running` or `off`."},
			"root_password": schema.StringAttribute{Computed: true, Sensitive: true,
				MarkdownDescription: "The first root password, made when the server has neither `ssh_keys` nor its own login in `user_data`. It works over SSH and must be changed at first login; later changes don't show here. It is stored in the state as plain text. Empty after an import, and with a panel too old to make one."},
		},
	}
	rebuild := protectionAttribute("server")
	rebuild.MarkdownDescription = "Refuse to rebuild the server or restore a backup over it. It does not stop Terraform from replacing the server; use `delete_protection` for that. Defaults to `false`."
	resp.Schema.Attributes["rebuild_protection"] = rebuild
}

func (r *serverResource) ConfigValidators(context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{resourcevalidator.ExactlyOneOf(path.MatchRoot("image"), path.MatchRoot("snapshot"))}
}

// serverNet is the part of the model one address family uses.
type serverNet struct {
	family  nebla.IPType
	enabled *types.Bool
	id      *types.Int64
	addr    *types.String
}

func (m *serverModel) nets() [2]serverNet {
	return [2]serverNet{
		{nebla.IPTypeIPv4, &m.IPv4Enabled, &m.IPv4PrimaryIPID, &m.IPv4Address},
		{nebla.IPTypeIPv6, &m.IPv6Enabled, &m.IPv6PrimaryIPID, &m.IPv6Address},
	}
}

func (r *serverResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	get := func(name string, v any) { resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(name), v)...) }
	var image, location types.String
	get("image", &image)
	get("location", &location)
	if !image.IsNull() && location.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("location"), "Missing location", "Set location when you use image.")
	}
	for _, f := range []string{"ipv4", "ipv6"} {
		var on types.Bool
		var id types.Int64
		get(f+"_enabled", &on)
		get(f+"_primary_ip_id", &id)
		if !on.IsNull() && !on.IsUnknown() && !on.ValueBool() && !id.IsNull() {
			resp.Diagnostics.AddAttributeError(path.Root(f+"_primary_ip_id"), "Conflicting settings", "Remove "+f+"_primary_ip_id or set "+f+"_enabled to true.")
		}
	}
}

// planNet works out one family's address from what the user set and what the server has; have is nil for a new server.
func planNet(cfg, plan serverNet, have *serverNet, def bool) {
	if cfg.enabled.IsUnknown() {
		return
	}
	on := !cfg.id.IsNull() || def
	if have != nil && cfg.id.IsNull() {
		on = have.enabled.ValueBool()
	}
	if !cfg.enabled.IsNull() {
		on = cfg.enabled.ValueBool()
	}
	*plan.enabled = types.BoolValue(on)
	switch {
	case !on:
		*plan.id, *plan.addr = types.Int64Null(), types.StringNull()
	case have != nil && have.enabled.ValueBool() && (cfg.id.IsNull() || cfg.id.Equal(*have.id)):
		*plan.id, *plan.addr = *have.id, *have.addr
	case !cfg.id.IsNull():
		*plan.id, *plan.addr = *cfg.id, types.StringUnknown()
	default:
		*plan.id, *plan.addr = types.Int64Unknown(), types.StringUnknown()
	}
}

func (r *serverResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	set := func(name string, v any) { resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(name), v)...) }
	planGet := func(name string, v any) { resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root(name), v)...) }

	var cfg, plan, old serverModel
	load := func(src interface {
		GetAttribute(context.Context, path.Path, any) diag.Diagnostics
	}, m *serverModel) {
		for _, n := range m.nets() {
			f := string(n.family)
			resp.Diagnostics.Append(src.GetAttribute(ctx, path.Root(f+"_enabled"), n.enabled)...)
			resp.Diagnostics.Append(src.GetAttribute(ctx, path.Root(f+"_primary_ip_id"), n.id)...)
			resp.Diagnostics.Append(src.GetAttribute(ctx, path.Root(f+"_address"), n.addr)...)
		}
	}
	load(req.Config, &cfg)
	load(req.Plan, &plan)
	create := req.State.Raw.IsNull()
	if !create {
		resp.Diagnostics.Append(req.State.Get(ctx, &old)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	cfgN, planN, oldN := cfg.nets(), plan.nets(), old.nets()
	restart := false
	for i := range planN {
		var have *serverNet
		if !create {
			have = &oldN[i]
		}
		planNet(cfgN[i], planN[i], have, planN[i].family == nebla.IPTypeIPv4)
		f := string(planN[i].family)
		set(f+"_enabled", *planN[i].enabled)
		set(f+"_primary_ip_id", *planN[i].id)
		set(f+"_address", *planN[i].addr)
		restart = restart || !create && (!planN[i].enabled.Equal(*oldN[i].enabled) || !planN[i].id.Equal(*oldN[i].id))
	}
	if create {
		return
	}

	// Only a new server gets a password.
	set("root_password", old.RootPassword)
	planGet("server_type", &plan.ServerType)
	planGet("upgrade_disk", &plan.UpgradeDisk)
	resize := !plan.ServerType.Equal(old.ServerType)
	if !resize {
		set("cores", old.Cores)
		set("memory_mb", old.MemoryMB)
	}
	if !resize && plan.UpgradeDisk.ValueBool() == old.UpgradeDisk.ValueBool() {
		set("disk_gb", old.DiskGB)
	} else if plan.UpgradeDisk.ValueBool() {
		resize = true
	}
	r.planNetworks(ctx, req, resp, old.Networks)

	if len(resp.RequiresReplace) > 0 {
		return
	}
	if (resize || restart) && old.Status.ValueString() == string(nebla.ServerStatusRunning) {
		resp.Diagnostics.AddWarning("Server "+old.Name.ValueString()+" will be stopped",
			"Changing the server type or a public address stops the server, applies the change and starts it again.")
	}
	if wasImported(ctx, req.Private) {
		var keys types.List
		var data types.String
		planGet("ssh_keys", &keys)
		planGet("user_data", &data)
		if old.SSHKeys.IsNull() && !keys.IsNull() || old.UserData.IsNull() && !data.IsNull() {
			resp.Diagnostics.AddWarning("Recording settings of the imported server "+old.Name.ValueString(),
				"The panel does not report ssh_keys and user_data, so these values are saved in the state without checking or changing the server.")
		}
	}
}

// planNetworks shows the address a server already has on a network instead of "known after apply".
func (r *serverResource) planNetworks(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse, old []serverNetworkModel) {
	var list types.List
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("networks"), &list)...)
	if resp.Diagnostics.HasError() || list.IsNull() || list.IsUnknown() {
		return
	}
	for i := range list.Elements() {
		at := path.Root("networks").AtListIndex(i)
		var n serverNetworkModel
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, at.AtName("network_id"), &n.NetworkID)...)
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, at.AtName("ip"), &n.IP)...)
		if !n.IP.IsUnknown() || n.NetworkID.IsUnknown() {
			continue
		}
		// An address set in the config but not known yet stays unknown.
		var cfg types.String
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, at.AtName("ip"), &cfg)...)
		if !cfg.IsNull() {
			continue
		}
		for _, o := range old {
			if o.NetworkID.Equal(n.NetworkID) {
				resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, at.AtName("ip"), o.IP)...)
			}
		}
	}
}

func ipChoice(n serverNet) *nebla.PublicIPChoice {
	switch {
	case !n.enabled.IsUnknown() && !n.enabled.IsNull() && !n.enabled.ValueBool():
		return nebla.NoPublicIP()
	case idRef(*n.id) != "":
		return nebla.UsePrimaryIP(idRef(*n.id))
	case n.enabled.ValueBool():
		return nebla.NewPublicIP()
	}
	return nil
}

func (r *serverResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var m serverModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	nets := m.nets()
	opts := nebla.ServerCreateOpts{
		Name: m.Name.ValueString(), ServerType: m.ServerType.ValueString(), Image: m.Image.ValueString(), Snapshot: m.Snapshot.ValueString(),
		Location: m.Location.ValueString(), UserData: m.UserData.ValueString(), Labels: labelMap(ctx, m.Labels, &resp.Diagnostics),
		PublicIPv4: ipChoice(nets[0]), PublicIPv6: ipChoice(nets[1]), Firewalls: int64s(ctx, m.FirewallIDs, &resp.Diagnostics),
		Protection: &nebla.ServerProtectionOpts{Delete: nebla.Ptr(m.DeleteProtection.ValueBool()), Rebuild: nebla.Ptr(m.RebuildProtection.ValueBool())},
	}
	if !m.SSHKeys.IsNull() {
		resp.Diagnostics.Append(m.SSHKeys.ElementsAs(ctx, &opts.SSHKeys, false)...)
	}
	for _, n := range m.Networks {
		opts.Networks = append(opts.Networks, nebla.ServerNetworkOpts{Network: idRef(n.NetworkID), IP: n.IP.ValueString()})
	}
	if m.Backups != nil {
		opts.Backups = &nebla.BackupSettings{Enabled: true, Keep: int(m.Backups.Keep.ValueInt64())}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	res, err := retryBusy(ctx, r.c, func() (nebla.ServerCreateResult, error) { return r.c.Servers.Create(ctx, opts) })
	if err != nil {
		resp.Diagnostics.AddError("Cannot create server", err.Error())
		return
	}
	m.RootPassword = types.StringPointerValue(res.RootPassword)
	m.read(&res.Server)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if err := r.c.wait(ctx, append([]nebla.Action{res.Action}, res.NextActions...)...); err != nil {
		resp.Diagnostics.AddError("Cannot create server", err.Error())
		return
	}
	s, err := r.c.Servers.Get(ctx, res.Server.ID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read server", err.Error())
		return
	}
	m.read(s)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *serverResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m serverModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.c.Servers.Get(ctx, m.ID.ValueInt64())
	if isNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read server", err.Error())
		return
	}
	m.read(s)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *serverResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var m, old serverModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &old)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.update(ctx, &m, &old, &resp.Diagnostics)
	if err != nil {
		resp.Diagnostics.AddError("Cannot update server", err.Error())
		return
	}
	if resp.Diagnostics.HasError() {
		return
	}
	m.read(s)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *serverResource) update(ctx context.Context, m, old *serverModel, diags *diag.Diagnostics) (*nebla.Server, error) {
	id := m.ID.ValueInt64()
	s, err := r.updateSettings(ctx, m, old, diags)
	if err != nil {
		return nil, err
	}
	if err := r.updateFirewalls(ctx, m, old, s, diags); err != nil {
		return nil, err
	}
	if err := r.updateNetworks(ctx, m, old, s); err != nil {
		return nil, err
	}
	resize := !refMatches(m.ServerType, s.ServerType.ID, s.ServerType.Name) || m.UpgradeDisk.ValueBool() && s.DiskGB < s.ServerType.DiskGB
	var moves []ipMove
	for i, n := range m.nets() {
		live := [2]*nebla.ServerIP{s.PublicNet.IPv4, s.PublicNet.IPv6}[i]
		if mv, ok := moveFor(n, live); ok {
			moves = append(moves, mv)
		}
	}
	if !resize && len(moves) == 0 {
		return r.c.Servers.Get(ctx, id)
	}
	err = r.whileStopped(ctx, id, m.ForceStop.ValueBool(), func() error {
		if resize {
			if err := r.c.act(ctx, func() (*nebla.Action, error) {
				return r.c.Servers.ChangeType(ctx, id, nebla.ServerChangeTypeOpts{ServerType: m.ServerType.ValueString(), UpgradeDisk: m.UpgradeDisk.ValueBool()})
			}); err != nil {
				return fmt.Errorf("change server type: %w", err)
			}
		}
		return r.moveIPs(ctx, m, s, moves, diags)
	})
	if err != nil {
		return nil, err
	}
	return r.c.Servers.Get(ctx, id)
}

// updateSettings sends only what changed, since each part of the call has its own checks.
func (r *serverResource) updateSettings(ctx context.Context, m, old *serverModel, diags *diag.Diagnostics) (*nebla.Server, error) {
	id := m.ID.ValueInt64()
	s, err := r.c.Servers.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	var opts nebla.ServerUpdateOpts
	changed := false
	if m.Name.ValueString() != s.Name {
		opts.Name, changed = m.Name.ValueStringPointer(), true
	}
	if !m.Labels.Equal(old.Labels) {
		labels := labelMap(ctx, m.Labels, diags)
		opts.Labels, changed = &labels, true
	}
	want := nebla.BackupSettings{Keep: s.Backups.Keep}
	if m.Backups != nil {
		want = nebla.BackupSettings{Enabled: true, Keep: int(m.Backups.Keep.ValueInt64())}
	}
	if want.Enabled != s.Backups.Enabled || want.Keep != s.Backups.Keep {
		opts.Backups, changed = &want, true
	}
	if m.DeleteProtection.ValueBool() != s.Protection.Delete || m.RebuildProtection.ValueBool() != s.Protection.Rebuild {
		opts.Protection = &nebla.ServerProtectionOpts{Delete: m.DeleteProtection.ValueBoolPointer(), Rebuild: m.RebuildProtection.ValueBoolPointer()}
		changed = true
	}
	if !changed {
		return s, nil
	}
	return retryBusy(ctx, r.c, func() (*nebla.Server, error) { return r.c.Servers.Update(ctx, id, opts) })
}

func (r *serverResource) updateFirewalls(ctx context.Context, m, old *serverModel, s *nebla.Server, diags *diag.Diagnostics) error {
	add, drop := setChange(!m.FirewallIDs.IsNull(), int64s(ctx, m.FirewallIDs, diags), int64s(ctx, old.FirewallIDs, diags), directFirewalls(s))
	target := []nebla.FirewallResource{nebla.FirewallServer(s.ID)}
	// Add before removing, so the server is never without a firewall in between.
	for _, fw := range add {
		if err := r.c.acts(ctx, func() ([]nebla.Action, error) { return r.c.Firewalls.ApplyToResources(ctx, fw, target) }); err != nil {
			return fmt.Errorf("apply firewall %d: %w", fw, err)
		}
	}
	for _, fw := range drop {
		err := r.c.acts(ctx, func() ([]nebla.Action, error) { return r.c.Firewalls.RemoveFromResources(ctx, fw, target) })
		if err != nil && !isNotFound(err) {
			return fmt.Errorf("remove firewall %d: %w", fw, err)
		}
	}
	return nil
}

func (r *serverResource) updateNetworks(ctx context.Context, m, old *serverModel, s *nebla.Server) error {
	ids := func(ns []serverNetworkModel) []int64 {
		out := make([]int64, len(ns))
		for i, n := range ns {
			out[i] = n.NetworkID.ValueInt64()
		}
		return out
	}
	var live []int64
	for _, n := range s.PrivateNet {
		// A new address on the same network means leaving and joining again.
		i := slices.IndexFunc(m.Networks, func(p serverNetworkModel) bool { return p.NetworkID.ValueInt64() == n.Network })
		if i >= 0 && m.Networks[i].IP.ValueString() != "" && m.Networks[i].IP.ValueString() != n.IP {
			if err := r.detachNetwork(ctx, s.ID, n.Network); err != nil {
				return err
			}
			continue
		}
		live = append(live, n.Network)
	}
	add, drop := setChange(m.Networks != nil, ids(m.Networks), ids(old.Networks), live)
	for _, id := range drop {
		if err := r.detachNetwork(ctx, s.ID, id); err != nil {
			return err
		}
	}
	for _, n := range m.Networks {
		if !slices.Contains(add, n.NetworkID.ValueInt64()) {
			continue
		}
		err := r.c.act(ctx, func() (*nebla.Action, error) {
			a, _, err := r.c.Servers.AttachToNetwork(ctx, s.ID, nebla.ServerAttachNetworkOpts{Network: idRef(n.NetworkID), IP: n.IP.ValueString()})
			return a, err
		})
		if err != nil {
			return fmt.Errorf("join network %d: %w", n.NetworkID.ValueInt64(), err)
		}
	}
	return nil
}

func (r *serverResource) detachNetwork(ctx context.Context, server, network int64) error {
	err := r.c.act(ctx, func() (*nebla.Action, error) {
		a, _, err := r.c.Servers.DetachFromNetwork(ctx, server, nebla.ServerDetachNetworkOpts{Network: idRef(types.Int64Value(network))})
		return a, err
	})
	if err != nil {
		return fmt.Errorf("leave network %d: %w", network, err)
	}
	return nil
}

// ipMove swaps one family's address: from is unassigned when set; to is assigned, or a new address when 0 and on.
type ipMove struct {
	family nebla.IPType
	from   *nebla.ServerIP
	to     int64
	on     bool
}

func moveFor(n serverNet, live *nebla.ServerIP) (ipMove, bool) {
	mv := ipMove{family: n.family, from: live, to: n.id.ValueInt64(), on: n.enabled.ValueBool()}
	switch {
	case !mv.on:
		return mv, live != nil
	case live == nil:
		return mv, true
	}
	return mv, mv.to != 0 && mv.to != live.ID
}

func (r *serverResource) moveIPs(ctx context.Context, m *serverModel, s *nebla.Server, moves []ipMove, diags *diag.Diagnostics) error {
	warned := func(warnings []string) {
		for _, w := range warnings {
			diags.AddWarning("Changing the address of "+s.Name, w)
		}
	}
	for _, mv := range moves {
		if mv.from == nil {
			continue
		}
		err := r.c.act(ctx, func() (*nebla.Action, error) {
			a, w, err := r.c.PrimaryIPs.Unassign(ctx, mv.from.ID)
			warned(w)
			return a, err
		})
		if err != nil {
			return fmt.Errorf("unassign %s: %w", mv.from.IP, err)
		}
		diags.AddWarning("Address "+mv.from.IP+" was kept",
			"It is no longer used by server "+s.Name+" but still belongs to the project and counts toward its quota. Delete the primary IP if you don't need it.")
	}
	for _, mv := range moves {
		if !mv.on {
			continue
		}
		to := mv.to
		if to == 0 {
			auto := true
			p, err := retryBusy(ctx, r.c, func() (*nebla.PrimaryIP, error) {
				return r.c.PrimaryIPs.Create(ctx, nebla.PrimaryIPCreateOpts{Type: mv.family, Location: idRef(types.Int64Value(s.Location.ID)), AutoDelete: &auto})
			})
			if err != nil {
				return fmt.Errorf("create %s address: %w", mv.family, err)
			}
			to = p.ID
		}
		err := r.c.act(ctx, func() (*nebla.Action, error) {
			a, w, err := r.c.PrimaryIPs.Assign(ctx, to, nebla.PrimaryIPAssignOpts{Server: idRef(m.ID)})
			warned(w)
			return a, err
		})
		if err != nil {
			return fmt.Errorf("assign primary IP %d: %w", to, err)
		}
	}
	return nil
}

// whileStopped runs fn with the server off and starts it again if it was running, even when fn fails.
func (r *serverResource) whileStopped(ctx context.Context, id int64, force bool, fn func() error) (err error) {
	s, err := r.c.Servers.Get(ctx, id)
	if err != nil {
		return err
	}
	if s.Status != nebla.ServerStatusOff {
		if err := r.stop(ctx, id, force); err != nil {
			return err
		}
		defer func() {
			if e := r.c.act(ctx, func() (*nebla.Action, error) { return r.c.Servers.PowerOn(ctx, id) }); e != nil {
				err = errors.Join(err, fmt.Errorf("start the server again: %w", e))
			}
		}()
	}
	return fn()
}

func (r *serverResource) stop(ctx context.Context, id int64, force bool) error {
	var err error
	// A guest that is still booting ignores the first request, and is up by the time that one gives up.
	for range 2 {
		if err = r.c.act(ctx, func() (*nebla.Action, error) { return r.c.Servers.Shutdown(ctx, id) }); ctx.Err() != nil {
			return err
		}
		s, gerr := r.c.Servers.Get(ctx, id)
		if gerr != nil {
			return gerr
		}
		if s.Status == nebla.ServerStatusOff {
			return nil
		}
		if err == nil {
			err = fmt.Errorf("the server is still %s", s.Status)
		}
	}
	if !force {
		return fmt.Errorf("the server did not shut down: %w. Shut it down yourself, or set force_stop = true to power it off", err)
	}
	if err := r.c.act(ctx, func() (*nebla.Action, error) { return r.c.Servers.PowerOff(ctx, id) }); err != nil {
		return fmt.Errorf("power off: %w", err)
	}
	return nil
}

func (r *serverResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var id types.Int64
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.c.remove(ctx, func() (*nebla.Action, error) { return r.c.Servers.Delete(ctx, id.ValueInt64()) })
	if err != nil {
		resp.Diagnostics.AddError("Cannot delete server", err.Error())
	}
}

func (r *serverResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByRef(ctx, req, resp, func(ctx context.Context, name string) (int64, error) {
		v, err := r.c.Servers.GetByName(ctx, name)
		if err != nil {
			return 0, err
		}
		return v.ID, nil
	})
	markImported(ctx, resp)
}
