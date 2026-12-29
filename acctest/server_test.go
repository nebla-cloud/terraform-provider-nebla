// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: AGPL-3.0-only

package tfacctest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/nebla-cloud/nebla/sdk/nebla"
)

const web = "nebla_server.web"

func TestServerLifecycle(t *testing.T) {
	p := newPanel(t)
	base := fmt.Sprintf(`
resource "nebla_ssh_key" "k" {
  name       = "laptop"
  public_key = "%s\n"
}
resource "nebla_network" "back" {
  name     = "back"
  location = "eu-1"
  ip_range = "10.50.0.0/24"
}
resource "nebla_firewall" "fw" {
  name  = "web"
  rules = [{ direction = "in", protocol = "tcp", port = "443", source_ips = ["0.0.0.0/0", "::/0"] }]
}
`, key1)
	srv := func(name, typ, extra string) string {
		return base + fmt.Sprintf(`
resource "nebla_server" "web" {
  name        = %q
  server_type = %q
  image       = "ubuntu"
  location    = "eu-1"
  ssh_keys    = [nebla_ssh_key.k.name]
  user_data   = "#cloud-config\npackages: [nginx]\n"
  %s
}`, name, typ, extra)
	}
	attached := `
  labels       = { role = "web" }
  firewall_ids = [nebla_firewall.fw.id]
  networks     = [{ network_id = nebla_network.back.id }]`
	var id string
	p.run(
		resource.TestStep{Config: srv("web-1", "small", attached), Check: all(
			attr(web, "status", "running"), attr(web, "cores", "2"), attr(web, "ipv4_enabled", "true"), attr(web, "ipv6_enabled", "false"),
			resource.TestCheckResourceAttrSet(web, "ipv4_address"), noAttr(web, "ipv6_address"),
			attr(web, "networks.#", "1"), resource.TestCheckResourceAttrSet(web, "networks.0.ip"), attr(web, "firewall_ids.#", "1"),
			resource.TestCheckResourceAttrWith(web, "id", func(v string) error { id = v; return nil }))},
		// Rename and relabel in place.
		resource.TestStep{Config: srv("web-2", "small", `labels = { role = "api" }
  networks = [{ network_id = nebla_network.back.id, ip = "10.50.0.77" }]
  firewall_ids = []`), ConfigPlanChecks: action(web, plancheck.ResourceActionUpdate), Check: all(
			attr(web, "name", "web-2"), attr(web, "labels.role", "api"), attr(web, "networks.0.ip", "10.50.0.77"), attr(web, "firewall_ids.#", "0"),
			check(func() error {
				if s := p.get("web-2"); len(s.Firewalls) != 0 || len(s.PrivateNet) != 1 || s.PrivateNet[0].IP != "10.50.0.77" {
					return fmt.Errorf("firewalls %v, networks %v", s.Firewalls, s.PrivateNet)
				}
				return nil
			}))},
		// Resize stops and starts the server; the disk stays.
		resource.TestStep{Config: srv("web-2", "large", ""), ConfigPlanChecks: action(web, plancheck.ResourceActionUpdate), Check: all(
			attr(web, "cores", "4"), attr(web, "disk_gb", "20"), attr(web, "status", "running"), noAttr(web, "networks.#"),
			resource.TestCheckResourceAttrWith(web, "id", func(v string) error {
				if v != id {
					return errors.New("the server was replaced")
				}
				return nil
			}),
			check(func() error {
				if n := p.get("web-2").PrivateNet; len(n) != 0 {
					return fmt.Errorf("removing networks left %v", n)
				}
				return nil
			}))},
		resource.TestStep{Config: srv("web-2", "large", "upgrade_disk = true"), ConfigPlanChecks: action(web, plancheck.ResourceActionUpdate),
			Check: all(attr(web, "disk_gb", "40"), attr(web, "status", "running"))},
		resource.TestStep{ResourceName: web, ImportState: true, ImportStateId: "web-2", ImportStateVerify: true,
			ImportStateVerifyIgnore: []string{"ssh_keys", "user_data", "upgrade_disk"}},
		// Protection refuses a destroy until it is turned off.
		resource.TestStep{Config: srv("web-2", "large", "upgrade_disk = true\n delete_protection = true"), Check: attr(web, "delete_protection", "true")},
		resource.TestStep{Config: base, ExpectError: fails("Turn off delete protection first")},
		resource.TestStep{Config: srv("web-2", "large", "upgrade_disk = true"), Check: attr(web, "delete_protection", "false")},
	)
}

