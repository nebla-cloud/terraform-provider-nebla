// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

type locationData struct {
	ID              types.Int64  `tfsdk:"id"`
	Name            types.String `tfsdk:"name"`
	Description     types.String `tfsdk:"description"`
	Volumes         types.Bool   `tfsdk:"volumes_available"`
	PrivateNetworks types.Bool   `tfsdk:"private_networks_available"`
	Snapshots       types.Bool   `tfsdk:"snapshots_available"`
	Backups         types.Bool   `tfsdk:"backups_available"`
}

type serverTypeData struct {
	ID          types.Int64  `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	Cores       types.Int64  `tfsdk:"cores"`
	MemoryMB    types.Int64  `tfsdk:"memory_mb"`
	DiskGB      types.Int64  `tfsdk:"disk_gb"`
	Deprecated  types.Bool   `tfsdk:"deprecated"`
	LocationIDs types.Set    `tfsdk:"location_ids"`
}

type imageData struct {
	ID          types.Int64  `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	OSFlavor    types.String `tfsdk:"os_flavor"`
	OSVersion   types.String `tfsdk:"os_version"`
	LocationIDs types.Set    `tfsdk:"location_ids"`
}

type sshKeyData struct {
	ID          types.Int64  `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	PublicKey   types.String `tfsdk:"public_key"`
	Fingerprint types.String `tfsdk:"fingerprint"`
}

type networkData struct {
	ID       types.Int64  `tfsdk:"id"`
	Name     types.String `tfsdk:"name"`
	Location types.String `tfsdk:"location"`
	IPRange  types.String `tfsdk:"ip_range"`
	Labels   types.Map    `tfsdk:"labels"`
}

type serverData struct {
	ID          types.Int64  `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Location    types.String `tfsdk:"location"`
	ServerType  types.String `tfsdk:"server_type"`
	Status      types.String `tfsdk:"status"`
	IPv4Address types.String `tfsdk:"ipv4_address"`
	IPv6Address types.String `tfsdk:"ipv6_address"`
	Labels      types.Map    `tfsdk:"labels"`
}

type snapshotData struct {
	ID       types.Int64  `tfsdk:"id"`
	Name     types.String `tfsdk:"name"`
	Location types.String `tfsdk:"location"`
	Size     types.Int64  `tfsdk:"size"`
	Status   types.String `tfsdk:"status"`
	Labels   types.Map    `tfsdk:"labels"`
}

