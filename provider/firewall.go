// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

type firewallResource struct{ base }

type firewallModel struct {
	ID             types.Int64         `tfsdk:"id"`
	Name           types.String        `tfsdk:"name"`
	Labels         types.Map           `tfsdk:"labels"`
	Rules          []firewallRuleModel `tfsdk:"rules"`
	ServerIDs      types.Set           `tfsdk:"server_ids"`
	LabelSelectors types.Set           `tfsdk:"label_selectors"`
}

type firewallRuleModel struct {
	Direction      types.String `tfsdk:"direction"`
	Protocol       types.String `tfsdk:"protocol"`
	Port           types.String `tfsdk:"port"`
	SourceIPs      types.Set    `tfsdk:"source_ips"`
	DestinationIPs types.Set    `tfsdk:"destination_ips"`
	Description    types.String `tfsdk:"description"`
}

func newFirewallResource() resource.Resource { return &firewallResource{base{name: "firewall"}} }

// canonCIDRs masks, sorts and deduplicates ranges the way the panel stores them.
func canonCIDRs(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if p, err := netip.ParsePrefix(strings.TrimSpace(s)); err == nil {
			s = p.Masked().String()
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// canonSelector is the panel's stored form of a label selector.
func canonSelector(sel string) string {
	parts := strings.Split(sel, ",")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		for _, op := range []string{"!=", "="} {
			if k, v, ok := strings.Cut(p, op); ok && !strings.HasPrefix(p, "!") {
				p = strings.TrimSpace(k) + op + strings.TrimSpace(v)
				break
			}
		}
		if rest, ok := strings.CutPrefix(p, "!"); ok {
			p = "!" + strings.TrimSpace(rest)
		}
		parts[i] = p
	}
	return strings.Join(parts, ",")
}

func canonSelectors(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = canonSelector(s)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func rulesToAPI(ctx context.Context, in []firewallRuleModel, diags *diag.Diagnostics) []nebla.FirewallRule {
	out := make([]nebla.FirewallRule, len(in))
	for i, r := range in {
		out[i] = nebla.FirewallRule{Direction: nebla.FirewallDirection(r.Direction.ValueString()), Protocol: nebla.FirewallProtocol(r.Protocol.ValueString()),
			Port: r.Port.ValueString(), Description: r.Description.ValueString(),
			SourceIPs: stringsOf(ctx, r.SourceIPs, diags), DestinationIPs: stringsOf(ctx, r.DestinationIPs, diags)}
	}
	return out
}

func sameRule(a, b nebla.FirewallRule) bool {
	return a.Direction == b.Direction && a.Protocol == b.Protocol && a.Port == b.Port && a.Description == b.Description &&
		slices.Equal(canonCIDRs(a.SourceIPs), canonCIDRs(b.SourceIPs)) && slices.Equal(canonCIDRs(a.DestinationIPs), canonCIDRs(b.DestinationIPs))
}

func sameRules(a, b []nebla.FirewallRule) bool { return slices.EqualFunc(a, b, sameRule) }

func rulesFromAPI(in []nebla.FirewallRule) []firewallRuleModel {
	set := func(v []string) types.Set {
		if len(v) == 0 {
			return types.SetNull(types.StringType)
		}
		return stringSet(v)
	}
	out := make([]firewallRuleModel, len(in))
	for i, r := range in {
		out[i] = firewallRuleModel{Direction: types.StringValue(string(r.Direction)), Protocol: types.StringValue(string(r.Protocol)),
			Port: strOrNull(r.Port), Description: strOrNull(r.Description), SourceIPs: set(r.SourceIPs), DestinationIPs: set(r.DestinationIPs)}
	}
	return out
}

func appliedTo(f *nebla.Firewall) (servers []int64, selectors []string) {
	for _, a := range f.AppliedTo {
		if a.Server != nil {
			servers = append(servers, a.Server.ID)
		}
		if a.LabelSelector != nil {
			selectors = append(selectors, a.LabelSelector.Selector)
		}
	}
	return servers, selectors
}

func (m *firewallModel) read(ctx context.Context, f *nebla.Firewall, diags *diag.Diagnostics) {
	m.ID, m.Name = types.Int64Value(f.ID), types.StringValue(f.Name)
	m.Labels = labelState(m.Labels, f.Labels)
	if !sameRules(rulesToAPI(ctx, m.Rules, diags), f.Rules) {
		m.Rules = rulesFromAPI(f.Rules)
	}
	servers, selectors := appliedTo(f)
	if !m.ServerIDs.IsNull() {
		m.ServerIDs = int64Set(servers)
	}
	if !m.LabelSelectors.IsNull() && !slices.Equal(canonSelectors(stringsOf(ctx, m.LabelSelectors, diags)), canonSelectors(selectors)) {
		m.LabelSelectors = stringSet(selectors)
	}
}

var portRE = regexp.MustCompile(`^[1-9][0-9]{0,4}(-[1-9][0-9]{0,4})?$`)

type cidrValidator struct{}

func (cidrValidator) Description(context.Context) string {
	return "must be an IP range such as 10.0.0.0/8, 203.0.113.5/32 or ::/0"
}
func (v cidrValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }
func (v cidrValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, err := netip.ParsePrefix(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid IP range", req.ConfigValue.String()+" "+v.Description(ctx)+".")
	}
}

func (r *firewallResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	ranges := func(text string) schema.SetAttribute {
		return schema.SetAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: text,
			Validators: []validator.Set{setvalidator.SizeBetween(1, 50), setvalidator.ValueStringsAre(cidrValidator{})}}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Rules for the public traffic of servers. Attach a firewall here with `server_ids` or `label_selectors`, or on a server with `firewall_ids`. " +
			"Use one side only for a given server; a side that is left out is never changed.",
		Attributes: map[string]schema.Attribute{
			"id":     idAttribute(),
			"name":   nameAttribute(),
			"labels": labelsAttribute(),
			"rules": schema.ListNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Traffic to allow, at most 100 rules.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"direction": schema.StringAttribute{Required: true, MarkdownDescription: "`in` or `out`.", Validators: []validator.String{stringvalidator.OneOf("in", "out")}},
					"protocol": schema.StringAttribute{Required: true, MarkdownDescription: "`tcp`, `udp`, `icmp`, `esp` or `gre`.",
						Validators: []validator.String{stringvalidator.OneOf("tcp", "udp", "icmp", "esp", "gre")}},
					"port": schema.StringAttribute{Optional: true, MarkdownDescription: "A port (`443`) or range (`8000-8100`). Required for `tcp` and `udp`, not allowed otherwise.",
						Validators: []validator.String{stringvalidator.RegexMatches(portRE, "must be a port such as 443 or a range such as 8000-8100")}},
					"source_ips":      ranges("Ranges allowed to connect, for `in` rules. `0.0.0.0/0` and `::/0` mean any address."),
					"destination_ips": ranges("Ranges the server may reach, for `out` rules."),
					"description":     schema.StringAttribute{Optional: true, MarkdownDescription: "Free text, at most 255 characters.", Validators: []validator.String{stringvalidator.LengthBetween(1, 255)}},
				}},
			},
			"server_ids": schema.SetAttribute{Optional: true, ElementType: types.Int64Type,
				MarkdownDescription: "IDs of the servers the firewall applies to directly. Not managed when left out; removing it later undoes what it attached."},
			"label_selectors": schema.SetAttribute{Optional: true, ElementType: types.StringType,
				MarkdownDescription: "Label selectors, such as `role=web`. The firewall applies to every server that matches one. Not managed when left out; removing it later undoes what it attached."},
		},
	}
}