func TestServerAddresses(t *testing.T) {
	p := newPanel(t)
	ips := `
resource "nebla_primary_ip" "a" {
  type     = "ipv4"
  location = "eu-1"
  name     = "keep-a"
}
resource "nebla_primary_ip" "b" {
  type        = "ipv4"
  location    = "eu-1"
  description = "spare"
}`
	srv := func(name, image, net string) string {
		return ips + fmt.Sprintf(`
resource "nebla_server" "web" {
  name        = %q
  server_type = "small"
  image       = "ubuntu"
  location    = "eu-1"
  user_data   = %q
  %s
}`, name, image, net)
	}
	p.run(
		resource.TestStep{Config: srv("web", "#!/bin/sh\necho 2\n", "ipv4_enabled = false\n ipv4_primary_ip_id = nebla_primary_ip.a.id"),
			ExpectError: fails("Conflicting settings")},
		resource.TestStep{Config: srv("web", "#!/bin/sh\n", "ipv4_primary_ip_id = nebla_primary_ip.a.id"), Check: all(
			pair(web, "ipv4_address", "nebla_primary_ip.a", "ip_address"), attr("nebla_primary_ip.a", "auto_delete", "false"))},
		resource.TestStep{Config: srv("web", "#!/bin/sh\n", "ipv4_primary_ip_id = nebla_primary_ip.b.id"),
			ConfigPlanChecks: action(web, plancheck.ResourceActionUpdate),
			Check:            all(pair(web, "ipv4_address", "nebla_primary_ip.b", "ip_address"), attr(web, "status", "running"))},
		// Replacing the server keeps the address.
		resource.TestStep{Config: srv("web", "#!/bin/sh\necho 2\n", "ipv4_primary_ip_id = nebla_primary_ip.b.id"),
			ConfigPlanChecks: action(web, plancheck.ResourceActionReplace),
			Check:            pair(web, "ipv4_address", "nebla_primary_ip.b", "ip_address")},
		resource.TestStep{Config: srv("web", "#!/bin/sh\necho 2\n", "ipv4_enabled = false\n ipv6_enabled = true"),
			ConfigPlanChecks: action(web, plancheck.ResourceActionUpdate),
			Check:            all(noAttr(web, "ipv4_address"), resource.TestCheckResourceAttrSet(web, "ipv6_address"), attr(web, "status", "running"))},
		// Leaving the settings out keeps what the server has.
		resource.TestStep{Config: srv("web", "#!/bin/sh\necho 2\n", ""), PlanOnly: true},
		resource.TestStep{ResourceName: "nebla_primary_ip.a", ImportState: true, ImportStateId: "keep-a", ImportStateVerify: true},
	)
}

func TestServerImportExisting(t *testing.T) {
	p := newPanel(t)
	s := p.server("old")
	cfg := `
resource "nebla_server" "web" {
  name        = "old"
  server_type = "small"
  image       = "ubuntu"
  location    = "eu-1"
  user_data   = %q
}`
	first, second := fmt.Sprintf(cfg, "#!/bin/sh\n"), fmt.Sprintf(cfg, "#!/bin/sh\necho new\n")
	same := func(want bool) resource.TestCheckFunc {
		return check(func() error {
			if got := p.get("old").ID == s.ID; got != want {
				return fmt.Errorf("kept the server: %v, want %v", got, want)
			}
			return nil
		})
	}
	p.run(
		resource.TestStep{Config: first, ResourceName: web, ImportState: true, ImportStateId: fmt.Sprint(s.ID), ImportStatePersist: true},
		resource.TestStep{Config: first, ConfigPlanChecks: action(web, plancheck.ResourceActionUpdate), Check: same(true)},
		resource.TestStep{Config: first, PlanOnly: true},
		resource.TestStep{Config: second, ConfigPlanChecks: action(web, plancheck.ResourceActionReplace), Check: same(false)},
	)
}

