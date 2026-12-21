// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: AGPL-3.0-only

package tfacctest

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const twoServers = `
resource "nebla_server" "web" {
  count       = 2
  name        = "web-${count.index}"
  server_type = "small"
  image       = "ubuntu"
  location    = "eu-1"
  labels      = { role = "web" }
}
`

func TestVolumes(t *testing.T) {
	p := newPanel(t)
	vol := func(size int, extra string) string {
		return twoServers + fmt.Sprintf(`
resource "nebla_volume" "data" {
  name = "data"
  size = %d
  %s
}`, size, extra)
	}
	const data = "nebla_volume.data"
	// Three volumes at once on one server: the panel takes one action at a time, so the provider has to wait its turn.
	many := `
resource "nebla_volume" "many" {
  count     = 3
  name      = "many-${count.index}"
  size      = 10
  server_id = nebla_server.web[0].id
}`
	p.run(
		resource.TestStep{Config: vol(20, ""), ExpectError: fails("Missing location")},
		resource.TestStep{Config: vol(10, "server_id = nebla_server.web[0].id") + many, Check: all(
			pair(data, "server_id", "nebla_server.web.0", "id"), attr(data, "location", "eu-1"), resource.TestCheckResourceAttrSet(data, "linux_device"),
			pair("nebla_volume.many.2", "server_id", "nebla_server.web.0", "id"))},
		resource.TestStep{Config: vol(20, "server_id = nebla_server.web[1].id"), ConfigPlanChecks: action(data, plancheck.ResourceActionUpdate),
			Check: all(attr(data, "size", "20"), pair(data, "server_id", "nebla_server.web.1", "id"))},
		resource.TestStep{Config: vol(10, "server_id = nebla_server.web[1].id"), ExpectError: fails("Volumes can only grow")},
		resource.TestStep{Config: vol(20, `location = "eu-1"`), ConfigPlanChecks: action(data, plancheck.ResourceActionUpdate), Check: noAttr(data, "server_id")},
		resource.TestStep{ResourceName: data, ImportState: true, ImportStateId: "data", ImportStateVerify: true},
	)
}

// Replacing a server moves its volume, floating IP and firewall to the new one.
func TestReplacedServerKeepsAttachments(t *testing.T) {
	p := newPanel(t)
	cfg := func(data string) string {
		return oneServer("small", fmt.Sprintf("user_data = %q", data)) + `
resource "nebla_volume" "v" {
  name      = "v"
  size      = 10
  server_id = nebla_server.web.id
}
resource "nebla_floating_ip" "f" {
  type      = "ipv4"
  server_id = nebla_server.web.id
}
resource "nebla_firewall" "w" {
  name       = "w"
  server_ids = [nebla_server.web.id]
}`
	}
	attached := all(pair("nebla_volume.v", "server_id", web, "id"), pair("nebla_floating_ip.f", "server_id", web, "id"),
		resource.TestCheckTypeSetElemAttrPair("nebla_firewall.w", "server_ids.*", web, "id"))
	p.run(
		resource.TestStep{Config: cfg("#!/bin/sh\n"), Check: attached},
		resource.TestStep{Config: cfg("#!/bin/sh\necho 2\n"), Check: attached, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction(web, plancheck.ResourceActionReplace),
			plancheck.ExpectResourceAction("nebla_volume.v", plancheck.ResourceActionUpdate),
			plancheck.ExpectResourceAction("nebla_floating_ip.f", plancheck.ResourceActionUpdate)}}},
	)
}

func TestFirewalls(t *testing.T) {
	p := newPanel(t)
	const fw = "nebla_firewall.fw"
	cfg := func(body string) string {
		return twoServers + "resource \"nebla_firewall\" \"fw\" {\n name = \"fw\"\n" + body + "\n}"
	}
	// Written differently from how the panel stores them, to prove that no diff comes back.
	rules := `rules = [
    { direction = "in", protocol = "tcp", port = "22", source_ips = ["10.1.2.3/8", "::/0"], description = "ssh" },
    { direction = "out", protocol = "icmp", destination_ips = ["0.0.0.0/0"] },
  ]`
	covered := func(want int) resource.TestCheckFunc {
		return check(func() error {
			got := 0
			for _, n := range []string{"web-0", "web-1"} {
				got += len(p.get(n).Firewalls)
			}
			if got != want {
				return fmt.Errorf("the firewall covers %d servers, want %d", got, want)
			}
			return nil
		})
	}
	p.run(
		resource.TestStep{Config: cfg(`rules = [{ direction = "in", protocol = "tcp", source_ips = ["::/0"] }]`), ExpectError: fails("Missing port")},
		resource.TestStep{Config: cfg(`rules = [{ direction = "in", protocol = "icmp", destination_ips = ["::/0"] }]`), ExpectError: fails("Missing source_ips")},
		resource.TestStep{Config: cfg(`rules = [{ direction = "in", protocol = "icmp", source_ips = ["1.2.3.4"] }]`), ExpectError: fails("Invalid IP range")},
		resource.TestStep{Config: cfg(rules + "\n server_ids = [nebla_server.web[0].id]"), Check: all(attr(fw, "rules.#", "2"), covered(1))},
		resource.TestStep{Config: cfg(rules + "\n label_selectors = [\"role = web\"]"), ConfigPlanChecks: action(fw, plancheck.ResourceActionUpdate), Check: covered(2)},
		resource.TestStep{ResourceName: fw, ImportState: true, ImportStateId: "fw", ImportStateVerify: true,
			ImportStateVerifyIgnore: []string{"label_selectors", "rules"}},
		resource.TestStep{Config: cfg(""), Check: all(noAttr(fw, "rules.#"), covered(0))},
	)
}