func (r *firewallResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var rules types.List
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("rules"), &rules)...)
	if resp.Diagnostics.HasError() || rules.IsNull() || rules.IsUnknown() {
		return
	}
	for i, el := range rules.Elements() {
		obj, ok := el.(types.Object)
		if !ok || obj.IsUnknown() {
			continue
		}
		var m firewallRuleModel
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("rules").AtListIndex(i), &m)...)
		at := path.Root("rules").AtListIndex(i)
		if p := m.Protocol.ValueString(); p == "tcp" || p == "udp" {
			if m.Port.IsNull() {
				resp.Diagnostics.AddAttributeError(at.AtName("port"), "Missing port", "Rules for "+p+" need a port.")
			}
		} else if p != "" && !m.Port.IsNull() {
			resp.Diagnostics.AddAttributeError(at.AtName("port"), "Port not allowed", "Only tcp and udp rules take a port.")
		}
		want, other, dir := m.SourceIPs, m.DestinationIPs, m.Direction.ValueString()
		names := [2]string{"source_ips", "destination_ips"}
		if dir == "out" {
			want, other, names = other, want, [2]string{names[1], names[0]}
		}
		if dir != "" && want.IsNull() {
			resp.Diagnostics.AddAttributeError(at.AtName(names[0]), "Missing "+names[0], "An "+dir+" rule needs "+names[0]+".")
		}
		if dir != "" && !other.IsNull() {
			resp.Diagnostics.AddAttributeError(at.AtName(names[1]), names[1]+" not allowed", "An "+dir+" rule takes "+names[0]+".")
		}
	}
}

