// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: AGPL-3.0-only

package tfacctest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/stretchr/testify/require"

	"github.com/nebla-cloud/nebla/internal/ent/server"
	"github.com/nebla-cloud/nebla/sdk/nebla"
)

func oneServer(typ, extra string) string {
	return fmt.Sprintf(`
resource "nebla_server" "web" {
  name        = "web"
  server_type = %q
  image       = "ubuntu"
  location    = "eu-1"
  %s
}`, typ, extra)
}

func (p *panel) hangShutdown() {
	vmid := *p.env.App.Ent.Server.Query().Where(server.ID(p.get("web").ID)).OnlyX(context.Background()).Vmid
	p.env.App.PVE.HangShutdown = map[int]bool{vmid: true}
}

// A guest that ignores the shutdown is only powered off when the user allows it.
func TestServerIgnoresShutdown(t *testing.T) {
	p := newPanel(t)
	p.run(
		resource.TestStep{Config: oneServer("small", "")},
		resource.TestStep{PreConfig: p.hangShutdown, Config: oneServer("large", ""), ExpectError: fails("did not shut down")},
		resource.TestStep{Config: oneServer("small", ""), PlanOnly: true},
	)
}

func TestServerForceStop(t *testing.T) {
	p := newPanel(t)
	p.run(
		resource.TestStep{Config: oneServer("small", "")},
		resource.TestStep{PreConfig: p.hangShutdown, Config: oneServer("large", "force_stop = true"),
			ConfigPlanChecks: action(web, plancheck.ResourceActionUpdate), Check: all(attr(web, "cores", "4"), attr(web, "status", "running"))},
	)
}

// When the change fails, the server has to come back up.
func TestServerRestartsAfterFailedChange(t *testing.T) {
	p := newPanel(t)
	taken := `
resource "nebla_primary_ip" "ip" {
  type     = "ipv4"
  location = "eu-1"
}
resource "nebla_server" "other" {
  name               = "other"
  server_type        = "small"
  image              = "ubuntu"
  location           = "eu-1"
  ipv4_primary_ip_id = nebla_primary_ip.ip.id
}`
	p.run(
		resource.TestStep{Config: taken + oneServer("small", "")},
		resource.TestStep{Config: taken + oneServer("small", "ipv4_primary_ip_id = nebla_primary_ip.ip.id"), ExpectError: fails("Unassign it from other first")},
		resource.TestStep{Config: taken + oneServer("small", ""), PlanOnly: true, PreConfig: func() {
			if s := p.get("web"); s.Status != nebla.ServerStatusRunning {
				t.Errorf("the server is %s after a failed change", s.Status)
			}
		}},
	)
}

// A create that fails halfway stays in the state, so the next apply replaces it instead of losing it.
func TestServerFailedCreate(t *testing.T) {
	p := newPanel(t)
	p.run(
		resource.TestStep{PreConfig: func() { p.env.App.PVE.FailNext("/clone", 500) }, Config: oneServer("small", ""), ExpectError: fails("Cannot create server")},
		resource.TestStep{Config: oneServer("small", ""), ConfigPlanChecks: action(web, plancheck.ResourceActionReplace), Check: attr(web, "status", "running")},
	)
}

func TestServerBackups(t *testing.T) {
	p := newPanel(t)
	ctx := context.Background()
	require.NoError(t, p.env.App.Ent.Location.UpdateOneID(p.env.Location).SetBackupStorage("pbs").SetBackupStorageOk(true).Exec(ctx))
	require.NoError(t, p.env.App.Ent.Project.UpdateOneID(p.env.Project).SetMaxBackups(20).Exec(ctx))
	p.run(
		resource.TestStep{Config: oneServer("small", "backups = { keep = 3 }"), Check: attr(web, "backups.keep", "3")},
		resource.TestStep{Config: oneServer("small", "backups = { keep = 5 }"), ConfigPlanChecks: action(web, plancheck.ResourceActionUpdate), Check: attr(web, "backups.keep", "5")},
		resource.TestStep{Config: oneServer("small", ""), Check: check(func() error {
			if p.get("web").Backups.Enabled {
				return errors.New("backups are still on")
			}
			return nil
		})},
	)
}

func TestSnapshotFromURL(t *testing.T) {
	p := newPanel(t)
	img := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1048576")
		_, _ = w.Write(make([]byte, 1<<20))
	}))
	t.Cleanup(img.Close)
	require.NoError(t, p.env.App.Ent.Location.UpdateOneID(p.env.Location).SetImportStorage("local").Exec(context.Background()))
	for _, n := range []string{"pve1", "pve2"} {
		p.env.App.PVE.AddStorage(n, "local", []string{"iso", "import"}, false)
	}
	res := p.env.Admin.Send(http.MethodPut, "/v1/admin/settings", map[string]any{"image_imports": "any"})
	require.Equal(t, http.StatusOK, res.StatusCode, p.env.App.Body(res))
	cfg := func(file string) string {
		return fmt.Sprintf(`
resource "nebla_snapshot" "s" {
  url        = "%s/%s"
  location   = "eu-1"
  name       = "imported"
  os_flavor  = "debian"
}`, img.URL, file)
	}
	const snap = "nebla_snapshot.s"
	p.run(
		resource.TestStep{Config: cfg("disk.raw"), Check: all(attr(snap, "name", "imported"), noAttr(snap, "server_id"))},
		resource.TestStep{Config: cfg("disk2.raw"), ConfigPlanChecks: action(snap, plancheck.ResourceActionReplace)},
	)
}
