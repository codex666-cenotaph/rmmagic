import { ReactNode, useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useParams } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { CopyButton, ErrorText, fmtRelative } from "../../components/ui";
import { FirewallBadge } from "./CloudClusterDetailPage";
import {
  DEFAULT_PLAN,
  firewallRules,
  planMarkdown,
  serverConfig,
  suggest,
  switchPorts,
  WizardServer,
} from "./segmentation";

const STEPS = ["Network", "Servers", "Configure", "Verify", "Apply"] as const;
type Step = 0 | 1 | 2 | 3 | 4;

const SEGMENT_LABEL: Record<string, string> = {
  dmz: "DMZ",
  backend: "Backend",
  backup: "Backup",
  mgmt: "Management",
};

function clonePlan(p: api.NetworkPlan): api.NetworkPlan {
  return JSON.parse(JSON.stringify(p)) as api.NetworkPlan;
}

/** The saved plan, or the defaults (keeping segments the saved one left out off). */
function initialPlan(c: api.CloudCluster): api.NetworkPlan {
  if (!c.network_plan) return clonePlan(DEFAULT_PLAN);
  const p = clonePlan(c.network_plan);
  p.backup ??= null;
  p.mgmt ??= null;
  p.dns ??= [];
  p.data_ports ??= DEFAULT_PLAN.data_ports;
  p.backup_ports ??= DEFAULT_PLAN.backup_ports;
  p.incus_parent ??= DEFAULT_PLAN.incus_parent;
  return p;
}

function splitList(s: string): string[] {
  return s
    .split(/[\s,]+/)
    .map((x) => x.trim())
    .filter(Boolean);
}

/**
 * Step-by-step setup of a cluster's network segmentation: VLAN plan,
 * addresses per server, generated switch/Incus/netplan config and edge
 * firewall rules, a check against what the agents report, then apply
 * (addresses, floating IP, host firewall). See docs/SEGMENTATION.md.
 */
export function CloudSegmentationWizard() {
  const { id = "" } = useParams();
  const { can } = useAuth();
  const canManage = can("cloud.manage");
  const q = useQuery({ queryKey: ["cloud-cluster", id], queryFn: () => api.getCloudCluster(id) });
  const tenantsQ = useQuery({ queryKey: ["cloud-tenants"], queryFn: () => api.listCloudTenants() });

  if (q.isLoading) return <p className="muted">Loading…</p>;
  if (q.error) return <ErrorText error={q.error} />;
  const data = q.data!;
  const memberIds = new Set(data.servers.map((s) => s.id));
  const tenantPorts = (tenantsQ.data?.tenants ?? [])
    .filter((t) => memberIds.has(t.server_id) && t.status !== "deprovisioned")
    .flatMap((t) => t.ports.map((p) => p.port));
  return (
    <Wizard
      key={data.cluster.id}
      cluster={data.cluster}
      members={data.servers}
      tenantPorts={tenantPorts}
      canManage={canManage}
    />
  );
}

