// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

// Package provider implements the Nebla Terraform provider.
package provider

import (
	"context"
	"os"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

type neblaProvider struct {
	version string
	poll    time.Duration
}

type providerModel struct {
	Endpoint types.String `tfsdk:"endpoint"`
	Token    types.String `tfsdk:"token"`
}

// New returns a constructor for the provider.
func New(version string) func() provider.Provider { return NewWithPoll(version, 0) }

// NewWithPoll is New with a fixed interval between action polls, for tests.
func NewWithPoll(version string, poll time.Duration) func() provider.Provider {
	return func() provider.Provider { return &neblaProvider{version: version, poll: poll} }
}

func (p *neblaProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "nebla"
	resp.Version = p.version
}

func (p *neblaProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manage the servers, volumes, networks, firewalls and addresses of a [Nebla](https://nebla.dev) project.",
		Attributes: map[string]schema.Attribute{
			"endpoint": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Address of the Nebla panel, such as `https://panel.example.com`. Defaults to the `NEBLA_ENDPOINT` environment variable.",
			},
			"token": schema.StringAttribute{
				Optional:            true,
				Sensitive:           true,
				MarkdownDescription: "Project API token with read and write access. Defaults to the `NEBLA_TOKEN` environment variable.",
			},
		},
	}
}

func (p *neblaProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var m providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	setting := func(v types.String, name, env string) string {
		if v.IsUnknown() {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Unknown "+name,
				"The "+name+" depends on a value that is only known after apply. Set it to a known value or use "+env+".")
			return ""
		}
		s := v.ValueString()
		if s == "" {
			s = os.Getenv(env)
		}
		if s == "" {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Missing "+name, "Set "+name+" in the provider block or the "+env+" environment variable.")
		}
		return s
	}
	endpoint := setting(m.Endpoint, "endpoint", "NEBLA_ENDPOINT")
	token := setting(m.Token, "token", "NEBLA_TOKEN")
	if resp.Diagnostics.HasError() {
		return
	}
	c := &client{poll: p.poll, Client: nebla.NewClient(nebla.WithEndpoint(endpoint), nebla.WithToken(token),
		nebla.WithUserAgent("terraform-provider-nebla/"+p.version))}
	resp.ResourceData = c
	resp.DataSourceData = c
}

func (p *neblaProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		newSSHKeyResource, newServerResource, newVolumeResource, newNetworkResource,
		newFirewallResource, newFloatingIPResource, newPrimaryIPResource, newSnapshotResource,
	}
}

func (p *neblaProvider) DataSources(context.Context) []func() datasource.DataSource {
	return dataSources()
}
