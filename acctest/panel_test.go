// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: AGPL-3.0-only

package tfacctest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"

	"github.com/nebla-cloud/nebla/internal/ent/server"
	"github.com/nebla-cloud/nebla/internal/ent/vnetslot"
	"github.com/nebla-cloud/nebla/internal/httpapi"
	"github.com/nebla-cloud/nebla/internal/pve"
	"github.com/nebla-cloud/nebla/internal/ratelimit"
	"github.com/nebla-cloud/nebla/internal/servers"
	"github.com/nebla-cloud/nebla/internal/testutil"
	"github.com/nebla-cloud/nebla/sdk/nebla"
	"github.com/nebla-cloud/terraform-provider-nebla/provider"
)

const (
	poll = 20 * time.Millisecond
	key1 = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl test@example"
)

func TestMain(m *testing.M) {
	set := func(k, v string) {
		if os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
	set("TF_ACC", "1")
	if tofu, err := exec.LookPath("tofu"); err == nil && os.Getenv("TF_ACC_TERRAFORM_PATH") == "" && os.Getenv("TF_ACC_TERRAFORM_VERSION") == "" {
		set("TF_ACC_TERRAFORM_PATH", tofu)
		set("TF_ACC_PROVIDER_HOST", "registry.opentofu.org")
	}
	os.Exit(m.Run())
}

type panel struct {
	t   *testing.T
	c   *nebla.Client
	env *testutil.ServerEnv
}

// newPanel starts the real panel on a fake Proxmox, with private networks, volumes and a second server type.
func newPanel(t *testing.T) *panel {
	t.Helper()
	old := servers.FirewallSettle
	servers.FirewallSettle = 0
	t.Cleanup(func() { servers.FirewallSettle = old })
	app := testutil.NewAppWithWorkers(t, testutil.AllWorkers,
		func(d *httpapi.Deps) { d.APILimiter = ratelimit.New(rate.Limit(10000), 100000) })
	env := testutil.NewServerEnv(app)
	env.Admin.SetQuota(env.Project, 50, 200, 262144, 4000, 50)
	env.Admin.CreateServerType("large", 4, 4096, 40)
	token := env.C.CreateToken(env.Project, "read_write")
	t.Setenv("NEBLA_ENDPOINT", app.URL)
	t.Setenv("NEBLA_TOKEN", token)
	p := &panel{t: t, env: env, c: nebla.NewClient(nebla.WithEndpoint(app.URL), nebla.WithToken(token))}

	ctx := context.Background()
	app.PVE.AddSDN(pve.SDNZone{Zone: "nebla", Type: "vxlan"},
		pve.SDNVNet{VNet: "nb0001", Zone: "nebla"}, pve.SDNVNet{VNet: "nb0002", Zone: "nebla"}, pve.SDNVNet{VNet: "nb0003", Zone: "nebla"})
	require.NoError(t, app.Ent.Location.UpdateOneID(env.Location).SetSdnZone("nebla").SetSdnAuditOk(true).SetFirewallEnabled(true).Exec(ctx))
	for i := range 3 {
		_, err := app.Ent.VNetSlot.Create().SetLocationID(env.Location).SetVnet(fmt.Sprintf("nb%04d", i+1)).SetZone("nebla").
			SetZoneType("vxlan").SetMtu(1450).SetState(vnetslot.StateFree).Save(ctx)
		require.NoError(t, err)
	}
	return p
}

// bootDisk gives a server's VM the boot disk and NIC a snapshot job copies.
func (p *panel) bootDisk(id int64) {
	ctx := context.Background()
	vmid := *p.env.App.Ent.Server.Query().Where(server.ID(id)).OnlyX(ctx).Vmid
	pc, err := p.env.App.Catalog.ProxmoxFor(ctx, p.env.Location)
	require.NoError(p.t, err)
	boot, err := pc.AllocVolume(ctx, "pve1", "local-lvm", vmid, fmt.Sprintf("vm-%d-disk-0", vmid), 10)
	require.NoError(p.t, err)
	for k, v := range map[string]string{"scsi0": boot + ",discard=on,size=10G", "net0": "virtio=BC:24:11:00:00:01,bridge=vmbr0,firewall=1,tag=10",
		"boot": "order=scsi0;net0", "scsihw": "virtio-scsi-single", "ostype": "l26", "agent": "1"} {
		p.env.App.PVE.SetVMConfig(vmid, k, v)
	}
}

func (p *panel) server(name string) *nebla.Server {
	p.t.Helper()
	ctx := context.Background()
	res, err := p.c.Servers.Create(ctx, nebla.ServerCreateOpts{Name: name, ServerType: "small", Image: "ubuntu", Location: "eu-1"})
	require.NoError(p.t, err)
	require.NoError(p.t, p.c.Actions.WaitFor(ctx, append([]nebla.Action{res.Action}, res.NextActions...), nebla.PollInterval(poll)))
	return p.get(name)
}

func (p *panel) get(name string) *nebla.Server {
	p.t.Helper()
	s, err := p.c.Servers.GetByName(context.Background(), name)
	require.NoError(p.t, err)
	return s
}

func (p *panel) run(steps ...resource.TestStep) {
	p.t.Helper()
	resource.Test(p.t, resource.TestCase{
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
			"nebla": providerserver.NewProtocol6WithError(provider.NewWithPoll("test", poll)()),
		},
		CheckDestroy: func(*terraform.State) error { return nil },
		Steps:        steps,
	})
}

// check is a step check that looks at the panel itself.
func check(fn func() error) resource.TestCheckFunc {
	return func(*terraform.State) error { return fn() }
}

func action(name string, a plancheck.ResourceActionType) resource.ConfigPlanChecks {
	return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, a)}}
}

func fails(pattern string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(pattern, " ", `\s+`))
}

var (
	attr   = resource.TestCheckResourceAttr
	noAttr = resource.TestCheckNoResourceAttr
	pair   = resource.TestCheckResourceAttrPair
	all    = resource.ComposeAggregateTestCheckFunc
)
