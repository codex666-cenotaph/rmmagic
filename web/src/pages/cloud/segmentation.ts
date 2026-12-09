import type * as api from "../../api/client";

/*
 * Segmentation wizard helpers: IPv4 arithmetic, address suggestions and the
 * configuration generated from a cluster's network plan (Incus commands,
 * netplan, switch ports, edge firewall rules). Pure functions, so the
 * wizard's preview and the Markdown download are the same text.
 */

export type Role = "proxy" | "node";

export interface WizardServer {
  id: string;
  name: string;
  role: Role;
  address: string;
  backupAddress: string;
  instance: string;
}

export const DEFAULT_PLAN: api.NetworkPlan = {
  environment: "physical",
  dmz: { vlan: 20, cidr: "10.20.0.0/24", gateway: "10.20.0.1" },
  backend: { vlan: 30, cidr: "10.30.0.0/24", gateway: "10.30.0.1" },
  backup: { vlan: 40, cidr: "10.40.0.0/24", gateway: "" },
  mgmt: { vlan: 10, cidr: "10.10.0.0/24", gateway: "10.10.0.1" },
  dns: [],
  incus_parent: "enp3s0",
  data_ports: ["eno1", "eno2"],
  backup_ports: ["eno3", "eno4"],
  backup_target: "",
  rmm_address: "",
  servers: {},
};

// ---- IPv4 ----

export function ipToInt(ip: string): number | null {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(ip.trim());
  if (!m) return null;
  const o = m.slice(1).map(Number);
  if (o.some((n) => n > 255)) return null;
  return ((o[0] << 24) >>> 0) + (o[1] << 16) + (o[2] << 8) + o[3];
}

export function intToIp(n: number): string {
  return [n >>> 24, (n >>> 16) & 255, (n >>> 8) & 255, n & 255].join(".");
}

export interface Cidr {
  net: number;
  bits: number;
  size: number;
}

export function parseCidr(cidr: string): Cidr | null {
  const [ip, b] = cidr.trim().split("/");
  const n = ipToInt(ip ?? "");
  const bits = Number(b);
  if (n === null || !Number.isInteger(bits) || bits < 8 || bits > 30) return null;
  const size = 2 ** (32 - bits);
  return { net: n - (n % size), bits, size };
}

/** The n-th host address of a subnet ("" if out of range). */
export function hostAt(cidr: string, n: number): string {
  const c = parseCidr(cidr);
  if (!c || n < 1 || n >= c.size - 1) return "";
  return intToIp(c.net + n);
}

/** Position of ip in cidr (0 = network address), or null when outside. */
export function hostIndex(cidr: string, ip: string): number | null {
  const c = parseCidr(cidr);
  const n = ipToInt(ip);
  if (!c || n === null || n < c.net || n >= c.net + c.size) return null;
  return n - c.net;
}

export function withPrefix(ip: string, cidr: string): string {
  const c = parseCidr(cidr);
  return c ? `${ip}/${c.bits}` : ip;
}

// ---- suggestions ----

/**
 * Proposed addresses: the floating IP at .10, proxies from .11, nodes from
 * .21 in the backend and the same host number in the backup segment.
 * Addresses already in the right subnet are kept.
 */
