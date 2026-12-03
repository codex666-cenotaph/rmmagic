import { FormEvent, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText, Modal, PageHeader, fmtTime, IconActions, IconButton } from "../components/ui";
import { EditIcon, MapPinIcon, TrashIcon } from "../components/icons";

export function CustomersPage() {
  const { can } = useAuth();
  const canManage = can("org.manage");
  const qc = useQueryClient();
  const customers = useQuery({ queryKey: ["customers"], queryFn: api.listCustomers });
  const [expanded, setExpanded] = useState<string | null>(null);
  const [newName, setNewName] = useState("");
  const [creating, setCreating] = useState(false);

  const createMut = useMutation({
    mutationFn: (name: string) => api.createCustomer(name),
    onSuccess: (created) => {
      setNewName("");
      setCreating(false);
      // Open the new customer straight onto its sites so the next step
      // (adding a site) is right there.
      if (created?.id) setExpanded(created.id);
      void qc.invalidateQueries({ queryKey: ["customers"] });
    },
  });
  const renameMut = useMutation({
    mutationFn: ({ id, name }: { id: string; name: string }) =>
      api.renameCustomer(id, name),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["customers"] }),
  });
  const deleteMut = useMutation({
    mutationFn: (id: string) => api.deleteCustomer(id),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["customers"] }),
  });

  function onCreate(e: FormEvent) {
    e.preventDefault();
    if (newName.trim()) createMut.mutate(newName.trim());
  }

  if (customers.isLoading) return <p>Loading customers…</p>;
  if (customers.error)
    return (
      <p className="error">
        Failed to load customers: {(customers.error as Error).message}
      </p>
    );

  const list = customers.data?.customers ?? [];

  return (
    <div>
      <PageHeader
        title="Customers"
        description="The organisations you manage. Each customer has one or more sites that devices enroll into."
        actions={
          canManage && (
            <button type="button" className="primary" onClick={() => setCreating(true)}>
              New customer
            </button>
          )
        }
      />
      {creating && (
        <Modal title="New customer" onClose={() => setCreating(false)}>
          <form className="form" onSubmit={onCreate}>
            <label>
              Customer name
              <input
                value={newName}
                autoFocus
                onChange={(e) => setNewName(e.target.value)}
                placeholder="Acme Corp"
                required
              />
            </label>
            <ErrorText error={createMut.error} />
            <div className="form-actions">
              <button type="button" onClick={() => setCreating(false)}>
                Cancel
              </button>
              <button type="submit" className="primary" disabled={createMut.isPending}>
                Create customer
              </button>
            </div>
          </form>
        </Modal>
      )}
      {list.length === 0 && <p className="muted">No customers yet.</p>}
      <table className="data customers-table">
        <thead>
          <tr>
            <th>Name</th>
            <th>Created</th>
            <th>Actions</th>
          </tr>
        </thead>
        <tbody>
          {list.map((c) => (
            <CustomerRow
              key={c.id}
              customer={c}
              expanded={expanded === c.id}
              onToggle={() => setExpanded(expanded === c.id ? null : c.id)}
              canManage={canManage}
              onRename={(name) => renameMut.mutate({ id: c.id, name })}
              onDelete={() => {
                if (confirm(`Delete customer "${c.name}"?`)) deleteMut.mutate(c.id);
              }}
            />
          ))}
        </tbody>
      </table>
      <ErrorText error={renameMut.error} />
      <ErrorText error={deleteMut.error} />
    </div>
  );
}

