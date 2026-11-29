import { useId, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText } from "./ui";

/**
 * Site picker for a given customer that can also create a site in place.
 *
 * Several flows (enrollment tokens, deployment rules) need a site, and a new
 * customer has none. Rather than sending the user off to the Customers page,
 * this lets anyone with org.manage add one inline; the new site is selected
 * automatically. Renders no <form> so it is safe inside a parent form.
 */
export function SiteSelect({
  customerId,
  value,
  onChange,
  label = "Site",
}: {
  customerId: string;
  value: string;
  onChange: (siteId: string) => void;
  label?: string;
}) {
  const { can } = useAuth();
  const canCreate = can("org.manage");
  const qc = useQueryClient();
  const sites = useQuery({
    queryKey: ["sites", customerId],
    queryFn: () => api.listSites(customerId),
    enabled: customerId !== "",
  });
  const list = sites.data?.sites ?? [];
  const empty = !sites.isLoading && customerId !== "" && list.length === 0;

  const selectId = useId();
  const [adding, setAdding] = useState(false);
  const [name, setName] = useState("");
  const [timezone, setTimezone] = useState(
    () => Intl.DateTimeFormat().resolvedOptions().timeZone ?? "",
  );

  const createMut = useMutation({
    mutationFn: () =>
      api.createSite(customerId, name.trim(), timezone.trim() || undefined),
    onSuccess: async (site) => {
      await qc.invalidateQueries({ queryKey: ["sites", customerId] });
      onChange(site.id);
      setName("");
      setAdding(false);
    },
  });

  function create() {
    if (name.trim() && !createMut.isPending) createMut.mutate();
  }

  if (!customerId) {
    return (
      <label>
        {label}
        <select disabled value="">
          <option value="">Pick a customer first</option>
        </select>
      </label>
    );
  }

  const showForm = canCreate && (adding || empty);

  return (
    <div className="site-select">
      <div className="site-select-head">
        <label htmlFor={selectId}>{label}</label>
        {canCreate && !showForm && (
          <button type="button" className="link" onClick={() => setAdding(true)}>
            + New site
          </button>
        )}
      </div>
      <select
          id={selectId}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          disabled={empty}
          required
        >
          <option value="">
            {sites.isLoading
              ? "Loading sites…"
              : empty
                ? "This customer has no sites yet"
                : "Select a site…"}
          </option>
          {list.map((s) => (
            <option key={s.id} value={s.id}>
              {s.name}
            </option>
          ))}
      </select>

      {empty && !canCreate && (
        <p className="hint">
          This customer has no sites. Ask an administrator to add one on the{" "}
          <Link to="/customers">Customers</Link> page.
        </p>
      )}

      {showForm && (
        <div className="site-create" role="group" aria-label="New site">
          <div className="site-create-title">
            {empty ? "Create the first site for this customer" : "New site"}
          </div>
          <div className="site-create-row">
            <label>
              Name
              <input
                value={name}
                autoFocus
                placeholder="e.g. Head office"
                onChange={(e) => setName(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    create();
                  }
                }}
              />
            </label>
            <label>
              Timezone
              <input
                value={timezone}
                placeholder="Europe/Amsterdam"
                onChange={(e) => setTimezone(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    create();
                  }
                }}
              />
            </label>
          </div>
          <div className="site-create-actions">
            <button
              type="button"
              className="primary btn-sm"
              disabled={!name.trim() || createMut.isPending}
              onClick={create}
            >
              {createMut.isPending ? "Adding…" : "Add site"}
            </button>
            {!empty && (
              <button type="button" className="btn-sm" onClick={() => setAdding(false)}>
                Cancel
              </button>
            )}
          </div>
          <ErrorText error={createMut.error} />
        </div>
      )}
      <ErrorText error={sites.error} />
    </div>
  );
}