export function suggest(
  plan: api.NetworkPlan,
  servers: WizardServer[],
  vip: string,
): { servers: WizardServer[]; vip: string } {
  const taken = new Set<string>();
  const keep = (cidr: string, ip: string) => {
    const i = hostIndex(cidr, ip);
    const c = parseCidr(cidr);
    if (i === null || !c || i < 1 || i >= c.size - 1 || taken.has(ip)) return false;
    taken.add(ip);
    return true;
  };
  for (const g of [plan.dmz.gateway, plan.backend.gateway, plan.backup?.gateway]) if (g) taken.add(g);
  const newVip = keep(plan.dmz.cidr, vip) ? vip : "";
  const next = (cidr: string, from: number) => {
    for (let n = from; ; n++) {
      const ip = hostAt(cidr, n);
      if (!ip) return "";
      if (!taken.has(ip)) {
        taken.add(ip);
        return ip;
      }
    }
  };
  const out = servers.map((s) => ({ ...s }));
  let proxyN = 11;
  let nodeN = 21;
  for (const s of out) {
    const cidr = s.role === "proxy" ? plan.dmz.cidr : plan.backend.cidr;
    if (!keep(cidr, s.address)) {
      s.address = next(cidr, s.role === "proxy" ? proxyN : nodeN);
    }
    const idx = hostIndex(cidr, s.address);
    if (s.role === "proxy") proxyN = Math.max(proxyN, (idx ?? proxyN) + 1);
    else nodeN = Math.max(nodeN, (idx ?? nodeN) + 1);
    if (s.role === "node" && plan.backup) {
      if (!keep(plan.backup.cidr, s.backupAddress)) {
        const same = idx !== null ? hostAt(plan.backup.cidr, idx) : "";
        s.backupAddress = same && !taken.has(same) ? (taken.add(same), same) : next(plan.backup.cidr, 21);
      }
    } else {
      s.backupAddress = "";
    }
  }
  return { servers: out, vip: newVip || next(plan.dmz.cidr, 10) };
}

// ---- generated configuration ----

export interface ConfigBlock {
  title: string;
  /** Where it goes / what to run it on. */
  where: string;
  text: string;
}

/**
 * Deterministic MAC for an Incus NIC: Incus's 00:16:3e prefix and the
 * address's VLAN and last two octets, so netplan can match it without
 * looking the MAC up.
 */
export function incusMac(vlan: number, ip: string): string {
  const n = ipToInt(ip) ?? 0;
  const h = (v: number) => (v & 255).toString(16).padStart(2, "0");
  return `00:16:3e:${h(vlan)}:${h(n >>> 8)}:${h(n)}`;
}

interface Iface {
  name: string;
  segment: api.NetworkSegment;
  address: string;
  /** Default route through this interface's gateway. */
  defaultRoute: boolean;
  members?: string[];
  mac?: string;
}

function ifaces(plan: api.NetworkPlan, s: WizardServer): Iface[] {
  const phys = plan.environment === "physical";
  const out: Iface[] = [
    {
      name: phys ? "bond0" : "eth0",
      segment: s.role === "proxy" ? plan.dmz : plan.backend,
      address: s.address,
      defaultRoute: true,
      members: phys ? plan.data_ports : undefined,
    },
  ];
  if (s.role === "node" && plan.backup && s.backupAddress) {
    out.push({
      name: phys ? "bond1" : "eth1",
      segment: plan.backup,
      address: s.backupAddress,
      defaultRoute: false,
      members: phys ? plan.backup_ports : undefined,
    });
  }
  if (!phys) for (const i of out) i.mac = incusMac(i.segment.vlan, i.address);
  return out;
}

function netplan(plan: api.NetworkPlan, s: WizardServer): string {
  const list = ifaces(plan, s);
  const dns = (plan.dns ?? []).filter(Boolean);
  const body = (i: Iface, ind: string) => {
    const l: string[] = [];
    l.push(`${ind}addresses: [${withPrefix(i.address, i.segment.cidr)}]`);
    if (i.defaultRoute && i.segment.gateway) {
      l.push(`${ind}routes:`, `${ind}  - to: default`, `${ind}    via: ${i.segment.gateway}`);
    }
    if (i.defaultRoute && dns.length) l.push(`${ind}nameservers:`, `${ind}  addresses: [${dns.join(", ")}]`);
    return l;
  };
  const l = ["network:", "  version: 2", "  renderer: networkd"];
  if (plan.environment === "physical") {
    const members = list.flatMap((i) => i.members ?? []);
    l.push("  ethernets:");
    for (const m of members) l.push(`    ${m}:`, "      dhcp4: false");
    l.push("  bonds:");
    for (const i of list) {
      l.push(
        `    ${i.name}:`,
        `      interfaces: [${(i.members ?? []).join(", ")}]`,
        "      parameters:",
        "        mode: 802.3ad",
        "        lacp-rate: fast",
        "        mii-monitor-interval: 100",
        "        transmit-hash-policy: layer3+4",
        ...body(i, "      "),
      );
    }
  } else {
    l.push("  ethernets:");
    for (const i of list) {
      l.push(
        `    ${i.name}:`,
        "      match:",
        `        macaddress: "${i.mac}"`,
        `      set-name: ${i.name}`,
        "      dhcp4: false",
        ...body(i, "      "),
      );
    }
  }
  return l.join("\n");
}