function CustomerRow({
  customer,
  expanded,
  onToggle,
  canManage,
  onRename,
  onDelete,
}: {
  customer: api.Customer;
  expanded: boolean;
  onToggle: () => void;
  canManage: boolean;
  onRename: (name: string) => void;
  onDelete: () => void;
}) {
  return (
    <>
      <tr className={expanded ? "row-expanded" : undefined}>
        <td>
          <button
            type="button"
            className="disclosure"
            aria-expanded={expanded}
            onClick={onToggle}
          >
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="m9 18 6-6-6-6" />
            </svg>
            {customer.name}
          </button>
        </td>
        <td>{fmtTime(customer.created_at)}</td>
        <td>
          <IconActions>
            <IconButton
              label={expanded ? "Hide sites" : "Show sites"}
              name={customer.name}
              icon={<MapPinIcon />}
              tone={expanded ? "primary" : undefined}
              onClick={onToggle}
            />
            {canManage && (
              <>
                <IconButton
                  label="Rename"
                  name={customer.name}
                  icon={<EditIcon />}
                  onClick={() => {
                    const name = prompt("New name", customer.name);
                    if (name && name.trim() && name !== customer.name)
                      onRename(name.trim());
                  }}
                />
                <IconButton label="Delete" name={customer.name} icon={<TrashIcon />} tone="danger" onClick={onDelete} />
              </>
            )}
          </IconActions>
        </td>
      </tr>
      {expanded && (
        <tr className="row-detail">
          <td colSpan={3}>
            <SitesPanel customerId={customer.id} canManage={canManage} />
          </td>
        </tr>
      )}
    </>
  );
}

function SitesPanel({
  customerId,
  canManage,
}: {
  customerId: string;
  canManage: boolean;
}) {
  const qc = useQueryClient();
  const sites = useQuery({
    queryKey: ["sites", customerId],
    queryFn: () => api.listSites(customerId),
  });
  const [name, setName] = useState("");
  const [timezone, setTimezone] = useState("");

  const invalidate = () =>
    void qc.invalidateQueries({ queryKey: ["sites", customerId] });

  const createMut = useMutation({
    mutationFn: () => api.createSite(customerId, name.trim(), timezone.trim() || undefined),
    onSuccess: () => {
      setName("");
      setTimezone("");
      invalidate();
    },
  });
  const renameMut = useMutation({
    mutationFn: ({ id, newName }: { id: string; newName: string }) =>
      api.updateSite(id, { name: newName }),
    onSuccess: invalidate,
  });
  const deleteMut = useMutation({
    mutationFn: (id: string) => api.deleteSite(id),
    onSuccess: invalidate,
  });

  if (sites.isLoading) return <p>Loading sites…</p>;
  if (sites.error)
    return (
      <p className="error">Failed to load sites: {(sites.error as Error).message}</p>
    );

  const list = sites.data?.sites ?? [];

  return (
    <div className="sites-panel">
      <div className="sites-panel-head">
        <strong>Sites</strong>
        <span className="muted">
          Devices enroll into a site. Enrollment tokens and site-scoped rules need one.
        </span>
      </div>
      {list.length === 0 ? (
        <p className="sites-empty">No sites yet{canManage ? " — add the first one below." : "."}</p>
      ) : (
        <table className="data">
          <thead>
            <tr>
              <th>Name</th>
              <th>Timezone</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {list.map((s) => (
              <tr key={s.id}>
                <td>{s.name}</td>
                <td>{s.timezone || "—"}</td>
                <td>
                  {canManage && (
                    <IconActions>
                      <IconButton
                        label="Rename"
                        name={s.name}
                        icon={<EditIcon />}
                        onClick={() => {
                          const newName = prompt("New site name", s.name);
                          if (newName && newName.trim() && newName !== s.name)
                            renameMut.mutate({ id: s.id, newName: newName.trim() });
                        }}
                      />
                      <IconButton
                        label="Delete"
                        name={s.name}
                        icon={<TrashIcon />}
                        tone="danger"
                        onClick={() => {
                          if (confirm(`Delete site "${s.name}"?`))
                            deleteMut.mutate(s.id);
                        }}
                      />
                    </IconActions>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {canManage && (
        <form
          className="inline-form sites-add"
          onSubmit={(e) => {
            e.preventDefault();
            if (name.trim()) createMut.mutate();
          }}
        >
          <label>
            Site name
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="e.g. Head office"
              autoFocus={list.length === 0}
              required
            />
          </label>
          <label>
            Timezone (optional)
            <input
              value={timezone}
              onChange={(e) => setTimezone(e.target.value)}
              placeholder="Europe/Amsterdam"
            />
          </label>
          <button type="submit" className="primary" disabled={createMut.isPending}>
            {createMut.isPending ? "Adding…" : "Add site"}
          </button>
        </form>
      )}
      <ErrorText error={createMut.error} />
      <ErrorText error={renameMut.error} />
      <ErrorText error={deleteMut.error} />
    </div>
  );
}