function Wizard({
  cluster,
  members,
  tenantPorts,
  canManage,
}: {
  cluster: api.CloudCluster;
  members: api.CloudServer[];
  tenantPorts: number[];
  canManage: boolean;
}) {
  const qc = useQueryClient();
  const proxyIds = new Set(cluster.proxies.map((p) => p.server_id));
  const [step, setStep] = useState<Step>(0);
  const [plan, setPlan] = useState<api.NetworkPlan>(() => initialPlan(cluster));
  const [servers, setServers] = useState<WizardServer[]>(() =>
    members
      .map((m) => ({
        id: m.id,
        name: m.name,
        role: proxyIds.has(m.id) ? ("proxy" as const) : ("node" as const),
        address: m.private_address,
        backupAddress: cluster.network_plan?.servers?.[m.id]?.backup_address ?? "",
        instance: cluster.network_plan?.servers?.[m.id]?.instance ?? "",
      }))
      .sort((a, b) => (a.role === b.role ? a.name.localeCompare(b.name) : a.role === "proxy" ? -1 : 1)),
  );
  const [vip, setVip] = useState(cluster.proxy_vip);
  const [hostFirewall, setHostFirewall] = useState(true);
  const [allow, setAllow] = useState(cluster.firewall_allow.join(", "));
  const [ack, setAck] = useState(false);
  const [applied, setApplied] = useState(false);

  const body = (): api.SegmentationBody => {
    const p = clonePlan(plan);
    if (!p.backup) delete p.backup;
    if (!p.mgmt) delete p.mgmt;
    p.servers = Object.fromEntries(
      servers.map((s) => [
        s.id,
        {
          ...(s.backupAddress && plan.backup ? { backup_address: s.backupAddress } : {}),
          ...(s.instance && plan.environment === "incus" ? { instance: s.instance } : {}),
        },
      ]),
    );
    return {
      plan: p,
      addresses: Object.fromEntries(servers.map((s) => [s.id, s.address])),
      proxy_vip: vip,
      host_firewall: hostFirewall,
      firewall_allow: splitList(allow),
      acknowledge_warnings: ack,
    };
  };

  const check = useMutation({
    mutationFn: () => api.checkCloudSegmentation(cluster.id, body()),
  });
  const apply = useMutation({
    mutationFn: () => api.applyCloudSegmentation(cluster.id, body()),
    onSuccess: () => {
      setApplied(true);
      void qc.invalidateQueries({ queryKey: ["cloud-cluster", cluster.id] });
    },
  });
  // A refused apply carries the check that refused it.
  const refused =
    apply.error instanceof api.ApiError && apply.error.status === 422
      ? (apply.error.data as api.SegmentationResult)
      : null;
  const result = refused?.check ?? check.data?.check;

  // Re-check (debounced) while editing addresses, and on entering Verify/Apply.
  const sig = JSON.stringify(body());
  const timer = useRef<number | undefined>(undefined);
  useEffect(() => {
    if (step === 0 || step === 2) return;
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => check.mutate(), step === 1 ? 500 : 0);
    return () => window.clearTimeout(timer.current);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sig, step]);

  const errors = result?.issues.filter((i) => i.level === "error") ?? [];
  const warnings = result?.issues.filter((i) => i.level === "warning") ?? [];
  const planError = check.error instanceof api.ApiError && check.error.status === 400 ? check.error.message : "";

  const update = (id: string, patch: Partial<WizardServer>) =>
    setServers((xs) => xs.map((s) => (s.id === id ? { ...s, ...patch } : s)));
  const fillSuggestions = () => {
    const r = suggest(plan, servers, vip);
    setServers(r.servers);
    setVip(r.vip);
  };

  const canNext: Record<Step, boolean> = {
    0: true,
    1: !planError && errors.length === 0 && !!result,
    2: true,
    3: true,
    4: false,
  };

  return (
    <div className="page segmentation-wizard">
      <div className="hero-breadcrumb">
        <Link to="/cloud/clusters">Clusters</Link>
        <span aria-hidden="true">/</span>
        <Link to={`/cloud/clusters/${cluster.id}`}>{cluster.name}</Link>
        <span aria-hidden="true">/</span>
        <span>Segmentation</span>
      </div>
      <header className="page-header">
        <div className="page-header-text">
          <h1>Network segmentation</h1>
          <p className="page-desc">
            Put the proxies in a DMZ and the nodes in a backend segment, so a compromised tenant
            or proxy can't reach the rest of the cluster. The wizard plans the VLANs, generates the
            switch, Incus and netplan configuration, checks the servers and turns on the host
            firewall.
          </p>
        </div>
      </header>

      <ol className="wizard-steps" aria-label="Steps">
        {STEPS.map((label, i) => (
          <li key={label} className={i === step ? "active" : i < step ? "done" : ""}>
            <button
              type="button"
              onClick={() => setStep(i as Step)}
              disabled={i > step && !(i === step + 1 && canNext[step])}
              aria-current={i === step ? "step" : undefined}
            >
              <span className="wizard-step-n">{i + 1}</span>
              {label}
            </button>
          </li>
        ))}
      </ol>

      {step === 0 && <NetworkStep plan={plan} setPlan={setPlan} />}
      {step === 1 && (
        <ServersStep
          plan={plan}
          servers={servers}
          update={update}
          vip={vip}
          setVip={setVip}
          fillSuggestions={fillSuggestions}
          result={result}
          planError={planError}
          checking={check.isPending}
          proxies={cluster.proxies.length}
        />
      )}
      {step === 2 && (
        <ConfigureStep
          cluster={cluster}
          plan={plan}
          servers={servers}
          vip={vip}
          tenantPorts={tenantPorts}
        />
      )}
      {step === 3 && (
        <VerifyStep
          members={members}
          servers={servers}
          plan={plan}
          result={result}
          checking={check.isPending}
          recheck={() => check.mutate()}
        />
      )}
      {step === 4 && (
        <ApplyStep
          cluster={cluster}
          members={members}
          canManage={canManage}
          hostFirewall={hostFirewall}
          setHostFirewall={setHostFirewall}
          allow={allow}
          setAllow={setAllow}
          errors={errors}
          warnings={warnings}
          ack={ack}
          setAck={setAck}
          apply={() => apply.mutate()}
          applying={apply.isPending}
          applied={applied}
          error={refused ? null : apply.error}
        />
      )}

      <div className="wizard-nav">
        <button type="button" disabled={step === 0} onClick={() => setStep((step - 1) as Step)}>
          Back
        </button>
        {step < 4 && (
          <button
            type="button"
            className="primary"
            disabled={!canNext[step]}
            title={!canNext[step] ? "Fix the errors above first" : undefined}
            onClick={() => setStep((step + 1) as Step)}
          >
            Next: {STEPS[step + 1]}
          </button>
        )}
      </div>
    </div>
  );
}