function incusCommands(plan: api.NetworkPlan, s: WizardServer): string {
  const inst = s.instance || s.name;
  const parent = plan.incus_parent || "enp3s0";
  const l: string[] = [];
  for (const i of ifaces(plan, s)) {
    l.push(
      `incus config device add ${inst} ${i.name} nic nictype=macvlan parent=${parent} vlan=${i.segment.vlan} hwaddr=${i.mac}`,
    );
  }
  l.push(`incus restart ${inst}`);
  return l.join("\n");
}

export function serverConfig(plan: api.NetworkPlan, s: WizardServer): ConfigBlock[] {
  const blocks: ConfigBlock[] = [];
  if (!s.address) return blocks;
  if (plan.environment === "incus") {
    blocks.push({
      title: "Incus NICs",
      where: `on the Incus host running ${s.instance || s.name} (an eth0 from a profile is replaced; remove any other old NIC with incus config device remove)`,
      text: incusCommands(plan, s),
    });
  }
  blocks.push({
    title: "Netplan",
    where: `${s.name}: /etc/netplan/60-rmmagic.yaml, then netplan try (keep console or iLO access open)`,
    text: netplan(plan, s),
  });
  return blocks;
}

export interface SwitchPort {
  server: string;
  ports: string;
  bond: string;
  vlan: string;
  notes: string;
}

export function switchPorts(plan: api.NetworkPlan, servers: WizardServer[]): SwitchPort[] {
  if (plan.environment !== "physical") return [];
  const rows: SwitchPort[] = [];
  for (const s of servers) {
    rows.push({
      server: s.name,
      ports: (plan.data_ports ?? []).join(" + "),
      bond: "LACP (802.3ad)",
      vlan: `access ${s.role === "proxy" ? plan.dmz.vlan : plan.backend.vlan}`,
      notes:
        s.role === "proxy"
          ? "DAI + IP Source Guard; also allow the floating IP on these ports"
          : "DAI + IP Source Guard, MAC limit",
    });
    if (s.role === "node" && plan.backup) {
      rows.push({
        server: s.name,
        ports: (plan.backup_ports ?? []).join(" + "),
        bond: "LACP (802.3ad)",
        vlan: `access ${plan.backup.vlan}`,
        notes: "backup traffic only",
      });
    }
    if (s.role === "proxy" && plan.backup) {
      rows.push({
        server: s.name,
        ports: (plan.backup_ports ?? []).join(" + "),
        bond: "—",
        vlan: "shut down",
        notes: "proxies hold no tenant data",
      });
    }
  }
  return rows;
}

export interface FirewallRule {
  from: string;
  to: string;
  allow: string;
}

function portRange(ports: number[]): string {
  if (!ports.length) return "tenant ports (none yet)";
  const s = [...new Set(ports)].sort((a, b) => a - b);
  return s.length <= 6 ? `TCP ${s.join(", ")}` : `TCP ${s[0]}–${s[s.length - 1]} (${s.length} tenant ports)`;
}