func TestServerDeletedOutside(t *testing.T) {
	p := newPanel(t)
	cfg := `
resource "nebla_server" "web" {
  name        = "gone"
  server_type = "small"
  image       = "ubuntu"
  location    = "eu-1"
}`
	p.run(
		resource.TestStep{Config: cfg},
		resource.TestStep{PreConfig: func() {
			ctx := context.Background()
			a, err := p.c.Servers.Delete(ctx, p.get("gone").ID)
			if err == nil {
				err = p.c.Actions.WaitFor(ctx, []nebla.Action{*a}, nebla.PollInterval(poll))
			}
			if err != nil {
				t.Fatal(err)
			}
		}, Config: cfg, ConfigPlanChecks: action(web, plancheck.ResourceActionCreate), Check: attr(web, "status", "running")},
	)
}

// A network in use can only be replaced when the new one is made first.
func TestReplaceNetworkInUse(t *testing.T) {
	p := newPanel(t)
	cfg := func(name, cidr string) string {
		return fmt.Sprintf(`
resource "nebla_network" "n" {
  name     = %q
  location = "eu-1"
  ip_range = %q
  lifecycle { create_before_destroy = true }
}`, name, cidr) + oneServer("small", "networks = [{ network_id = nebla_network.n.id }]")
	}
	p.run(
		resource.TestStep{Config: cfg("a", "10.60.0.0/24")},
		resource.TestStep{Config: cfg("b", "10.61.0.0/24"), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction("nebla_network.n", plancheck.ResourceActionCreateBeforeDestroy),
			plancheck.ExpectResourceAction(web, plancheck.ResourceActionUpdate)}},
			Check: all(attr(web, "networks.#", "1"), pair(web, "networks.0.network_id", "nebla_network.n", "id"),
				resource.TestMatchResourceAttr(web, "networks.0.ip", fails(`^10\.61\.`)))},
	)
}

func TestServerRootPassword(t *testing.T) {
	p := newPanel(t)
	cfg := func(name, extra string) string {
		return fmt.Sprintf(`
resource "nebla_ssh_key" "k" {
  name       = "laptop"
  public_key = %q
}
resource "nebla_server" "web" {
  name        = %q
  server_type = "small"
  image       = "ubuntu"
  location    = "eu-1"
  %s
}`, key1, name, extra)
	}
	var first string
	is := func(want func(string) bool) resource.TestCheckFunc {
		return resource.TestCheckResourceAttrWith(web, "root_password", func(v string) error {
			if !want(v) {
				return errors.New("unexpected root password")
			}
			return nil
		})
	}
	p.run(
		resource.TestStep{Config: cfg("web", ""), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectSensitiveValue(web, tfjsonpath.New("root_password"))}},
			Check: is(func(v string) bool { first = v; return len(v) >= 12 })},
		resource.TestStep{Config: cfg("web", ""), PlanOnly: true},
		resource.TestStep{Config: cfg("web-2", ""), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction(web, plancheck.ResourceActionUpdate), knownPassword{}}},
			Check: is(func(v string) bool { return v == first })},
		// A replaced server has a new password.
		resource.TestStep{Config: cfg("web-2", `user_data = "#cloud-config\npackages: [nginx]\n"`),
			ConfigPlanChecks: action(web, plancheck.ResourceActionReplace),
			Check:            is(func(v string) bool { return len(v) >= 12 && v != first })},
		resource.TestStep{Config: cfg("web-2", "ssh_keys = [nebla_ssh_key.k.name]"),
			ConfigPlanChecks: action(web, plancheck.ResourceActionReplace), Check: noAttr(web, "root_password")},
		resource.TestStep{Config: cfg("web-3", "ssh_keys = [nebla_ssh_key.k.name]"), ConfigPlanChecks: resource.ConfigPlanChecks{
			PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(web, plancheck.ResourceActionUpdate), knownPassword{}}},
			Check: noAttr(web, "root_password")},
	)
}

// knownPassword checks that an update does not plan a new root password.
type knownPassword struct{}

func (knownPassword) CheckPlan(_ context.Context, req plancheck.CheckPlanRequest, resp *plancheck.CheckPlanResponse) {
	for _, rc := range req.Plan.ResourceChanges {
		if rc.Address != web {
			continue
		}
		if m, _ := rc.Change.AfterUnknown.(map[string]any); m["root_password"] == true {
			resp.Error = errors.New("root_password is planned as unknown")
		}
	}
}