// ---- step 1: network ----

function SegmentFields({
  label,
  hint,
  seg,
  onChange,
  gatewayHint,
}: {
  label: string;
  hint: ReactNode;
  seg: api.NetworkSegment;
  onChange: (s: api.NetworkSegment) => void;
  gatewayHint?: string;
}) {
  return (
    <tr>
      <th scope="row">
        {label}
        <div className="hint">{hint}</div>
      </th>
      <td>
        <input
          type="number"
          min={1}
          max={4094}
          aria-label={`${label} VLAN`}
          value={seg.vlan || ""}
          onChange={(e) => onChange({ ...seg, vlan: Number(e.target.value) })}
          style={{ width: 90 }}
        />
      </td>
      <td>
        <input
          className="mono"
          aria-label={`${label} subnet`}
          value={seg.cidr}
          onChange={(e) => onChange({ ...seg, cidr: e.target.value })}
          placeholder="10.30.0.0/24"
        />
      </td>
      <td>
        <input
          className="mono"
          aria-label={`${label} gateway`}
          value={seg.gateway ?? ""}
          onChange={(e) => onChange({ ...seg, gateway: e.target.value })}
          placeholder={gatewayHint ?? "none"}
        />
      </td>
    </tr>
  );
}

function NetworkStep({
  plan,
  setPlan,
}: {
  plan: api.NetworkPlan;
  setPlan: (p: api.NetworkPlan) => void;
}) {
  const set = (patch: Partial<api.NetworkPlan>) => setPlan({ ...plan, ...patch });
  return (
    <>
      <section className="card">
        <div className="card-header">
          <strong>Where does the cluster run?</strong>
        </div>
        <div className="card-body">
          <div className="choice-cards" role="radiogroup" aria-label="Environment">
            {(
              [
                [
                  "physical",
                  "Physical servers",
                  "e.g. HP DL380 with 4×1 GbE: the switch puts each bond in one VLAN (access ports), so even root on a server can't reach another segment.",
                ],
                [
                  "incus",
                  "Incus lab",
                  "VMs on Incus hosts: a dedicated host NIC carries the VLANs as a trunk and Incus puts each VM NIC in one VLAN.",
                ],
              ] as const
            ).map(([v, title, desc]) => (
              <label key={v} className={`choice-card${plan.environment === v ? " selected" : ""}`}>
                <input
                  type="radio"
                  name="environment"
                  checked={plan.environment === v}
                  onChange={() => set({ environment: v })}
                />
                <span>
                  <strong>{title}</strong>
                  <span className="hint">{desc}</span>
                </span>
              </label>
            ))}
          </div>
          {plan.environment === "incus" ? (
            <label style={{ maxWidth: 320, marginTop: 14 }}>
              Trunk NIC on the Incus hosts
              <input
                className="mono"
                value={plan.incus_parent ?? ""}
                onChange={(e) => set({ incus_parent: e.target.value })}
                placeholder="enp3s0"
              />
              <span className="hint">No IP on the host; the switch port is a trunk for the VLANs below.</span>
            </label>
          ) : (
            <div className="form-row" style={{ marginTop: 14 }}>
              <label>
                Data bond (bond0) ports
                <input
                  className="mono"
                  value={(plan.data_ports ?? []).join(", ")}
                  onChange={(e) => set({ data_ports: splitList(e.target.value) })}
                  placeholder="eno1, eno2"
                />
              </label>
              <label>
                Backup bond (bond1) ports
                <input
                  className="mono"
                  value={(plan.backup_ports ?? []).join(", ")}
                  onChange={(e) => set({ backup_ports: splitList(e.target.value) })}
                  placeholder="eno3, eno4"
                  disabled={!plan.backup}
                />
              </label>
            </div>
          )}
        </div>
      </section>

      <section className="card">
        <div className="card-header">
          <strong>Segments</strong>
          <span className="muted">Each segment is a VLAN with its own subnet; the edge firewall routes between them.</span>
        </div>
        <div className="card-body">
          <table className="data-table segment-table">
            <thead>
              <tr>
                <th>Segment</th>
                <th>VLAN</th>
                <th>Subnet</th>
                <th>Gateway (firewall)</th>
              </tr>
            </thead>
            <tbody>
              <SegmentFields
                label="DMZ"
                hint="Proxies and the floating IP; the only segment the internet reaches."
                seg={plan.dmz}
                onChange={(dmz) => set({ dmz })}
                gatewayHint="10.20.0.1"
              />
              <SegmentFields
                label="Backend"
                hint="Nodes running tenant stacks."
                seg={plan.backend}
                onChange={(backend) => set({ backend })}
                gatewayHint="10.30.0.1"
              />
              {plan.backup && (
                <SegmentFields
                  label="Backup"
                  hint="Nodes' second link to the backup target; not routed."
                  seg={plan.backup}
                  onChange={(backup) => set({ backup })}
                />
              )}
              {plan.mgmt && (
                <SegmentFields
                  label="Management"
                  hint={plan.environment === "incus" ? "Incus hosts, admin access." : "iLO ports, rmmcollector, jump host."}
                  seg={plan.mgmt}
                  onChange={(mgmt) => set({ mgmt })}
                />
              )}
            </tbody>
          </table>
          <div className="checkbox-row" style={{ marginTop: 12 }}>
            <label>
              <input
                type="checkbox"
                checked={!!plan.backup}
                onChange={(e) => set({ backup: e.target.checked ? { ...DEFAULT_PLAN.backup! } : null })}
              />
              Separate backup segment
            </label>
            <label>
              <input
                type="checkbox"
                checked={!!plan.mgmt}
                onChange={(e) => set({ mgmt: e.target.checked ? { ...DEFAULT_PLAN.mgmt! } : null })}
              />
              Management segment
            </label>
          </div>
        </div>
      </section>

      <section className="card">
        <div className="card-header">
          <strong>Other addresses</strong>
          <span className="muted">Optional; used in the generated configuration and firewall rules.</span>
        </div>
        <div className="card-body form-row">
          <label>
            DNS servers
            <input
              className="mono"
              value={(plan.dns ?? []).join(", ")}
              onChange={(e) => set({ dns: splitList(e.target.value) })}
              placeholder="10.30.0.1"
            />
          </label>
          <label>
            Backup target
            <input
              className="mono"
              value={plan.backup_target ?? ""}
              onChange={(e) => set({ backup_target: e.target.value })}
              placeholder="10.40.0.5"
              disabled={!plan.backup}
            />
          </label>
          <label>
            RMM server
            <input
              className="mono"
              value={plan.rmm_address ?? ""}
              onChange={(e) => set({ rmm_address: e.target.value })}
              placeholder={window.location.hostname}
            />
          </label>
        </div>
      </section>
    </>
  );
}

