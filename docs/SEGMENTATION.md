# Network segmentation for CloudManager clusters

The simplest setup puts the proxies, the cluster nodes and their hosts on
one flat network. That is easy, but a compromised tenant stack or proxy
can then reach every other node, its SSH, the hypervisor and the BMCs.
This guide splits the cluster into segments and describes what RMMagic
itself does to keep traffic inside them.

A diagram of both environments is in the artifact *Cluster network
segmentation* (lab with Incus, production with HP DL380).

## The wizard

**CloudManager › Clusters › (cluster) › Segmentation** walks through the
setup:

1. **Network**: physical servers or Incus lab, the VLAN and subnet of each
   segment, bond ports or the Incus trunk NIC.
2. **Servers**: an address per server (proxies in the DMZ, nodes in the
   backend and backup segments) and the floating IP; *Suggest addresses*
   fills them in. Each change is checked against the plan and against the
   network interfaces the agents report.
3. **Configure**: generated switch port plan, edge firewall rules with the
   real addresses, netplan per server (LACP bonds, or for Incus VMs NICs
   with fixed MAC addresses so netplan can match them) and the `incus
   config device add` commands. *Download all* saves it as Markdown.
4. **Verify**: after configuring the network, *Refresh from agents* and
   check that every address is found on the right server, and that no
   server still has a leg in a segment its role doesn't belong to (e.g. a
   node with a DMZ address).
5. **Apply**: saves the plan, sets each server's private address and the
   floating IP, and turns on the host firewall. Warnings (an address not
   on its server yet) must be acknowledged; the proxy can't reach a
   server's tenants until its address exists.

The plan is stored on the cluster, so the wizard opens with it next time.

## Segments

| Segment | Example | Who is in it |
|---|---|---|
| DMZ | VLAN 20, 10.20.0.0/24 | proxy servers (Caddy + keepalived) and the floating IP |
| Backend | VLAN 30, 10.30.0.0/24 | cluster nodes running tenant stacks |
| Backup | VLAN 40, 10.40.0.0/24 | nodes' second interface, the backup NAS |
| Management / OOB | VLAN 10 or a separate switch | hypervisor hosts (lab), iLO ports (production), the **rmmcollector** host, admin jump host |

Addresses and VLAN IDs are examples.

### Lab: Incus with a dedicated NIC

The dedicated NIC (e.g. `enp3s0`) is a **trunk** for VLANs 20, 30 and 40
and has no host IP. Each VM gets a macvlan interface in one VLAN:

```bash
incus config device add proxy1 eth0 nic nictype=macvlan parent=enp3s0 vlan=20
incus config device add node1  eth0 nic nictype=macvlan parent=enp3s0 vlan=30
incus config device add node1  eth1 nic nictype=macvlan parent=enp3s0 vlan=40
```

The host itself is managed through another NIC (`eno1`) in the
management network; the Incus API listens only there. Traffic between
VMs on the same host still leaves on the trunk and passes the firewall.

### Production: HP DL380, 4×1 GbE

There is no hypervisor; the switch enforces the segments. Each pair of
ports is an LACP bond on an **access port** in one VLAN, so the server has
no VLAN configuration and a root user on it cannot tag frames into
another segment:

| Server | bond0 (eno1+eno2) | bond1 (eno3+eno4) |
|---|---|---|
| proxy | access VLAN 20 | unused |
| node | access VLAN 30 | access VLAN 40 (backups) |

iLO uses its **dedicated** port in the OOB network (Shared Network Port
off). The OS and the agent can't reach it. On the switch, turn on DHCP
snooping (static bindings), Dynamic ARP Inspection, IP Source Guard and a
MAC limit per port; allow the VIP on both proxy ports.

## Firewall between segments

Everything not listed is denied. There is no NAT between VLANs, so the
nodes see the proxies' real addresses, which RMMagic passes to the stacks
as `TRUSTED_PROXIES`.

| From | To | Allowed |
|---|---|---|
| Internet | VIP (DMZ) | TCP 80, 443 |
| Proxies | nodes (backend) | tenant ports only |
| Proxies | internet | ACME, acme-dns, certificate S3, image registries |
| Proxy ↔ proxy | DMZ | VRRP (IP protocol 112), unicast |
| Node ↔ node | backend | SSH (tenant moves) |
| Nodes | backup NAS | restic target (append-only) |
| Nodes | internet | image registries, package mirrors |
| All servers | RMM server | agent port only |
| rmmcollector | iLO (OOB) | TCP 443 (Redfish) |
| rmmcollector | RMM server | TCP 443 (`/collector/v1/`) |
| Admin jump host | iLO, hosts | iLO web, SSH |
| Nodes | DMZ, management, OOB | nothing |

## What RMMagic does

These features make the segmentation hold even inside a segment.

### Tenant ports on the private address

Give each cluster member a **private address** (Clusters › server ›
private address) in the backend VLAN. Tenant stacks then publish their
ports only on that address (`BIND_ADDR` in the tenant's `.env`), not on
every interface, and the proxy connects to `<private address>:<port>`.
When the address changes, a `reconfigure` task recreates the services. If
the host doesn't have the address, the stack falls back to every address
so it keeps working; fix the address.

### Proxies hold no tenants

New tenants and moves onto a cluster's proxy server are refused: the
proxies face the internet and stay free of tenant data and stacks.

### VRRP

keepalived on the proxies authenticates with a **random secret per
cluster** (stored sealed with the master key, sent to the proxies as a
secret task parameter) and talks **unicast** to the other proxies when
their addresses are IPs, so other hosts on the DMZ can neither listen to
nor inject VRRP adverts.

### Host firewall

Turn on **Host firewall** on a cluster (Clusters › edit). Every member
then runs an nftables table `inet rmmagic` that:

- lets only the cluster's proxies, the VIP and the cluster's **allowed
  sources** (`firewall_allow`: IPs or networks, e.g. a monitoring host)
  reach tenant ports; it matches on the original port, before Docker's
  DNAT, so Docker's own rules can't bypass it;
- on proxies with a floating IP, accepts VRRP only from the other proxies.

It touches nothing else: SSH, the agent and every other port stay as the
server's own firewall has them, so a mistake can't lock you out. The
table is desired state: a `firewall_sync` task pushes it whenever it
differs from what the server last applied (status per server: `in_sync`,
`pending`, `error`, `off`). Turning the setting off, or taking a server
out of the cluster, removes the table.

### Tenant moves

Within a cluster, a move's one-off SSH transfer key on the target is
restricted to the source server's addresses (`from=`) and forced to rsync
into one folder; it is removed when the move ends.

### Hardware monitoring without opening the OOB network

The RMM server never gets a route into the OOB network. A separate
**rmmcollector** host there polls the iLOs read-only and only talks
outbound to the RMM. See [HARDWARE.md](HARDWARE.md).

## Cluster overview

The cluster page opens on **Overview**: a schematic of the cluster as
configured. Left to right it shows the internet (base domain, host
names), the edge (public IP and where ports 80/443 are forwarded), the
proxies in the DMZ (floating IP, which proxy holds it, VRRP standbys),
and the backend hosts with their tenants. The DMZ and backend show their
VLAN and subnet once the segmentation wizard has saved a plan.

Hosts with more than six tenants show them as groups (by template);
choose **By status** or **Every tenant** above the drawing to change
that. A group's bar shows running / busy / error / stopped. Click a group
to open it (errors are listed first), a server to go to its page, or a
tenant to open it.