type primaryIPData struct {
	ID        types.Int64  `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	Type      types.String `tfsdk:"type"`
	Location  types.String `tfsdk:"location"`
	IPAddress types.String `tfsdk:"ip_address"`
	ServerID  types.Int64  `tfsdk:"server_id"`
	Labels    types.Map    `tfsdk:"labels"`
}

func labelData(m map[string]string) types.Map {
	return labelState(types.MapValueMust(types.StringType, nil), m)
}

func locationOf(l *nebla.Location) locationData {
	return locationData{ID: types.Int64Value(l.ID), Name: types.StringValue(l.Name), Description: types.StringValue(l.Description),
		Volumes: types.BoolValue(l.VolumesAvailable), PrivateNetworks: types.BoolValue(l.PrivateNetworksAvailable),
		Snapshots: types.BoolValue(l.SnapshotsAvailable), Backups: types.BoolValue(l.BackupsAvailable)}
}

func serverTypeOf(t *nebla.ServerType) serverTypeData {
	return serverTypeData{ID: types.Int64Value(t.ID), Name: types.StringValue(t.Name), Description: types.StringValue(t.Description),
		Cores: types.Int64Value(int64(t.Cores)), MemoryMB: types.Int64Value(int64(t.MemoryMB)), DiskGB: types.Int64Value(int64(t.DiskGB)),
		Deprecated: types.BoolValue(t.Deprecated), LocationIDs: int64Set(t.Locations)}
}

func imageOf(i *nebla.Image) imageData {
	return imageData{ID: types.Int64Value(i.ID), Name: types.StringValue(i.Name), Description: types.StringValue(i.Description),
		OSFlavor: types.StringValue(i.OSFlavor), OSVersion: types.StringValue(i.OSVersion), LocationIDs: int64Set(i.Locations)}
}

func sshKeyOf(k *nebla.SSHKey) sshKeyData {
	return sshKeyData{ID: types.Int64Value(k.ID), Name: types.StringValue(k.Name), PublicKey: types.StringValue(k.PublicKey), Fingerprint: types.StringValue(k.Fingerprint)}
}

func networkOf(n *nebla.Network) networkData {
	return networkData{ID: types.Int64Value(n.ID), Name: types.StringValue(n.Name), Location: types.StringValue(n.Location.Name),
		IPRange: types.StringValue(n.IPRange), Labels: labelData(n.Labels)}
}

func serverOf(s *nebla.Server) serverData {
	_, _, v4 := ipState(s.PublicNet.IPv4)
	_, _, v6 := ipState(s.PublicNet.IPv6)
	return serverData{ID: types.Int64Value(s.ID), Name: types.StringValue(s.Name), Location: types.StringValue(s.Location.Name),
		ServerType: types.StringValue(s.ServerType.Name), Status: types.StringValue(string(s.Status)), IPv4Address: v4, IPv6Address: v6, Labels: labelData(s.Labels)}
}

func snapshotOf(s *nebla.Snapshot) snapshotData {
	return snapshotData{ID: types.Int64Value(s.ID), Name: types.StringValue(s.Name), Location: types.StringValue(s.Location.Name),
		Size: types.Int64Value(int64(s.Size)), Status: types.StringValue(string(s.Status)), Labels: labelData(s.Labels)}
}

func primaryIPOf(p *nebla.PrimaryIP) primaryIPData {
	d := primaryIPData{ID: types.Int64Value(p.ID), Name: types.StringValue(p.Name), Type: types.StringValue(string(p.Type)),
		Location: types.StringValue(p.Location.Name), IPAddress: types.StringValue(p.IP), Labels: labelData(p.Labels)}
	if p.Server != nil {
		d.ServerID = types.Int64Value(p.Server.ID)
	}
	return d
}

func dsString(text string) schema.Attribute {
	return schema.StringAttribute{Computed: true, MarkdownDescription: text}
}
func dsInt(text string) schema.Attribute {
	return schema.Int64Attribute{Computed: true, MarkdownDescription: text}
}
func dsBool(text string) schema.Attribute {
	return schema.BoolAttribute{Computed: true, MarkdownDescription: text}
}
func dsIDs(text string) schema.Attribute {
	return schema.SetAttribute{Computed: true, ElementType: types.Int64Type, MarkdownDescription: text}
}
func dsLabels() schema.Attribute {
	return schema.MapAttribute{Computed: true, ElementType: types.StringType, MarkdownDescription: "Labels."}
}

func locationAttrs() map[string]schema.Attribute {
	return map[string]schema.Attribute{"description": dsString("Description."),
		"volumes_available": dsBool("Whether volumes can be created here."), "private_networks_available": dsBool("Whether private networks can be created here."),
		"snapshots_available": dsBool("Whether snapshots can be taken here."), "backups_available": dsBool("Whether servers here can have backups.")}
}

func serverTypeAttrs() map[string]schema.Attribute {
	return map[string]schema.Attribute{"description": dsString("Description."), "cores": dsInt("CPU cores."), "memory_mb": dsInt("Memory in MB."),
		"disk_gb": dsInt("Disk size in GB."), "deprecated": dsBool("Whether new servers can no longer use it."), "location_ids": dsIDs("IDs of the locations that offer it.")}
}

func imageAttrs() map[string]schema.Attribute {
	return map[string]schema.Attribute{"description": dsString("Description."), "os_flavor": dsString("Operating system, such as `debian`."),
		"os_version": dsString("Operating system version."), "location_ids": dsIDs("IDs of the locations that have it.")}
}

// dsBase is embedded by both kinds of data source.
type dsBase struct {
	c          *client
	name, text string
}

func (d *dsBase) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.name
}

func (d *dsBase) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("Got %T. This is a bug in the provider.", req.ProviderData))
		return
	}
	d.c = c
}

// lookup finds one T by id or name and returns it as the model M.
type lookup[T, M any] struct {
	dsBase
	attrs  map[string]schema.Attribute
	byID   func(context.Context, *client, int64) (*T, error)
	byName func(context.Context, *client, string) (*T, error)
	model  func(*T) M
}

func (d *lookup[T, M]) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := map[string]schema.Attribute{
		"id":   schema.Int64Attribute{Optional: true, Computed: true, MarkdownDescription: "ID to look up. Give this or `name`."},
		"name": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "Name to look up. Give this or `id`."},
	}
	for k, v := range d.attrs {
		attrs[k] = v
	}
	resp.Schema = schema.Schema{MarkdownDescription: d.text, Attributes: attrs}
}

func (d *lookup[T, M]) ConfigValidators(context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name"))}
}

func (d *lookup[T, M]) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var id types.Int64
	var name types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("id"), &id)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("name"), &name)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var v *T
	var err error
	if id.IsNull() {
		v, err = d.byName(ctx, d.c, name.ValueString())
	} else {
		v, err = d.byID(ctx, d.c, id.ValueInt64())
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read nebla_"+d.name, err.Error())
		return
	}
	m := d.model(v)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// listing returns every T under one attribute named like the data source.
type listing[T, M any] struct {
	dsBase
	attrs map[string]schema.Attribute
	all   func(context.Context, *client) ([]T, error)
	model func(*T) M
}

func (d *listing[T, M]) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := map[string]schema.Attribute{"id": dsInt("ID."), "name": dsString("Name.")}
	for k, v := range d.attrs {
		attrs[k] = v
	}
	resp.Schema = schema.Schema{MarkdownDescription: d.text, Attributes: map[string]schema.Attribute{
		d.name: schema.ListNestedAttribute{Computed: true, MarkdownDescription: d.text, NestedObject: schema.NestedAttributeObject{Attributes: attrs}},
	}}
}

func (d *listing[T, M]) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	vs, err := d.all(ctx, d.c)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read nebla_"+d.name, err.Error())
		return
	}
	out := make([]M, len(vs))
	for i := range vs {
		out[i] = d.model(&vs[i])
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(d.name), out)...)
}

func dataSources() []func() datasource.DataSource {
	loc := dsString("Name of the location.")
	return []func() datasource.DataSource{
		func() datasource.DataSource {
			return &lookup[nebla.Location, locationData]{dsBase{name: "location", text: "A location servers can run in."}, locationAttrs(),
				func(ctx context.Context, c *client, id int64) (*nebla.Location, error) {
					return c.Locations.Get(ctx, id)
				},
				func(ctx context.Context, c *client, n string) (*nebla.Location, error) {
					return c.Locations.GetByName(ctx, n)
				}, locationOf}
		},
		func() datasource.DataSource {
			return &lookup[nebla.ServerType, serverTypeData]{dsBase{name: "server_type", text: "A server size."}, serverTypeAttrs(),
				func(ctx context.Context, c *client, id int64) (*nebla.ServerType, error) {
					return c.ServerTypes.Get(ctx, id)
				},
				func(ctx context.Context, c *client, n string) (*nebla.ServerType, error) {
					return c.ServerTypes.GetByName(ctx, n)
				}, serverTypeOf}
		},
		func() datasource.DataSource {
			return &lookup[nebla.Image, imageData]{dsBase{name: "image", text: "An operating system image."}, imageAttrs(),
				func(ctx context.Context, c *client, id int64) (*nebla.Image, error) { return c.Images.Get(ctx, id) },
				func(ctx context.Context, c *client, n string) (*nebla.Image, error) {
					return c.Images.GetByName(ctx, n)
				}, imageOf}
		},
		func() datasource.DataSource {
			return &lookup[nebla.SSHKey, sshKeyData]{dsBase{name: "ssh_key", text: "An SSH key of the project."},
				map[string]schema.Attribute{"public_key": dsString("The public key."), "fingerprint": dsString("MD5 fingerprint.")},
				func(ctx context.Context, c *client, id int64) (*nebla.SSHKey, error) { return c.SSHKeys.Get(ctx, id) },
				func(ctx context.Context, c *client, n string) (*nebla.SSHKey, error) {
					return c.SSHKeys.GetByName(ctx, n)
				}, sshKeyOf}
		},
		func() datasource.DataSource {
			return &lookup[nebla.Network, networkData]{dsBase{name: "network", text: "A private network of the project."},
				map[string]schema.Attribute{"location": loc, "ip_range": dsString("IPv4 range."), "labels": dsLabels()},
				func(ctx context.Context, c *client, id int64) (*nebla.Network, error) { return c.Networks.Get(ctx, id) },
				func(ctx context.Context, c *client, n string) (*nebla.Network, error) {
					return c.Networks.GetByName(ctx, n)
				}, networkOf}
		},
		func() datasource.DataSource {
			return &lookup[nebla.Server, serverData]{dsBase{name: "server", text: "A server of the project."},
				map[string]schema.Attribute{"location": loc, "server_type": dsString("Name of the server type."), "status": dsString("Status."),
					"ipv4_address": dsString("Public IPv4 address."), "ipv6_address": dsString("Public IPv6 address."), "labels": dsLabels()},
				func(ctx context.Context, c *client, id int64) (*nebla.Server, error) { return c.Servers.Get(ctx, id) },
				func(ctx context.Context, c *client, n string) (*nebla.Server, error) {
					return c.Servers.GetByName(ctx, n)
				}, serverOf}
		},
		func() datasource.DataSource {
			return &lookup[nebla.Snapshot, snapshotData]{dsBase{name: "snapshot", text: "A snapshot of the project."},
				map[string]schema.Attribute{"location": loc, "size": dsInt("Disk size in GB."), "status": dsString("Status."), "labels": dsLabels()},
				func(ctx context.Context, c *client, id int64) (*nebla.Snapshot, error) {
					return c.Snapshots.Get(ctx, id)
				},
				func(ctx context.Context, c *client, n string) (*nebla.Snapshot, error) {
					return c.Snapshots.GetByName(ctx, n)
				}, snapshotOf}
		},
		func() datasource.DataSource {
			return &lookup[nebla.PrimaryIP, primaryIPData]{dsBase{name: "primary_ip", text: "A primary IP of the project."},
				map[string]schema.Attribute{"type": dsString("`ipv4` or `ipv6`."), "location": loc, "ip_address": dsString("The address."),
					"server_id": dsInt("ID of the server that uses it."), "labels": dsLabels()},
				func(ctx context.Context, c *client, id int64) (*nebla.PrimaryIP, error) {
					return c.PrimaryIPs.Get(ctx, id)
				},
				func(ctx context.Context, c *client, n string) (*nebla.PrimaryIP, error) {
					return c.PrimaryIPs.GetByName(ctx, n)
				}, primaryIPOf}
		},
		func() datasource.DataSource {
			return &listing[nebla.Location, locationData]{dsBase{name: "locations", text: "Every location."}, locationAttrs(),
				func(ctx context.Context, c *client) ([]nebla.Location, error) { return c.Locations.All(ctx) }, locationOf}
		},
		func() datasource.DataSource {
			return &listing[nebla.ServerType, serverTypeData]{dsBase{name: "server_types", text: "Every server type."}, serverTypeAttrs(),
				func(ctx context.Context, c *client) ([]nebla.ServerType, error) { return c.ServerTypes.All(ctx) }, serverTypeOf}
		},
		func() datasource.DataSource {
			return &listing[nebla.Image, imageData]{dsBase{name: "images", text: "Every image."}, imageAttrs(),
				func(ctx context.Context, c *client) ([]nebla.Image, error) {
					return c.Images.All(ctx, nebla.ImageListOpts{})
				}, imageOf}
		},
	}
}
