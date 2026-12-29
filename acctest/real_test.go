// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: AGPL-3.0-only

//go:build e2e

// Only point these at a disposable or nested Proxmox VE, one run at a time: they create and destroy real VMs.
package tfacctest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/nebla-cloud/nebla/internal/catalog"
	"github.com/nebla-cloud/nebla/internal/ent/server"
	"github.com/nebla-cloud/nebla/internal/ent/vnetslot"
	"github.com/nebla-cloud/nebla/internal/httpapi"
	"github.com/nebla-cloud/nebla/internal/jobs"
	"github.com/nebla-cloud/nebla/internal/pve/fake"
	"github.com/nebla-cloud/nebla/internal/servers"
	"github.com/nebla-cloud/nebla/internal/snapshots"
	"github.com/nebla-cloud/nebla/internal/testutil"
	"github.com/nebla-cloud/nebla/internal/volumes"
	"github.com/nebla-cloud/nebla/sdk/nebla"
	"github.com/nebla-cloud/terraform-provider-nebla/provider"
)

const (
	realZone = "nbtf"
	realVNet = "nbt1"
)

type realPanel struct {
	*panel
	host, key, pub string
}

func (p *realPanel) sh(cmd string) (string, error) {
	return sshRun(2*time.Minute, "-o", "ConnectTimeout=10", p.host, cmd)
}

// guest runs cmd in the VM at ip, going through the Proxmox host.
func (p *realPanel) guest(ip, cmd string) (string, error) {
	return sshRun(time.Minute, "-o", "ConnectTimeout=5", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"-i", p.key, "-J", p.host, "debian@"+ip, cmd)
}

func sshRun(limit time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ssh", append([]string{"-n", "-o", "BatchMode=yes", "-o", "LogLevel=ERROR"}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// want retries cmd in the guest until it prints exactly out.
func (p *realPanel) want(ip, cmd, out string) error {
	var got string
	var err error
	for deadline := time.Now().Add(4 * time.Minute); time.Now().Before(deadline); time.Sleep(3 * time.Second) {
		if got, err = p.guest(ip, cmd); err == nil && got == out {
			p.t.Logf("guest %s: %s -> %s", ip, cmd, got)
			return nil
		}
	}
	return fmt.Errorf("guest %s: %s printed %q (%v), want %q", ip, cmd, got, err, out)
}

// passwordLogin retries until root's first password is accepted, which sshd answers by asking for a new one.
func (p *realPanel) passwordLogin(ip, password string) error {
	askpass := filepath.Join(p.t.TempDir(), "askpass")
	if err := os.WriteFile(askpass, []byte("#!/bin/sh\nprintf '%s\\n' \"$E2E_GUEST_PASSWORD\"\n"), 0o700); err != nil {
		return err
	}
	var out []byte
	for deadline := time.Now().Add(4 * time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Second) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, "ssh", "-n", "-o", "ConnectTimeout=5", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
			"-o", "PreferredAuthentications=password", "-o", "NumberOfPasswordPrompts=1", "-J", p.host, "root@"+ip, "true")
		cmd.Env = append(os.Environ(), "SSH_ASKPASS="+askpass, "SSH_ASKPASS_REQUIRE=force", "E2E_GUEST_PASSWORD="+password)
		out, _ = cmd.CombinedOutput()
		cancel()
		if strings.Contains(string(out), "Password change required") {
			return nil
		}
	}
	return fmt.Errorf("root can't log in to %s with the password in the state: %s", ip, out)
}

// inventory lists everything a run could leave on the host.
func (p *realPanel) inventory() string {
	out, err := p.sh(`cd /etc/pve && ls qemu-server/ firewall/ && cat firewall/cluster.fw; cat sdn/zones.cfg sdn/vnets.cfg sdn/subnets.cfg 2>/dev/null
lvs --noheadings -o lv_name | sort; pvesm list local; grep '^role:' /etc/pve/user.cfg | sort; ip -br link | awk '{print $1}'`)
	require.NoError(p.t, err, out)
	return out
}

func (p *realPanel) dropSDN() {
	for _, c := range []string{"vnets/" + realVNet, "zones/" + realZone} {
		_, _ = p.sh("pvesh delete /cluster/sdn/" + c)
	}
	if out, err := p.sh("pvesh set /cluster/sdn"); err != nil {
		p.t.Errorf("cleanup: apply SDN: %v: %s", err, out)
	}
}