export function firewallRules(
  plan: api.NetworkPlan,
  servers: WizardServer[],
  vip: string,
  publicIp: string,
  tenantPorts: number[],
): FirewallRule[] {
  const proxies = servers.filter((s) => s.role === "proxy");
  const nodes = servers.filter((s) => s.role === "node");
  const list = (xs: string[]) => xs.filter(Boolean).join(", ") || "—";
  const proxyAddrs = list(proxies.map((s) => s.address));
  const nodeAddrs = list(nodes.map((s) => s.address));
  const rules: FirewallRule[] = [
    {
      from: "Internet",
      to: `${publicIp || "public IP"} → ${vip || proxyAddrs}`,
      allow: "TCP 80, 443 (port forward)",
    },
    { from: `Proxies (${proxyAddrs})`, to: `Nodes (${nodeAddrs})`, allow: portRange(tenantPorts) },
    { from: "Proxies", to: "Internet", allow: "TCP 80, 443 (ACME, certificate storage, image registries)" },
  ];
  if (proxies.length > 1) {
    rules.push({ from: "Proxy ↔ proxy", to: `DMZ ${plan.dmz.cidr}`, allow: "VRRP (IP protocol 112)" });
  }
  if (nodes.length > 1) {
    rules.push({ from: "Node ↔ node", to: `backend ${plan.backend.cidr}`, allow: "TCP 22 (tenant moves)" });
  }
  if (plan.backup) {
    rules.push({
      from: `Nodes, backup segment ${plan.backup.cidr}`,
      to: plan.backup_target || "backup target",
      allow: "restic (rest-server / S3 / SFTP); keep the target append-only",
    });
  }
  rules.push(
    { from: "Nodes", to: "Internet", allow: "TCP 443 (image registries, package mirrors)" },
    {
      from: "All servers",
      to: plan.rmm_address ? `RMM ${plan.rmm_address}` : "RMM server",
      allow: "TCP 443 (agent)",
    },
  );
  if (plan.mgmt) {
    rules.push({
      from: "Admin jump host, rmmcollector",
      to: `management ${plan.mgmt.cidr}`,
      allow: "iLO / Incus API, SSH (admins); Redfish TCP 443 (collector)",
    });
  }
  rules.push(
    { from: `Backend ${plan.backend.cidr}`, to: `DMZ${plan.mgmt ? ", management" : ""}`, allow: "Nothing" },
    { from: "Everything else", to: "", allow: "Denied" },
  );
  return rules;
}

/** The whole plan as Markdown, for the download. */
export function planMarkdown(
  clusterName: string,
  plan: api.NetworkPlan,
  servers: WizardServer[],
  vip: string,
  publicIp: string,
  tenantPorts: number[],
): string {
  const seg = (n: string, s?: api.NetworkSegment | null) =>
    s ? `| ${n} | ${s.vlan} | ${s.cidr} | ${s.gateway || "—"} |` : "";
  const out: string[] = [
    `# Network segmentation: ${clusterName}`,
    "",
    `Environment: ${plan.environment === "incus" ? "Incus lab (VLAN trunk on " + (plan.incus_parent || "enp3s0") + ")" : "physical servers on switch access ports"}`,
    "",
    "| Segment | VLAN | Subnet | Gateway |",
    "|---|---|---|---|",
    seg("DMZ", plan.dmz),
    seg("Backend", plan.backend),
    seg("Backup", plan.backup),
    seg("Management", plan.mgmt),
    "",
    `Floating IP: ${vip || "—"}`,
    "",
    "| Server | Role | Address | Backup address |",
    "|---|---|---|---|",
    ...servers.map((s) => `| ${s.name} | ${s.role} | ${s.address || "—"} | ${s.backupAddress || "—"} |`),
    "",
  ].filter((l, i, a) => l !== "" || a[i - 1] !== "");
  const ports = switchPorts(plan, servers);
  if (ports.length) {
    out.push("## Switch ports", "", "| Server | Ports | Bond | VLAN | Notes |", "|---|---|---|---|---|");
    for (const p of ports) out.push(`| ${p.server} | ${p.ports} | ${p.bond} | ${p.vlan} | ${p.notes} |`);
    out.push("");
  }
  out.push("## Edge firewall", "", "| From | To | Allowed |", "|---|---|---|");
  for (const r of firewallRules(plan, servers, vip, publicIp, tenantPorts)) {
    out.push(`| ${r.from} | ${r.to} | ${r.allow} |`);
  }
  out.push("");
  for (const s of servers) {
    const blocks = serverConfig(plan, s);
    if (!blocks.length) continue;
    out.push(`## ${s.name} (${s.role})`, "");
    for (const b of blocks) {
      out.push(`### ${b.title}`, "", `${b.where}:`, "", "```", b.text, "```", "");
    }
  }
  return out.join("\n");
}