func targets(servers []int64, selectors []string) []nebla.FirewallResource {
	out := make([]nebla.FirewallResource, 0, len(servers)+len(selectors))
	for _, id := range servers {
		out = append(out, nebla.FirewallServer(id))
	}
	for _, s := range selectors {
		out = append(out, nebla.FirewallLabels(s))
	}
	return out
}

func (r *firewallResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var m firewallModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	opts := nebla.FirewallCreateOpts{Name: m.Name.ValueString(), Labels: labelMap(ctx, m.Labels, &resp.Diagnostics),
		Rules:   rulesToAPI(ctx, m.Rules, &resp.Diagnostics),
		ApplyTo: targets(int64s(ctx, m.ServerIDs, &resp.Diagnostics), stringsOf(ctx, m.LabelSelectors, &resp.Diagnostics))}
	if resp.Diagnostics.HasError() {
		return
	}
	res, err := retryBusy(ctx, r.c, func() (nebla.FirewallCreateResult, error) { return r.c.Firewalls.Create(ctx, opts) })
	if err != nil {
		resp.Diagnostics.AddError("Cannot create firewall", err.Error())
		return
	}
	m.read(ctx, &res.Firewall, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if err := r.c.wait(ctx, res.Actions...); err != nil {
		resp.Diagnostics.AddError("Cannot apply firewall", err.Error())
	}
}

func (r *firewallResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m firewallModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	f, err := r.c.Firewalls.Get(ctx, m.ID.ValueInt64())
	if isNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read firewall", err.Error())
		return
	}
	m.read(ctx, f, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *firewallResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var m, old firewallModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &old)...)
	labels := labelMap(ctx, m.Labels, &resp.Diagnostics)
	rules := rulesToAPI(ctx, m.Rules, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := m.ID.ValueInt64()
	f, err := retryBusy(ctx, r.c, func() (*nebla.Firewall, error) {
		return r.c.Firewalls.Update(ctx, id, nebla.FirewallUpdateOpts{Name: m.Name.ValueStringPointer(), Labels: &labels})
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot update firewall", err.Error())
		return
	}
	if !sameRules(rules, f.Rules) {
		err = r.c.acts(ctx, func() ([]nebla.Action, error) { return r.c.Firewalls.SetRules(ctx, id, rules) })
	}
	liveServers, liveSelectors := appliedTo(f)
	addS, dropS := setChange(!m.ServerIDs.IsNull(), int64s(ctx, m.ServerIDs, &resp.Diagnostics), int64s(ctx, old.ServerIDs, &resp.Diagnostics), liveServers)
	addL, dropL := setChange(!m.LabelSelectors.IsNull(), canonSelectors(stringsOf(ctx, m.LabelSelectors, &resp.Diagnostics)),
		canonSelectors(stringsOf(ctx, old.LabelSelectors, &resp.Diagnostics)), canonSelectors(liveSelectors))
	// Add before removing, so a server that moves from an id to a selector is never uncovered.
	if add := targets(addS, addL); err == nil && len(add) > 0 {
		err = r.c.acts(ctx, func() ([]nebla.Action, error) { return r.c.Firewalls.ApplyToResources(ctx, id, add) })
	}
	if drop := targets(dropS, dropL); err == nil && len(drop) > 0 {
		err = r.c.acts(ctx, func() ([]nebla.Action, error) { return r.c.Firewalls.RemoveFromResources(ctx, id, drop) })
	}
	if err == nil {
		f, err = r.c.Firewalls.Get(ctx, id)
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot update firewall", err.Error())
		return
	}
	m.read(ctx, f, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *firewallResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var id types.Int64
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.c.acts(ctx, func() ([]nebla.Action, error) { return r.c.Firewalls.Delete(ctx, id.ValueInt64()) })
	if err != nil && !isNotFound(err) {
		resp.Diagnostics.AddError("Cannot delete firewall", err.Error())
	}
}

func (r *firewallResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByRef(ctx, req, resp, func(ctx context.Context, name string) (int64, error) {
		v, err := r.c.Firewalls.GetByName(ctx, name)
		if err != nil {
			return 0, err
		}
		return v.ID, nil
	})
}