// sweep deletes what a failed run left in the panel, so nothing stays on the host.
func (p *realPanel) sweep() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	del := func(what string, a *nebla.Action, err error) {
		p.t.Logf("cleanup: %s was left behind", what)
		if err == nil && a != nil {
			err = p.c.Actions.WaitFor(ctx, []nebla.Action{*a})
		}
		if err != nil {
			p.t.Errorf("cleanup: %s: %v", what, err)
		}
	}
	// A cancelled apply may still have actions running.
	for ; ctx.Err() == nil; time.Sleep(2 * time.Second) {
		as, err := p.c.Actions.All(ctx, nebla.ActionListOpts{})
		busy := err != nil
		for _, a := range as {
			busy = busy || a.Status == nebla.ActionStatusRunning
		}
		if !busy {
			break
		}
	}
	ss, err := p.c.Servers.All(ctx, nebla.ServerListOpts{})
	require.NoError(p.t, err)
	for _, s := range ss {
		a, err := p.c.Servers.Delete(ctx, s.ID)
		del("server "+s.Name, a, err)
	}
	vs, err := p.c.Volumes.All(ctx, nebla.VolumeListOpts{})
	require.NoError(p.t, err)
	for _, v := range vs {
		a, err := p.c.Volumes.Delete(ctx, v.ID)
		del("volume "+v.Name, a, err)
	}
	sn, err := p.c.Snapshots.All(ctx, nebla.SnapshotListOpts{})
	require.NoError(p.t, err)
	for _, s := range sn {
		a, err := p.c.Snapshots.Delete(ctx, s.ID)
		del("snapshot "+s.Name, a, err)
	}
}

