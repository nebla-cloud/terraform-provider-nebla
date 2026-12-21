// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

const (
	operationTimeout = time.Hour
	busyTimeout      = 10 * time.Minute
)

var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// client is the SDK client plus the poll interval; zero uses the SDK's own backoff.
type client struct {
	*nebla.Client
	poll time.Duration
}

func (c *client) wait(ctx context.Context, actions ...nebla.Action) error {
	var opts []nebla.WaitOption
	if c.poll > 0 {
		opts = append(opts, nebla.PollInterval(c.poll))
	}
	return c.Actions.WaitFor(ctx, actions, opts...)
}

// isBusy reports a request refused because another action is running; a failed action is not busy.
func isBusy(err error) bool {
	var e *nebla.Error
	return errors.As(err, &e) && slices.Contains([]nebla.ErrorCode{nebla.CodeLocked, nebla.CodeBackupInProgress, nebla.CodeBackupBusy}, e.Code)
}

// retryBusy repeats fn while the resource it touches has a running action.
func retryBusy[T any](ctx context.Context, c *client, fn func() (T, error)) (T, error) {
	delay := 2 * time.Second
	if c.poll > 0 {
		delay = c.poll
	}
	deadline := time.Now().Add(busyTimeout)
	for {
		v, err := fn()
		if !isBusy(err) || time.Now().After(deadline) {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, errors.Join(err, ctx.Err())
		case <-time.After(delay):
		}
	}
}

// act starts one action, retrying while busy, and waits for it; a nil action is already done.
func (c *client) act(ctx context.Context, fn func() (*nebla.Action, error)) error {
	a, err := retryBusy(ctx, c, fn)
	if err != nil || a == nil {
		return err
	}
	return c.wait(ctx, *a)
}

// acts is act for calls that start several actions.
func (c *client) acts(ctx context.Context, fn func() ([]nebla.Action, error)) error {
	as, err := retryBusy(ctx, c, fn)
	if err != nil {
		return err
	}
	return c.wait(ctx, as...)
}

// remove is act for deletes, where a resource that is already gone is fine.
func (c *client) remove(ctx context.Context, fn func() (*nebla.Action, error)) error {
	if err := c.act(ctx, fn); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

func isNotFound(err error) bool { return errors.Is(err, nebla.ErrNotFound) }

// base is embedded by every resource.
type base struct {
	c    *client
	name string
}

func (b *base) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + b.name
}

func (b *base) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("Got %T. This is a bug in the provider.", req.ProviderData))
		return
	}
	b.c = c
}