// ---- step 2: servers ----

function IssueList({ issues }: { issues: api.SegmentationIssue[] }) {
  if (!issues.length) return null;
  return (
    <ul className="seg-issues">
      {issues.map((i, n) => (
        <li key={n} className={i.level === "error" ? "error" : "seg-warn"}>
          {i.message}
        </li>
      ))}
    </ul>
  );
}

function ServersStep({
  plan,
  servers,
  update,
  vip,
  setVip,
  fillSuggestions,
  result,
  planError,
  checking,
  proxies,
}: {
  plan: api.NetworkPlan;
  servers: WizardServer[];
  update: (id: string, p: Partial<WizardServer>) => void;
  vip: string;
  setVip: (v: string) => void;
  fillSuggestions: () => void;
  result?: api.SegmentationCheck;
  planError: string;
  checking: boolean;
  proxies: number;
}) {
  const general = result?.issues.filter((i) => !i.server_id) ?? [];
  if (!servers.length) {
    return (
      <section className="card">
        <div className="card-body">
          <p className="muted">This cluster has no servers yet. Add servers on the cluster page first.</p>
        </div>
      </section>
    );
  }
  return (
    <section className="card">
      <div className="card-header">
        <strong>Addresses</strong>
        <span className="muted">
          Proxies go in the DMZ ({plan.dmz.cidr}), nodes in the backend ({plan.backend.cidr}).
        </span>
        <button type="button" onClick={fillSuggestions}>
          Suggest addresses
        </button>
      </div>
      <div className="card-body">
        {planError && <p className="error">{planError}</p>}
        <label style={{ maxWidth: 360 }}>
          Floating IP (DMZ){proxies > 1 ? "" : " — optional with one proxy"}
          <input className="mono" value={vip} onChange={(e) => setVip(e.target.value)} placeholder="10.20.0.10" />
          <span className="hint">The proxies share it; point the internet firewall's port forward for 80/443 at it.</span>
        </label>
        <IssueList issues={general} />
        <table className="data-table seg-servers">
          <thead>
            <tr>
              <th>Server</th>
              <th>Role</th>
              <th>Address</th>
              {plan.backup && <th>Backup address</th>}
              {plan.environment === "incus" && <th>Incus instance</th>}
            </tr>
          </thead>
          <tbody>
            {servers.map((s) => {
              const issues = result?.issues.filter((i) => i.server_id === s.id) ?? [];
              return (
                <tr key={s.id}>
                  <td>
                    <Link to={`/cloud/servers/${s.id}`}>{s.name}</Link>
                    <IssueList issues={issues} />
                  </td>
                  <td>
                    <span className={`badge ${s.role === "proxy" ? "badge-warn" : "badge-ok"}`}>
                      {s.role === "proxy" ? "Proxy · DMZ" : "Node · backend"}
                    </span>
                  </td>
                  <td>
                    <input
                      className="mono"
                      aria-label={`${s.name} address`}
                      value={s.address}
                      onChange={(e) => update(s.id, { address: e.target.value.trim() })}
                      placeholder={s.role === "proxy" ? "10.20.0.11" : "10.30.0.21"}
                    />
                  </td>
                  {plan.backup && (
                    <td>
                      {s.role === "node" ? (
                        <input
                          className="mono"
                          aria-label={`${s.name} backup address`}
                          value={s.backupAddress}
                          onChange={(e) => update(s.id, { backupAddress: e.target.value.trim() })}
                          placeholder="10.40.0.21"
                        />
                      ) : (
                        <span className="muted">—</span>
                      )}
                    </td>
                  )}
                  {plan.environment === "incus" && (
                    <td>
                      <input
                        className="mono"
                        aria-label={`${s.name} Incus instance`}
                        value={s.instance}
                        onChange={(e) => update(s.id, { instance: e.target.value.trim() })}
                        placeholder={s.name}
                      />
                    </td>
                  )}
                </tr>
              );
            })}
          </tbody>
        </table>
        <p className="hint" style={{ marginTop: 10 }}>
          {checking ? "Checking…" : "Checked against the plan and the interfaces the agents last reported."} Warnings
          (an address not configured yet) are expected now; the next step generates the configuration.
        </p>
      </div>
    </section>
  );
}