func newRealPanel(t *testing.T) *realPanel {
	t.Helper()
	need := func(k string) string {
		v := os.Getenv(k)
		if v == "" {
			t.Fatalf("%s is required; see the panel's README for the end-to-end settings", k)
		}
		return v
	}
	base := need("E2E_PVE_URL")
	u, err := url.Parse(base)
	require.NoError(t, err)
	p := &realPanel{panel: &panel{t: t}, host: "root@" + u.Hostname()}
	before := p.inventory()
	require.NotContains(t, before, realVNet, "an earlier run left its network behind")
	t.Cleanup(func() {
		after := p.inventory()
		for deadline := time.Now().Add(time.Minute); after != before && time.Now().Before(deadline); time.Sleep(5 * time.Second) {
			after = p.inventory()
		}
		if after != before {
			t.Errorf("the host is not as it was.\nbefore:\n%s\nafter:\n%s", before, after)
			return
		}
		t.Log("the host is exactly as it was")
	})

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	blk, err := ssh.MarshalPrivateKey(priv, "")
	require.NoError(t, err)
	p.key = filepath.Join(t.TempDir(), "key")
	require.NoError(t, os.WriteFile(p.key, pem.EncodeToMemory(blk), 0o600))
	pk, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	p.pub = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk)))

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	app := testutil.NewAppWithWorkers(t, func(w *river.Workers, d *httpapi.Deps, _ *fake.Server) {
		servers.RegisterWorkers(w, servers.WorkerOptions{SQL: d.SQL, Ent: d.Ent, Catalog: d.Catalog, Bus: d.Bus, Logger: log,
			PollInterval: time.Second, Jobs: func() *jobs.Jobs { return d.Jobs }})
		volumes.RegisterWorkers(w, volumes.WorkerOptions{SQL: d.SQL, Ent: d.Ent, Catalog: d.Catalog, Bus: d.Bus, Logger: log})
		snapshots.RegisterWorkers(w, snapshots.WorkerOptions{SQL: d.SQL, Ent: d.Ent, Catalog: d.Catalog, Bus: d.Bus, Logger: log,
			PollInterval: time.Second})
	}, func(d *httpapi.Deps) {
		d.Logger = log
		d.ProjectHooks, d.CatalogHooks = httpapi.ServerHooks(d.ProjectHooks, d.CatalogHooks)
		d.Catalog = catalog.New(d.SQL, d.Ent, catalog.Options{SecretKey: []byte(testutil.SecretKey), PollInterval: time.Second, Hooks: d.CatalogHooks})
	})
	const email = "e2e-terraform@example.com"
	res := app.PostJSON("/v1/setup", map[string]string{"email": email, "password": testutil.Password, "name": "e2e"})
	require.Equal(t, http.StatusCreated, res.StatusCode, app.Body(res))
	admin := app.Login(email)
	send := func(path string, body any) {
		t.Helper()
		res := admin.Send(http.MethodPost, path, body)
		b := app.Body(res)
		require.Equal(t, http.StatusCreated, res.StatusCode, "%s: %s", path, b)
	}
	ctx := context.Background()
	send("/v1/admin/locations", map[string]any{"name": "eu-1", "disk_storage": "local-lvm", "iso_storage": "local", "import_storage": "local",
		"pve": map[string]any{"url": base, "token_id": need("E2E_PVE_TOKEN_ID"), "token_secret": need("E2E_PVE_SECRET"),
			"ca_fingerprint": need("E2E_PVE_FINGERPRINT")}})
	loc := app.Ent.Location.Query().OnlyX(ctx).ID
	send("/v1/admin/server_types", map[string]any{"name": "small", "cores": 1, "memory_mb": 1024, "disk_gb": 10})
	send("/v1/admin/server_types", map[string]any{"name": "large", "cores": 2, "memory_mb": 1536, "disk_gb": 12})
	vmid, err := strconv.Atoi(need("E2E_TEMPLATE_VMID"))
	require.NoError(t, err)
	send("/v1/admin/images", map[string]any{"name": "debian", "os_flavor": "debian", "os_version": "13",
		"templates": []map[string]any{{"location_id": loc, "node": need("E2E_NODE"), "vmid": vmid}}})
	first, last, _ := strings.Cut(need("E2E_RANGE"), "-")
	send("/v1/admin/ip_pools", map[string]any{"location_id": loc, "family": "ipv4", "bridge": need("E2E_BRIDGE"), "cidr": need("E2E_POOL_CIDR"),
		"gateway": need("E2E_GATEWAY"), "dns": []string{"1.1.1.1"}, "range_start": first, "range_end": last})

	proj := admin.CreateProject("e2e")
	token := admin.WithProject(proj).CreateToken(proj, "read_write")
	t.Setenv("NEBLA_ENDPOINT", app.URL)
	t.Setenv("NEBLA_TOKEN", token)
	p.c = nebla.NewClient(nebla.WithEndpoint(app.URL), nebla.WithToken(token))
	p.env = &testutil.ServerEnv{App: app, Admin: admin, Location: loc, Project: proj}

	t.Cleanup(p.dropSDN)
	for _, c := range []string{"create /cluster/sdn/zones --type simple --ipam pve --zone " + realZone,
		"create /cluster/sdn/vnets --zone " + realZone + " --vnet " + realVNet, "set /cluster/sdn"} {
		out, err := p.sh("pvesh " + c)
		require.NoError(t, err, out)
	}
	require.NoError(t, app.Ent.Location.UpdateOneID(loc).SetSdnZone(realZone).SetSdnAuditOk(true).SetFirewallEnabled(true).Exec(ctx))
	_, err = app.Ent.VNetSlot.Create().SetLocationID(loc).SetVnet(realVNet).SetZone(realZone).SetZoneType("simple").SetMtu(1500).
		SetState(vnetslot.StateFree).Save(ctx)
	require.NoError(t, err)
	t.Cleanup(p.sweep)
	return p
}

// run uses the provider exactly as released, with its own polling.
func (p *realPanel) run(steps ...resource.TestStep) {
	p.t.Helper()
	for i := range steps {
		n, pre := i+1, steps[i].PreConfig
		steps[i].PreConfig = func() {
			p.t.Logf("%s step %d", time.Now().Format(time.TimeOnly), n)
			if pre != nil {
				pre()
			}
		}
	}
	resource.Test(p.t, resource.TestCase{
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
			"nebla": providerserver.NewProtocol6WithError(provider.New("test")()),
		},
		Steps: steps,
	})
}

func (p *realPanel) ip(name string) string { return p.get(name).PublicNet.IPv4.IP }

func (p *realPanel) vmConfig(name, field string) (string, error) {
	vmid := *p.env.App.Ent.Server.Query().Where(server.ID(p.get(name).ID)).OnlyX(context.Background()).Vmid
	return p.sh(fmt.Sprintf("qm config %d | sed -n 's/^%s: //p'", vmid, field))
}

