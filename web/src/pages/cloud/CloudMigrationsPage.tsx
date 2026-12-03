import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link, useSearchParams } from "react-router-dom";
import * as api from "../../api/client";
import { StatCard } from "../../components/charts";
import { EmptyState, ErrorText, PageHeader } from "../../components/ui";
import { MIGRATION_ACTIVE, MigrationsTable } from "./CloudMigrations";

type Filter = "active" | "failed" | "all";

/** Moves and copies of tenants between servers (the last week). Started
 * from the Tenants page; details, errors and checks open per row. */
export function CloudMigrationsPage() {
  const [params, setParams] = useSearchParams();
  const q = useQuery({
    queryKey: ["cloud-migrations"],
    queryFn: () => api.listCloudMigrations(),
    refetchInterval: (query) => (query.state.data?.migrations.some(MIGRATION_ACTIVE) ? 2_500 : 20_000),
  });
  const list = useMemo(() => q.data?.migrations ?? [], [q.data]);
  const active = list.filter(MIGRATION_ACTIVE);
  const failed = list.filter((m) => m.status === "failed");
  const [filter, setFilter] = useState<Filter>("all");
  const shown = filter === "active" ? active : filter === "failed" ? failed : list;

  if (q.isLoading) return <p>Loading…</p>;
  if (q.error) return <ErrorText error={q.error} />;

  const succeeded = list.filter((m) => m.status === "succeeded");
  const downtimes = succeeded.map((m) => m.downtime_seconds).filter((d): d is number => d != null);
  const avgDown = downtimes.length ? downtimes.reduce((a, b) => a + b, 0) / downtimes.length : null;

  return (
    <div>
      <PageHeader
        title="Moves & copies"
        description="Tenants moved or copied between servers in the last week. Start one on the Tenants page: select tenants, then Move / copy."
        actions={
          <Link to="/cloud/tenants" className="btn">
            Go to tenants
          </Link>
        }
      />
      {list.length === 0 ? (
        <EmptyState title="No moves or copies this week">
          Select one or more tenants on the <Link to="/cloud/tenants">Tenants</Link> page and use Move / copy.
          The dialog can run a pre-flight test first.
        </EmptyState>
      ) : (
        <>
          <div className="stat-grid">
            <StatCard label="In progress" value={`${active.length}`} tone={active.length ? "warn" : "default"} />
            <StatCard label="Succeeded" value={`${succeeded.length}`} tone="ok" />
            <StatCard label="Failed" value={`${failed.length}`} tone={failed.length ? "error" : "ok"} />
            <StatCard
              label="Avg. downtime"
              value={avgDown == null ? "—" : avgDown < 60 ? `${Math.round(avgDown)}s` : `${Math.round(avgDown / 60)} min`}
              sub="of successful moves"
            />
          </div>
          <div className="toolbar">
            <select value={filter} onChange={(e) => setFilter(e.target.value as Filter)} aria-label="Show">
              <option value="all">All (last 7 days)</option>
              <option value="active">In progress</option>
              <option value="failed">Failed</option>
            </select>
            <span className="muted toolbar-count">
              {shown.length} of {list.length}
            </span>
          </div>
          {shown.length === 0 ? (
            <p className="muted">Nothing here.</p>
          ) : (
            <MigrationsTable
              migrations={shown}
              initialOpen={params.get("open")}
              onOpenChange={(id) => setParams(id ? { open: id } : {}, { replace: true })}
            />
          )}
        </>
      )}
    </div>
  );
}
