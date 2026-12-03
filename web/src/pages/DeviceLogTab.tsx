import { useState } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import * as api from "../api/client";
import { ErrorText, fmtRelative, fmtTime, Pagination, usePageSize, IconActions, IconButton } from "../components/ui";
import { JobOutputDialog, JobStatusBadge, jobLabel } from "./JobsPage";
import { EyeIcon } from "../components/icons";

const FINISHED = ["succeeded", "failed", "timed_out"];

/** Device page "Log" tab: the jobs dispatched to this device (scripts,
 *  package operations, agent upgrades), newest first, with their output
 *  in the same dialog as the Jobs page. The server returns the latest 200. */
export function DeviceLogTab({ deviceId }: { deviceId: string }) {
  const jobs = useQuery({
    queryKey: ["jobs", { device: deviceId }],
    queryFn: () => api.listJobs(deviceId),
    refetchInterval: 5_000,
    placeholderData: keepPreviousData,
  });
  const [open, setOpen] = useState<api.Job | null>(null);
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = usePageSize("device-log", 25);

  if (jobs.isLoading) return <p>Loading log…</p>;
  if (jobs.error) return <ErrorText error={jobs.error} />;
  const list = jobs.data?.jobs ?? [];
  if (list.length === 0)
    return (
      <div className="panel">
        <p className="muted" style={{ margin: 0 }}>
          No jobs have run on this device yet.
        </p>
      </div>
    );
  const lastPage = Math.max(0, Math.ceil(list.length / pageSize) - 1);
  const cur = Math.min(page, lastPage);
  const rows = list.slice(cur * pageSize, (cur + 1) * pageSize);
  return (
    <>
      <div className="card table-card">
        <table className="data">
          <thead>
            <tr>
              <th>Action</th>
              <th>Status</th>
              <th>Origin</th>
              <th>Created</th>
              <th>Finished</th>
              <th>Output</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((j) => (
              <tr key={j.id}>
                <td>{jobLabel(j)}</td>
                <td>
                  <JobStatusBadge status={j.status} />
                </td>
                <td className="muted">{j.schedule_id ? "schedule" : "manual"}</td>
                <td className="muted" title={fmtTime(j.created_at)}>
                  {fmtRelative(j.created_at)}
                </td>
                <td className="muted" title={j.finished_at ? fmtTime(j.finished_at) : undefined}>
                  {j.finished_at ? fmtRelative(j.finished_at) : "—"}
                </td>
                <td>
                  {FINISHED.includes(j.status) && (
                    <IconActions>
                      <IconButton label="View output" name={jobLabel(j)} icon={<EyeIcon />} onClick={() => setOpen(j)} />
                    </IconActions>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <Pagination
        page={cur}
        pageSize={pageSize}
        total={list.length}
        noun="jobs"
        onPage={setPage}
        onPageSize={(n) => {
          setPageSize(n);
          setPage(0);
        }}
      />
      {open && <JobOutputDialog job={open} onClose={() => setOpen(null)} />}
    </>
  );
}