func TestRealProxmox(t *testing.T) {
	p := newRealPanel(t)
	cfg := func(typ, ip, holder, ports, extra string) string {
		return fmt.Sprintf(`
resource "nebla_ssh_key" "k" {
  name       = "e2e"
  public_key = %q
}
resource "nebla_network" "back" {
  name     = "back"
  location = "eu-1"
  ip_range = "10.50.0.0/24"
}
resource "nebla_firewall" "fw" {
  name  = "web"
  rules = [for p in %s : { direction = "in", protocol = "tcp", port = p, source_ips = ["0.0.0.0/0"] }]
}
resource "nebla_primary_ip" "a" {
  type     = "ipv4"
  location = "eu-1"
}
resource "nebla_primary_ip" "b" {
  type     = "ipv4"
  location = "eu-1"
}
resource "nebla_server" "web" {
  name               = "web"
  server_type        = %q
  image              = "debian"
  location           = "eu-1"
  ssh_keys           = [nebla_ssh_key.k.name]
  user_data          = "#cloud-config\nwrite_files:\n  - path: /etc/from-terraform\n    content: hello\n"
  labels             = { role = "web" }
  firewall_ids       = [nebla_firewall.fw.id]
  networks           = [{ network_id = nebla_network.back.id, ip = "10.50.0.10" }]
  ipv4_primary_ip_id = nebla_primary_ip.%s.id
}
resource "nebla_server" "db" {
  name        = "db"
  server_type = "small"
  image       = "debian"
  location    = "eu-1"
  ssh_keys    = [nebla_ssh_key.k.name]
  networks    = [{ network_id = nebla_network.back.id, ip = "10.50.0.20" }]
}
resource "nebla_volume" "data" {
  name      = "data"
  size      = 11
  server_id = nebla_server.%s.id
}
resource "nebla_floating_ip" "vip" {
  name      = "vip"
  type      = "ipv4"
  server_id = nebla_server.%s.id
}
%s`, p.pub, ports, typ, ip, holder, holder, extra)
	}
	const disks = "lsblk -dnb -o SIZE | grep -c '^ *11811160064$'"
	open := func(want string) error {
		var out string
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
			out, _ = p.sh(fmt.Sprintf("curl -s -m 3 -o /dev/null -w '%%{http_code}' http://%s:8080/etc/from-terraform", p.ip("web")))
			if out == want {
				return nil
			}
		}
		return fmt.Errorf("port 8080 answered %q, want %q", out, want)
	}
	const serve = "sudo systemctl reset-failed web8080 2>/dev/null; systemctl is-active -q web8080 || sudo systemd-run -q --unit web8080 python3 -m http.server 8080 --directory /; systemctl is-active web8080"
	var id, boot string
	sameServer := resource.TestCheckResourceAttrWith(web, "id", func(v string) error {
		if v != id {
			return fmt.Errorf("the server was replaced")
		}
		return nil
	})
	const snap = `
resource "nebla_snapshot" "golden" {
  name      = "golden"
  server_id = nebla_server.db.id
}
resource "nebla_server" "copy" {
  name        = "copy"
  server_type = "small"
  snapshot    = nebla_snapshot.golden.id
  ssh_keys    = [nebla_ssh_key.k.name]
}
`
	const old = `
resource "nebla_server" "old" {
  name        = "old"
  server_type = "small"
  image       = "debian"
  location    = "eu-1"
  networks    = [{ network_id = nebla_network.back.id }]
}
`
	var oldID int64
	p.run(
		resource.TestStep{Config: cfg("small", "a", "web", `["22"]`, ""), Check: all(
			attr(web, "status", "running"), pair(web, "ipv4_address", "nebla_primary_ip.a", "ip_address"),
			resource.TestCheckResourceAttrWith(web, "id", func(v string) error { id = v; return nil }),
			check(func() error {
				return p.want(p.ip("web"), "cat /etc/from-terraform; echo; hostname; nproc", "hello\nweb\n1")
			}),
			check(func() error { return p.want(p.ip("web"), disks, "1") }),
			check(func() error { return p.want(p.ip("db"), "sudo touch /etc/kept; sync; hostname", "db") }),
			check(func() error { return p.want(p.ip("web"), "ping -c1 -W2 10.50.0.20 >/dev/null && echo up", "up") }),
			check(func() error { return p.want(p.ip("web"), serve, "active") }),
			check(func() error { return open("000") }),
			check(func() (err error) {
				boot, err = p.guest(p.ip("web"), "cat /proc/sys/kernel/random/boot_id")
				return err
			}))},
		// A rule change applies to the running server.
		resource.TestStep{Config: cfg("small", "a", "web", `["22", "8080"]`, ""), Check: all(sameServer,
			check(func() error { return open("200") }),
			check(func() error { return p.want(p.ip("web"), "cat /proc/sys/kernel/random/boot_id", boot) }))},
		// A new type restarts the server; its disk and files stay.
		resource.TestStep{Config: cfg("large", "a", "web", `["22", "8080"]`, ""), ConfigPlanChecks: action(web, plancheck.ResourceActionUpdate),
			Check: all(sameServer, attr(web, "status", "running"),
				check(func() error {
					return p.want(p.ip("web"), "cat /etc/from-terraform; echo; hostname; nproc", "hello\nweb\n2")
				}))},
		// A new address, and the volume and floating IP move to the other server.
		resource.TestStep{Config: cfg("large", "b", "db", `["22", "8080"]`, ""), ConfigPlanChecks: action(web, plancheck.ResourceActionUpdate),
			Check: all(sameServer, pair(web, "ipv4_address", "nebla_primary_ip.b", "ip_address"), attr(web, "status", "running"),
				pair("nebla_floating_ip.vip", "server_id", "nebla_server.db", "id"),
				check(func() error { return p.want(p.ip("web"), "hostname; "+disks+" || true", "web\n0") }),
				check(func() error { return p.want(p.ip("db"), "hostname; "+disks, "db\n1") }))},
		resource.TestStep{ResourceName: web, ImportState: true, ImportStateId: "web", ImportStateVerify: true,
			ImportStateVerifyIgnore: []string{"ssh_keys", "user_data", "upgrade_disk", "networks", "firewall_ids"}},
		// A snapshot, and a server built from it.
		resource.TestStep{Config: cfg("large", "b", "db", `["22", "8080"]`, snap), Check: all(
			attr("nebla_server.copy", "status", "running"),
			check(func() error { return p.want(p.ip("copy"), "ls /etc/kept; hostname", "/etc/kept\ncopy") }))},
		// The copy goes, and a server made outside Terraform comes under it unchanged.
		resource.TestStep{Config: cfg("large", "b", "db", `["22", "8080"]`, "")},
		resource.TestStep{PreConfig: func() {
			ctx := context.Background()
			res, err := p.c.Servers.Create(ctx, nebla.ServerCreateOpts{Name: "old", ServerType: "small", Image: "debian", Location: "eu-1",
				Networks: []nebla.ServerNetworkOpts{{Network: "back", IP: "10.50.0.77"}}})
			require.NoError(t, err)
			require.NoError(t, p.c.Actions.WaitFor(ctx, append([]nebla.Action{res.Action}, res.NextActions...)))
			oldID = res.Server.ID
		}, Config: cfg("large", "b", "db", `["22", "8080"]`, old+`
import {
  to = nebla_server.old
  id = "old"
}`), ConfigPlanChecks: action("nebla_server.old", plancheck.ResourceActionUpdate), Check: all(
			attr("nebla_server.old", "status", "running"), attr("nebla_server.old", "networks.0.ip", "10.50.0.77"),
			check(func() error {
				if s := p.get("old"); s.ID != oldID || len(s.PrivateNet) != 1 || s.PrivateNet[0].IP != "10.50.0.77" {
					return fmt.Errorf("the import changed the server: %+v", s)
				}
				return nil
			}))},
	)
}

// A type change straight after create reaches a guest that is still booting, and its root password still works.
func TestRealResizeWhileBooting(t *testing.T) {
	p := newRealPanel(t)
	cfg := func(typ string) string {
		return fmt.Sprintf(`
resource "nebla_server" "web" {
  name        = "web"
  server_type = %q
  image       = "debian"
  location    = "eu-1"
}`, typ)
	}
	p.run(
		resource.TestStep{Config: cfg("small")},
		resource.TestStep{Config: cfg("large"), Check: all(attr(web, "status", "running"), attr(web, "cores", "2"),
			check(func() error {
				if v, err := p.vmConfig("web", "cores"); err != nil || v != "2" {
					return fmt.Errorf("the VM has %q cores (%v)", v, err)
				}
				return nil
			}),
			resource.TestCheckResourceAttrWith(web, "root_password", func(v string) error { return p.passwordLogin(p.ip("web"), v) }))},
	)
}