func TestFloatingIPs(t *testing.T) {
	p := newPanel(t)
	const ip = "nebla_floating_ip.vip"
	cfg := func(body string) string {
		return twoServers + "resource \"nebla_floating_ip\" \"vip\" {\n type = \"ipv4\"\n" + body + "\n}"
	}
	p.run(
		resource.TestStep{Config: cfg("server_id = nebla_server.web[0].id"), Check: all(
			pair(ip, "server_id", "nebla_server.web.0", "id"), attr(ip, "location", "eu-1"), resource.TestCheckResourceAttrSet(ip, "name"),
			resource.TestMatchResourceAttr(ip, "ip_address", fails(`^10\.0\.0\.[0-9]+$`)))},
		resource.TestStep{Config: cfg("server_id = nebla_server.web[1].id\n name = \"vip\"\n labels = { a = \"b\" }"),
			ConfigPlanChecks: action(ip, plancheck.ResourceActionUpdate), Check: all(attr(ip, "name", "vip"), pair(ip, "server_id", "nebla_server.web.1", "id"))},
		resource.TestStep{Config: cfg("location = \"eu-1\"\n labels = {}"), Check: all(noAttr(ip, "server_id"), attr(ip, "labels.%", "0"))},
		resource.TestStep{ResourceName: ip, ImportState: true, ImportStateId: "vip", ImportStateVerify: true, ImportStateVerifyIgnore: []string{"labels"}},
	)
}

func TestSnapshots(t *testing.T) {
	p := newPanel(t)
	s := p.server("source")
	p.bootDisk(s.ID)
	const snap = "nebla_snapshot.s"
	cfg := func(desc string) string {
		return fmt.Sprintf(`
resource "nebla_snapshot" "s" {
  server_id   = %d
  name        = "golden"
  description = %q
}`, s.ID, desc)
	}
	p.run(
		resource.TestStep{Config: `resource "nebla_snapshot" "s" { url = "https://example.com/a.qcow2" }`, ExpectError: fails("Missing location")},
		resource.TestStep{Config: cfg("before"), Check: all(attr(snap, "location", "eu-1"), resource.TestCheckResourceAttrSet(snap, "size"))},
		resource.TestStep{Config: cfg("after"), ConfigPlanChecks: action(snap, plancheck.ResourceActionUpdate), Check: attr(snap, "description", "after")},
		resource.TestStep{ResourceName: snap, ImportState: true, ImportStateId: "golden", ImportStateVerify: true},
	)
}

func TestNamesAndLookups(t *testing.T) {
	p := newPanel(t)
	p.server("existing")
	cfg := func(name string) string {
		return fmt.Sprintf(`
resource "nebla_ssh_key" "k" {
  name       = %q
  public_key = %q
}
resource "nebla_network" "n" {
  name     = %q
  location = "eu-1"
}
data "nebla_location" "l" { name = "eu-1" }
data "nebla_location" "by_id" { id = data.nebla_location.l.id }
data "nebla_server_type" "t" { name = "small" }
data "nebla_image" "i" { name = "ubuntu" }
data "nebla_server" "s" { name = "existing" }
data "nebla_ssh_key" "k" { id = nebla_ssh_key.k.id }
data "nebla_network" "n" { id = nebla_network.n.id }
data "nebla_locations" "all" {}
data "nebla_server_types" "all" {}
data "nebla_images" "all" {}
`, name, key1, name)
	}
	p.run(
		resource.TestStep{Config: cfg("one"), Check: all(
			attr("data.nebla_location.by_id", "name", "eu-1"), attr("data.nebla_server_type.t", "cores", "2"),
			resource.TestCheckResourceAttrSet("data.nebla_image.i", "id"), attr("data.nebla_server.s", "status", "running"),
			pair("data.nebla_ssh_key.k", "fingerprint", "nebla_ssh_key.k", "fingerprint"), pair("data.nebla_network.n", "ip_range", "nebla_network.n", "ip_range"),
			attr("data.nebla_locations.all", "locations.#", "1"), attr("data.nebla_server_types.all", "server_types.#", "2"),
			attr("data.nebla_images.all", "images.0.name", "ubuntu"))},
		resource.TestStep{Config: cfg("two"), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction("nebla_ssh_key.k", plancheck.ResourceActionUpdate),
			plancheck.ExpectResourceAction("nebla_network.n", plancheck.ResourceActionUpdate)}},
			Check: func(*terraform.State) error { return nil }},
		resource.TestStep{ResourceName: "nebla_ssh_key.k", ImportState: true, ImportStateId: "two", ImportStateVerify: true},
		resource.TestStep{ResourceName: "nebla_network.n", ImportState: true, ImportStateId: "two", ImportStateVerify: true},
		resource.TestStep{ResourceName: "nebla_network.n", ImportState: true, ImportStateId: "nope", ExpectError: fails("Cannot import")},
		resource.TestStep{Config: `data "nebla_image" "x" { name = "nope" }`, ExpectError: fails("Cannot read nebla_image")},
	)
}
