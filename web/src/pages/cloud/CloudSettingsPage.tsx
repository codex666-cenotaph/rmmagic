import { FormEvent, useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { ErrorText, PageHeader } from "../../components/ui";
import { BackupDestinationsSection, BackupPoliciesSection } from "./BackupSettings";

export function CloudSettingsPage() {
  const { hasTenantWide } = useAuth();
  // Cloud settings are tenant-wide: the server needs cloud.manage for the whole organization.
  const canManage = hasTenantWide("cloud.manage");
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["cloud-settings"], queryFn: api.getCloudSettings });
  const policies = useQuery({ queryKey: ["cloud-backup-policies"], queryFn: api.listBackupPolicies });
  const [form, setForm] = useState<api.CloudSettings | null>(null);
  const [saved, setSaved] = useState(false);
  useEffect(() => {
    if (q.data && !form) setForm(q.data.settings);
  }, [q.data, form]);
  const save = useMutation({
    mutationFn: (body: api.CloudSettings) => api.updateCloudSettings(body),
    onSuccess: () => {
      setSaved(true);
      setTimeout(() => setSaved(false), 2500);
      void qc.invalidateQueries({ queryKey: ["cloud-settings"] });
      void qc.invalidateQueries({ queryKey: ["cloud-servers"] });
    },
  });

  if (q.isLoading || !form) return <p>Loading settings…</p>;
  if (q.error) return <ErrorText error={q.error} />;
  const d = q.data!.defaults;
  const set = <K extends keyof api.CloudSettings>(k: K, v: api.CloudSettings[K]) =>
    setForm((f) => (f ? { ...f, [k]: v } : f));
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate(form);
  };

  return (
    <div>
      <PageHeader
        title="Cloud Settings"
        description="Defaults for tenant stacks, migrations and backups. Existing tenants keep their images until you upgrade them (tenant dialog → Upgrade)."
      />
      <form onSubmit={submit}>
        <fieldset disabled={!canManage} style={{ border: 0, padding: 0, margin: 0 }}>
          <section className="settings-section">
            <div className="settings-section-text">
              <h2>Storage</h2>
              <p>
                Where tenant stacks live on each server. A server can override this with its own data
                root.
              </p>
            </div>
            <div className="card settings-section-body">
              <div className="form">
              <label>
                Tenant data root
                <input
                  className="mono"
                  value={form.tenant_data_root}
                  onChange={(e) => set("tenant_data_root", e.target.value)}
                  placeholder={d.tenant_data_root}
                />
                <span className="hint">Default {d.tenant_data_root}</span>
              </label>
              </div>
            </div>
          </section>

          <section className="settings-section">
            <div className="settings-section-text">
              <h2>Images &amp; ports</h2>
              <p>
                Container images, port ranges and everything else about a stack are defined per
                environment template.
              </p>
            </div>
            <div className="card settings-section-body">
              <p style={{ margin: 0 }}>
                Edit them in the <Link to="/cloud/templates">template library</Link>. A tenant keeps the
                images and template version it was deployed with until you upgrade it; new tenants get
                the next free ports on their server, counting up from their template's port bases.
              </p>
            </div>
          </section>

          <section className="settings-section">
            <div className="settings-section-text">
              <h2>Health checks</h2>
              <p>
                How often each server's agent checks its running tenants (each template port's health
                path and the stack's container state). Every sweep is a job on the server.
              </p>
            </div>
            <div className="card settings-section-body">
              <div className="form">
              <label>
                Interval
                <select
                  value={form.health_interval_s}
                  onChange={(e) => set("health_interval_s", Number(e.target.value))}
                >
                  {[60, 120, 300, 600, 900, 1800, 3600].map((s) => (
                    <option key={s} value={s}>
                      every {s < 120 ? `${s}s` : `${s / 60} min`}
                    </option>
                  ))}
                  {![60, 120, 300, 600, 900, 1800, 3600].includes(form.health_interval_s) && (
                    <option value={form.health_interval_s}>every {form.health_interval_s}s</option>
                  )}
                </select>
              </label>
              </div>
            </div>
          </section>

          <section className="settings-section">
            <div className="settings-section-text">
              <h2>Migration & default backups</h2>
              <p>
                Moving or copying tenants between servers copies them live, freezes briefly for the final delta and
                starts them on the target. Limit how many run at once per server so transfers don't saturate it.
              </p>
            </div>
            <div className="card settings-section-body">
              <div className="form">
                <label>
                  Parallel migrations per server
                  <select
                    value={form.migration_parallel || 2}
                    onChange={(e) => set("migration_parallel", Number(e.target.value))}
                  >
                    {[1, 2, 3, 4, 5, 6, 8, 10].map((n) => (
                      <option key={n} value={n}>
                        {n}
                      </option>
                    ))}
                  </select>
                  <span className="hint">More selected tenants wait in the queue and start as slots free up.</span>
                </label>
                <label>
                  Backup policy for new tenants
                  <select
                    value={form.default_backup_policy_id ?? ""}
                    onChange={(e) => set("default_backup_policy_id", e.target.value || null)}
                  >
                    <option value="">None</option>
                    {(policies.data?.policies ?? []).map((p) => (
                      <option key={p.id} value={p.id}>
                        {p.name} → {p.destination_name}
                      </option>
                    ))}
                  </select>
                </label>
              </div>
            </div>
          </section>

          {canManage && (
            <div className="form-actions" style={{ justifyContent: "flex-end" }}>
              {saved && <span className="muted">Saved.</span>}
              <button type="button" onClick={() => setForm(d)}>
                Reset to defaults
              </button>
              <button type="submit" className="primary" disabled={save.isPending}>
                Save settings
              </button>
            </div>
          )}
          <ErrorText error={save.error} />
        </fieldset>
      </form>
      <BackupDestinationsSection />
      <BackupPoliciesSection />
    </div>
  );
}
