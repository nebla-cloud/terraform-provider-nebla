// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dsschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

func TestSetChange(t *testing.T) {
	for _, c := range []struct {
		name                         string
		planned                      bool
		plan, state, live, add, drop []int64
	}{
		{"match the plan", true, []int64{1, 2}, []int64{1}, []int64{1, 3}, []int64{2}, []int64{3}},
		{"empty plan removes everything", true, nil, nil, []int64{1}, nil, []int64{1}},
		{"never managed is left alone", false, nil, nil, []int64{1}, nil, nil},
		{"removed attribute drops only its own", false, nil, []int64{1, 9}, []int64{1, 2}, nil, []int64{1}},
	} {
		add, drop := setChange(c.planned, c.plan, c.state, c.live)
		if !slices.Equal(add, c.add) || !slices.Equal(drop, c.drop) {
			t.Errorf("%s: add %v drop %v, want %v and %v", c.name, add, drop, c.add, c.drop)
		}
	}
}

func TestCanonical(t *testing.T) {
	if got := canonCIDRs([]string{"::/0", "10.1.2.3/8", "10.0.0.0/8"}); !slices.Equal(got, []string{"10.0.0.0/8", "::/0"}) {
		t.Errorf("canonCIDRs: %v", got)
	}
	for in, want := range map[string]string{" a = b , ! c ": "a=b,!c", "env != prod,tier": "env!=prod,tier", "a=b": "a=b"} {
		if got := canonSelector(in); got != want {
			t.Errorf("canonSelector(%q) = %q, want %q", in, got, want)
		}
	}
	if !sameKey("ssh-ed25519  AAAA me\n", "ssh-ed25519 AAAA me") || sameKey("ssh-ed25519 AAAA", "ssh-ed25519 BBBB") {
		t.Error("sameKey")
	}
	for in, want := range map[string]string{"small": "small", "7": "7", "old-name": "small", "": "small"} {
		if got := keepRef(types.StringValue(in), 7, "small").ValueString(); got != want {
			t.Errorf("keepRef(%q) = %q, want %q", in, got, want)
		}
	}
}

func busyServer(t *testing.T, busyFor int32, code string) (*client, *atomic.Int32) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) <= busyFor {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"no"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"action":{"id":1,"status":"success","command":"x","started":"2026-01-01T00:00:00Z","resources":[]}}`))
	}))
	t.Cleanup(s.Close)
	return &client{poll: time.Millisecond, Client: nebla.NewClient(nebla.WithEndpoint(s.URL), nebla.WithToken("t"))}, &calls
}

func TestRetryBusy(t *testing.T) {
	c, calls := busyServer(t, 3, "locked")
	reboot := func(ctx context.Context) error {
		return c.act(ctx, func() (*nebla.Action, error) { return c.Servers.Reboot(ctx, 1) })
	}
	if err := reboot(t.Context()); err != nil || calls.Load() != 4 {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
	c, calls = busyServer(t, 100, "protected")
	if err := reboot(t.Context()); !nebla.IsCode(err, nebla.CodeProtected) || calls.Load() != 1 {
		t.Fatalf("err %v after %d calls; only busy errors are retried", err, calls.Load())
	}
	c, _ = busyServer(t, 1<<30, "locked")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := reboot(ctx); err == nil {
		t.Fatal("no error after the deadline")
	}
}

// Every schema has to be valid and every attribute documented.
func TestSchemas(t *testing.T) {
	ctx := t.Context()
	p := New("test")()
	var ps provider.SchemaResponse
	p.Schema(ctx, provider.SchemaRequest{}, &ps)
	if d := ps.Schema.ValidateImplementation(ctx); d.HasError() {
		t.Error(d)
	}
	for _, fn := range p.Resources(ctx) {
		r := fn()
		var m resource.MetadataResponse
		r.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "nebla"}, &m)
		var s resource.SchemaResponse
		r.Schema(ctx, resource.SchemaRequest{}, &s)
		if d := s.Schema.ValidateImplementation(ctx); d.HasError() {
			t.Errorf("%s: %v", m.TypeName, d)
		}
		for name, a := range s.Schema.Attributes {
			if a.GetMarkdownDescription() == "" {
				t.Errorf("%s.%s has no description", m.TypeName, name)
			}
		}
	}
	for _, fn := range p.DataSources(ctx) {
		d := fn()
		var s datasource.SchemaResponse
		d.Schema(ctx, datasource.SchemaRequest{}, &s)
		if dg := s.Schema.ValidateImplementation(ctx); dg.HasError() {
			t.Error(dg)
		}
		var _ map[string]dsschema.Attribute = s.Schema.Attributes
	}
}
