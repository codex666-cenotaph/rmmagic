import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import * as api from "../api/client";
import { ErrorText, Modal, PageHeader, Pagination, fmtRelative, usePageSize, IconActions, IconButton } from "../components/ui";
import { EyeIcon } from "../components/icons";

const STATUS_CLASS: Record<api.JobStatus, string> = {
  pending: "",
  sent: "",
  running: "",
  succeeded: "on",
  failed: "off",
  timed_out: "off",
  expired: "off",
};

export function JobStatusBadge({ status }: { status: api.JobStatus }) {
  return <span className={`badge ${STATUS_CLASS[status] ?? ""}`}>{status.replace("_", " ")}</span>;
}

// jobLabel describes what a job runs: a script by name, or a package
// install/remove with its package list.
export function jobLabel(j: api.Job): string {
  if (j.kind === "package_install" || j.kind === "package_remove") {
    const verb = j.kind === "package_install" ? "Install" : "Remove";
    const pkgs = j.spec?.packages?.join(", ") ?? "";
    return `${verb} ${pkgs}`;
  }
  if (j.kind === "agent_upgrade") return "Upgrade agent";
  if (j.kind === "cloud_task") return "CloudManager task";
  if (j.kind === "os_update") {
    if (j.parameters?.ACTION === "install") return "OS update install";
    if (j.parameters?.ACTION === "reboot") return "Restart device";
    return "OS update scan";
  }
  return j.script_name ?? "script";
}

export function JobsPage() {
  const jobs = useQuery({
    queryKey: ["jobs"],
    queryFn: () => api.listJobs(),
    refetchInterval: 5_000,
  });
  const [outputJob, setOutputJob] = useState<api.Job | null>(null);
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = usePageSize("jobs", 50);

  if (jobs.isLoading) return <p>Loading jobs…</p>;
  if (jobs.error)
    return <p className="error">Failed to load jobs: {(jobs.error as Error).message}</p>;

  const list = jobs.data?.jobs ?? [];
  // The list refreshes every 5s; stay on a page that still exists.
  const lastPage = Math.max(0, Math.ceil(list.length / pageSize) - 1);
  const cur = Math.min(page, lastPage);
  const rows = list.slice(cur * pageSize, (cur + 1) * pageSize);

  return (
    <div>
      <PageHeader title="Jobs" description="Script runs and package operations dispatched to your devices." />
      {list.length === 0 && <p className="muted">No jobs have been dispatched yet.</p>}
      <table className="data">
        <thead>
          <tr>
            <th>Action</th>
            <th>Device</th>
            <th>Status</th>
            <th>Origin</th>
            <th>Created</th>
            <th>Finished</th>
            <th>Output</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((j) => (
            <tr
              key={j.id}
              data-ai-context={`job ${jobLabel(j)} (job id ${j.id}) on device ${j.hostname} (device id ${j.device_id})`}
            >
              <td>{jobLabel(j)}</td>
              <td>{j.hostname}</td>
              <td>
                <JobStatusBadge status={j.status} />
              </td>
              <td>{j.schedule_id ? "schedule" : "manual"}</td>
              <td>{fmtRelative(j.created_at)}</td>
              <td>{fmtRelative(j.finished_at)}</td>
              <td>
                {["succeeded", "failed", "timed_out"].includes(j.status) && (
                  <IconActions>
                    <IconButton label="View output" name={jobLabel(j)} icon={<EyeIcon />} onClick={() => setOutputJob(j)} />
                  </IconActions>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {list.length > 0 && (
        <Pagination
          page={cur}
          pageSize={pageSize}
          total={list.length}
          noun="jobs"
          onPage={(p) => {
            setPage(p);
            window.scrollTo({ top: 0 });
          }}
          onPageSize={(n) => {
            setPageSize(n);
            setPage(0);
          }}
        />
      )}
      {outputJob && <JobOutputDialog job={outputJob} onClose={() => setOutputJob(null)} />}
    </div>
  );
}

export function JobOutputDialog({ job, onClose }: { job: api.Job; onClose: () => void }) {
  const output = useQuery({
    queryKey: ["job-output", job.id],
    queryFn: () => api.getJobOutput(job.id),
  });

  return (
    <Modal title={`${jobLabel(job)} on ${job.hostname}`} onClose={onClose} resizable>
      <p>
        <JobStatusBadge status={job.status} />{" "}
        {output.data?.exit_code != null && (
          <span className="muted">exit code {output.data.exit_code}</span>
        )}
      </p>
      {output.isLoading && <p>Loading output…</p>}
      <ErrorText error={output.error} />
      {output.data && (
        <pre className="output-pre">
          {output.data.output || "(no output)"}
        </pre>
      )}
      <div className="row-actions">
        <button type="button" onClick={onClose}>
          Close
        </button>
      </div>
    </Modal>
  );
}