// ---- step 3: configure ----

function CodeBlock({ title, where, text }: { title: string; where: string; text: string }) {
  return (
    <div className="seg-code">
      <div className="seg-code-head">
        <strong>{title}</strong>
        <span className="muted">{where}</span>
      </div>
      <div className="cmd-block">
        <pre>{text}</pre>
        <CopyButton text={text} />
      </div>
    </div>
  );
}

function ConfigureStep({
  cluster,
  plan,
  servers,
  vip,
  tenantPorts,
}: {
  cluster: api.CloudCluster;
  plan: api.NetworkPlan;
  servers: WizardServer[];
  vip: string;
  tenantPorts: number[];
}) {
  const ports = switchPorts(plan, servers);
  const rules = firewallRules(plan, servers, vip, cluster.public_ip, tenantPorts);
  const md = useMemo(
    () => planMarkdown(cluster.name, plan, servers, vip, cluster.public_ip, tenantPorts),
    [cluster, plan, servers, vip, tenantPorts],
  );
  const download = () => {
    const url = URL.createObjectURL(new Blob([md], { type: "text/markdown" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = `${cluster.name}-segmentation.md`;
    a.click();
    URL.revokeObjectURL(url);
  };
  return (
    <>
      <div className="warning">
        Change one server at a time and keep console or iLO access open: the agent reconnects over the
        new address. Configure the switch and the edge firewall before the servers.
      </div>
      {ports.length > 0 && (
        <section className="card">
          <div className="card-header">
            <strong>Switch ports</strong>
            <span className="muted">One LACP group per bond, access port in one VLAN (no trunks to servers).</span>
          </div>
          <div className="card-body">
            <table className="data-table">
              <thead>
                <tr>
                  <th>Server</th>
                  <th>Ports</th>
                  <th>Bond</th>
                  <th>VLAN</th>
                  <th>Notes</th>
                </tr>
              </thead>
              <tbody>
                {ports.map((p, i) => (
                  <tr key={i}>
                    <td>{p.server}</td>
                    <td className="mono">{p.ports}</td>
                    <td>{p.bond}</td>
                    <td>{p.vlan}</td>
                    <td className="muted">{p.notes}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
      <section className="card">
        <div className="card-header">
          <strong>Edge firewall</strong>
          <span className="muted">Rules between the segments; deny everything else.</span>
        </div>
        <div className="card-body">
          <table className="data-table">
            <thead>
              <tr>
                <th>From</th>
                <th>To</th>
                <th>Allowed</th>
              </tr>
            </thead>
            <tbody>
              {rules.map((r, i) => (
                <tr key={i}>
                  <td>{r.from}</td>
                  <td>{r.to}</td>
                  <td>{r.allow}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
      <section className="card">
        <div className="card-header">
          <strong>Servers</strong>
          <span className="muted">
            {plan.environment === "incus"
              ? "Incus NICs get fixed MAC addresses, so netplan in the VM can match them."
              : "Netplan with LACP bonds; the server itself has no VLAN configuration."}
          </span>
          <button type="button" onClick={download}>
            Download all (Markdown)
          </button>
        </div>
        <div className="card-body">
          {servers.map((s) => {
            const blocks = serverConfig(plan, s);
            return (
              <div key={s.id} className="seg-server-config">
                <h3>
                  {s.name} <span className="muted">· {s.role}</span>
                </h3>
                {blocks.length ? (
                  blocks.map((b) => <CodeBlock key={b.title} {...b} />)
                ) : (
                  <p className="muted">No address yet: set one in the Servers step.</p>
                )}
              </div>
            );
          })}
        </div>
      </section>
    </>
  );
}

// ---- step 4: verify ----

function VerifyStep({
  members,
  servers,
  plan,
  result,
  checking,
  recheck,
}: {
  members: api.CloudServer[];
  servers: WizardServer[];
  plan: api.NetworkPlan;
  result?: api.SegmentationCheck;
  checking: boolean;
  recheck: () => void;
}) {
  const [refreshing, setRefreshing] = useState(false);
  const refresh = async () => {
    setRefreshing(true);
    try {
      await Promise.allSettled(members.map((m) => api.refreshInventory(m.device_id)));
      // Agents answer within seconds; check again after that.
      await new Promise((r) => setTimeout(r, 4000));
      recheck();
    } finally {
      setRefreshing(false);
    }
  };
  const status = new Map(result?.servers.map((s) => [s.server_id, s]));
  const lastSeen = new Map(members.map((m) => [m.id, m.last_seen]));
  const general = result?.issues.filter((i) => !i.server_id) ?? [];
  return (
    <section className="card">
      <div className="card-header">
        <strong>Check the servers</strong>
        <span className="muted">Compares the plan with the network interfaces each agent reports.</span>
        <button type="button" onClick={() => void refresh()} disabled={refreshing || checking}>
          {refreshing ? "Asking the agents…" : "Refresh from agents"}
        </button>
      </div>
      <div className="card-body">
        <IssueList issues={general} />
        <table className="data-table seg-verify">
          <thead>
            <tr>
              <th>Server</th>
              <th>Address</th>
              {plan.backup && <th>Backup address</th>}
              <th>Segments it is in</th>
              <th>Findings</th>
            </tr>
          </thead>
          <tbody>
            {servers.map((s) => {
              const st = status.get(s.id);
              const issues = result?.issues.filter((i) => i.server_id === s.id) ?? [];
              const found = (nic: string | undefined, addr: string) =>
                !st || st.no_inventory ? (
                  <span className="badge">unknown</span>
                ) : nic ? (
                  <span className="badge badge-ok" title={`on ${nic}`}>
                    {addr} on {nic}
                  </span>
                ) : (
                  <span className="badge badge-error">{addr} missing</span>
                );
              return (
                <tr key={s.id}>
                  <td>
                    {s.name}
                    <div className="hint">agent seen {fmtRelative(lastSeen.get(s.id) ?? null)}</div>
                  </td>
                  <td>{found(st?.address_nic, s.address)}</td>
                  {plan.backup && (
                    <td>{s.role === "node" ? found(st?.backup_address_nic, s.backupAddress) : "—"}</td>
                  )}
                  <td>{st?.segments.map((g) => SEGMENT_LABEL[g] ?? g).join(", ") || "—"}</td>
                  <td>
                    {issues.length ? <IssueList issues={issues} /> : <span className="badge badge-ok">ok</span>}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
        <p className="hint" style={{ marginTop: 10 }}>
          {checking ? "Checking…" : "Every address should be found before you apply; otherwise the proxy can't reach the tenants."}
        </p>
      </div>
    </section>
  );
}

// ---- step 5: apply ----

function ApplyStep({
  cluster,
  members,
  canManage,
  hostFirewall,
  setHostFirewall,
  allow,
  setAllow,
  errors,
  warnings,
  ack,
  setAck,
  apply,
  applying,
  applied,
  error,
}: {
  cluster: api.CloudCluster;
  members: api.CloudServer[];
  canManage: boolean;
  hostFirewall: boolean;
  setHostFirewall: (v: boolean) => void;
  allow: string;
  setAllow: (v: string) => void;
  errors: api.SegmentationIssue[];
  warnings: api.SegmentationIssue[];
  ack: boolean;
  setAck: (v: boolean) => void;
  apply: () => void;
  applying: boolean;
  applied: boolean;
  error: unknown;
}) {
  // After applying, follow the servers' firewall and the proxy config.
  const live = useQuery({
    queryKey: ["cloud-cluster", cluster.id, "apply"],
    queryFn: () => api.getCloudCluster(cluster.id),
    enabled: applied,
    refetchInterval: 3000,
  });
  if (applied) {
    const d = live.data;
    return (
      <section className="card">
        <div className="card-header">
          <strong>Applied</strong>
          <span className="muted">The proxies are re-routed and the host firewall is being installed.</span>
        </div>
        <div className="card-body">
          <table className="data-table">
            <thead>
              <tr>
                <th>Server</th>
                <th>Address</th>
                <th>Host firewall</th>
              </tr>
            </thead>
            <tbody>
              {(d?.servers ?? members).map((s) => (
                <tr key={s.id}>
                  <td>{s.name}</td>
                  <td className="mono">{s.private_address || "—"}</td>
                  <td>
                    {(d?.cluster.host_firewall ?? true) && s.firewall_status === "off" ? (
                      <span className="badge" title="Sent as soon as the agent is online">
                        {s.status === "online" ? "queued" : "waiting for the agent"}
                      </span>
                    ) : (
                      <FirewallBadge server={s} />
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <p style={{ marginTop: 12 }}>
            Proxy configuration: <strong>{d?.cluster.proxy_status ?? cluster.proxy_status}</strong>.{" "}
            <Link to={`/cloud/clusters/${cluster.id}`}>Back to the cluster</Link>
          </p>
        </div>
      </section>
    );
  }
  return (
    <section className="card">
      <div className="card-header">
        <strong>Apply</strong>
        <span className="muted">Saves the plan, sets each server's address and the floating IP, and turns on the host firewall.</span>
      </div>
      <div className="card-body">
        <label>
          <input type="checkbox" checked={hostFirewall} onChange={(e) => setHostFirewall(e.target.checked)} />
          Host firewall on every server: only the proxies and the floating IP reach tenant ports
        </label>
        {hostFirewall && (
          <label style={{ maxWidth: 480, marginTop: 10 }}>
            Also allow (IPs or networks)
            <input
              className="mono"
              value={allow}
              onChange={(e) => setAllow(e.target.value)}
              placeholder="10.10.0.0/24"
            />
            <span className="hint">E.g. a monitoring host that checks tenant ports directly. SSH and the agent are never blocked.</span>
          </label>
        )}
        {errors.length > 0 && (
          <>
            <p className="error" style={{ marginTop: 14 }}>
              Fix these first (Servers step):
            </p>
            <IssueList issues={errors} />
          </>
        )}
        {warnings.length > 0 && (
          <div className="warning" style={{ marginTop: 14 }}>
            <IssueList issues={warnings} />
            <label style={{ marginTop: 8 }}>
              <input type="checkbox" checked={ack} onChange={(e) => setAck(e.target.checked)} />
              I understand: apply anyway
            </label>
          </div>
        )}
        <ErrorText error={error} />
        <div style={{ marginTop: 14 }}>
          <button
            type="button"
            className="primary"
            disabled={!canManage || applying || errors.length > 0 || (warnings.length > 0 && !ack)}
            title={!canManage ? "Needs the cloud.manage permission" : undefined}
            onClick={apply}
          >
            {applying ? "Applying…" : "Apply segmentation"}
          </button>
        </div>
      </div>
    </section>
  );
}