// importByRef sets the id from an id or a name.
func importByRef(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse, byName func(context.Context, string) (int64, error)) {
	id, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil {
		if id, err = byName(ctx, req.ID); err != nil {
			resp.Diagnostics.AddError("Cannot import "+strconv.Quote(req.ID), err.Error())
			return
		}
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

// keepRef keeps an id-or-name reference as the user wrote it while it still points at the same thing.
func keepRef(prior types.String, id int64, name string) types.String {
	if refMatches(prior, id, name) {
		return prior
	}
	return types.StringValue(name)
}

func refMatches(ref types.String, id int64, name string) bool {
	s := ref.ValueString()
	return s != "" && (s == name || s == strconv.FormatInt(id, 10))
}

// strOrNull is null for an empty string.
func strOrNull(s string) types.String {
	if s == "" {
		return types.StringNull()
	}
	return types.StringValue(s)
}

func idRef(v types.Int64) string {
	if v.IsNull() || v.IsUnknown() {
		return ""
	}
	return strconv.FormatInt(v.ValueInt64(), 10)
}

func labelMap(ctx context.Context, m types.Map, diags *diag.Diagnostics) map[string]string {
	out := map[string]string{}
	if !m.IsNull() && !m.IsUnknown() {
		diags.Append(m.ElementsAs(ctx, &out, false)...)
	}
	return out
}

// labelState keeps "no labels" as the user wrote it: left out or {}.
func labelState(prior types.Map, got map[string]string) types.Map {
	if len(got) == 0 && (prior.IsNull() || prior.IsUnknown()) {
		return types.MapNull(types.StringType)
	}
	vals := make(map[string]attr.Value, len(got))
	for k, v := range got {
		vals[k] = types.StringValue(v)
	}
	return types.MapValueMust(types.StringType, vals)
}

func int64s(ctx context.Context, s types.Set, diags *diag.Diagnostics) []int64 {
	var out []int64
	if !s.IsNull() && !s.IsUnknown() {
		diags.Append(s.ElementsAs(ctx, &out, false)...)
	}
	return out
}

func int64Set(ids []int64) types.Set {
	vals := make([]attr.Value, len(ids))
	for i, id := range ids {
		vals[i] = types.Int64Value(id)
	}
	return types.SetValueMust(types.Int64Type, vals)
}

func stringsOf(ctx context.Context, s types.Set, diags *diag.Diagnostics) []string {
	var out []string
	if !s.IsNull() && !s.IsUnknown() {
		diags.Append(s.ElementsAs(ctx, &out, false)...)
	}
	return out
}

func stringSet(vs []string) types.Set {
	vals := make([]attr.Value, len(vs))
	for i, v := range vs {
		vals[i] = types.StringValue(v)
	}
	return types.SetValueMust(types.StringType, vals)
}

// setChange says what to add and remove so live matches the plan. An attribute left out is not managed:
// only what it managed before is removed.
func setChange[T comparable](planned bool, plan, state, live []T) (add, drop []T) {
	if !planned {
		for _, v := range state {
			if slices.Contains(live, v) {
				drop = append(drop, v)
			}
		}
		return nil, drop
	}
	for _, v := range plan {
		if !slices.Contains(live, v) {
			add = append(add, v)
		}
	}
	for _, v := range live {
		if !slices.Contains(plan, v) {
			drop = append(drop, v)
		}
	}
	return add, drop
}

func idAttribute() schema.Int64Attribute {
	return schema.Int64Attribute{
		Computed:            true,
		MarkdownDescription: "ID of the resource.",
		PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
	}
}

const nameRule = "1 to 63 lower-case letters, digits and dashes, starting and ending with a letter or digit"

func nameValidators() []validator.String {
	return []validator.String{stringvalidator.RegexMatches(nameRE, "must be "+nameRule)}
}

func nameAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Required:            true,
		MarkdownDescription: "Name: " + nameRule + ".",
		Validators:          nameValidators(),
	}
}

// generatedNameAttribute is a name the panel picks when it is left out.
func generatedNameAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Optional: true, Computed: true,
		MarkdownDescription: "Name: " + nameRule + ". The panel picks one when left out.",
		Validators:          nameValidators(),
		PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

func labelsAttribute() schema.MapAttribute {
	return schema.MapAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "Labels as key-value pairs."}
}

func descriptionAttribute() schema.StringAttribute {
	return schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(""), MarkdownDescription: "Free text."}
}

func protectionAttribute(what string) schema.BoolAttribute {
	return schema.BoolAttribute{
		Optional: true, Computed: true, Default: booldefault.StaticBool(false),
		MarkdownDescription: "Refuse to delete the " + what + ". Turn it off and apply before destroying. Defaults to `false`.",
	}
}

func locationAttribute(required bool, text string) schema.StringAttribute {
	a := schema.StringAttribute{
		Required: required, Optional: !required, Computed: !required,
		MarkdownDescription: text + " Changing it replaces the resource.",
	}
	if required {
		a.PlanModifiers = []planmodifier.String{stringplanmodifier.RequiresReplace()}
	} else {
		a.PlanModifiers = []planmodifier.String{stringplanmodifier.UseStateForUnknown(), stringplanmodifier.RequiresReplaceIfConfigured()}
	}
	return a
}

func computedString(text string) schema.StringAttribute {
	return schema.StringAttribute{Computed: true, MarkdownDescription: text,
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}}
}

func protect(v types.Bool) *nebla.ProtectionOpts {
	return &nebla.ProtectionOpts{Delete: nebla.Ptr(v.ValueBool())}
}
