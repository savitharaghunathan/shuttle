import { useCallback, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { apiGet, apiPost } from "../api/client";
import type { QueueEntry, RepoStatus } from "../api/types";

export type RunSummary = {
  id: string;
  repo: string;
  template_id: string;
  status: string;
  agent?: string;
  model?: string;
  issue_ref?: string;
  created_at: string;
  updated_at: string;
  current_stage: string;
};

type AttentionItem = { run_id: string; repo: string; status: string; current_stage: string; updated_at: string; reasons: string[] };
type QueueList = { paused: boolean; entries: QueueEntry[] };

export default function RunsList() {
  const [runs, setRuns] = useState<RunSummary[] | null>(null);
  const [repos, setRepos] = useState<RepoStatus[]>([]);
  const [repoFilter, setRepoFilter] = useState("");
  const [attention, setAttention] = useState<AttentionItem[]>([]);
  const [queue, setQueue] = useState<QueueList | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [queueBusy, setQueueBusy] = useState(false);

  const refresh = useCallback(async () => {
    try {
      const query = repoFilter ? `?repo=${encodeURIComponent(repoFilter)}` : "";
      const [runList, repoList, attentionList, queueList] = await Promise.all([
        apiGet<RunSummary[]>(`/v1/runs${query}`),
        apiGet<{ repos: RepoStatus[] }>("/v1/repos"),
        apiGet<{ items: AttentionItem[] }>("/v1/attention"),
        apiGet<QueueList>("/v1/queue"),
      ]);
      setRuns(runList ?? []);
      setRepos(repoList.repos ?? []);
      setAttention(attentionList.items ?? []);
      setQueue(queueList);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [repoFilter]);

  useEffect(() => {
    void refresh();
    const timer = setInterval(() => void refresh(), 5000);
    return () => clearInterval(timer);
  }, [refresh]);

  async function queueAction(action: "pause" | "resume" | "drain") {
    setQueueBusy(true);
    try {
      await apiPost(`/v1/queue/${action}`);
      await refresh();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setQueueBusy(false);
    }
  }

  async function cancelQueued(entry:QueueEntry){setQueueBusy(true);try{await apiPost(`/v1/queue/${entry.id}/cancel`);await refresh();}catch(err){setError(err instanceof Error?err.message:String(err));}finally{setQueueBusy(false);}}

  return (
    <main>
      <header className="page-header">
        <h1>Shuttle</h1>
        <Link className="button" to="/runs/new">New run</Link>
      </header>

      {error && <p className="error">{error}</p>}

      <section aria-labelledby="attention-heading">
        <h2 id="attention-heading">Needs attention</h2>
        {attention.length === 0 ? <p className="muted">No approvals, failed checks, or exhausted repairs.</p> : (
          <ul className="attention-list">
            {attention.map((item) => <li key={`${item.repo}/${item.run_id}`}>
              <Link to={`/runs/${item.run_id}`}>{shortId(item.run_id)}</Link>
              <span>{item.repo}</span><span>{item.current_stage || item.status}</span>
              <span>{item.reasons.join(" · ")}</span>
            </li>)}
          </ul>
        )}
      </section>

      <section aria-labelledby="queue-heading">
        <header className="section-header"><h2 id="queue-heading">Queue</h2>
          {queue && <div className="action-bar">
            <button type="button" disabled={queueBusy || queue.paused} onClick={() => void queueAction("pause")}>Pause</button>
            <button type="button" disabled={queueBusy || !queue.paused} onClick={() => void queueAction("resume")}>Resume</button>
            <button type="button" disabled={queueBusy} onClick={() => void queueAction("drain")}>Drain</button>
          </div>}
        </header>
        {queue && <p className="muted">Dispatch {queue.paused ? "paused" : "running"}; {queue.entries.filter((entry) => entry.state === "claimed").length} active.</p>}
        {queue?.entries.length ? <div className="table-wrap"><table className="runs-table"><thead><tr><th>Position</th><th>Repo</th><th>Run</th><th>State</th><th>Priority</th><th>Details</th></tr></thead><tbody>
          {queue.entries.map((entry) => <tr key={entry.id}><td>{entry.position || "—"}</td><td>{entry.repo}</td><td><Link to={`/runs/${entry.run_id}`}>{shortId(entry.run_id)}</Link></td><td>{entry.state}</td><td>{entry.priority}</td><td>{entry.last_error || (entry.lease_until ? `Lease until ${formatTime(entry.lease_until)}` : "")}{entry.state==="queued"&&<button type="button" disabled={queueBusy} onClick={()=>void cancelQueued(entry)}>Cancel</button>}</td></tr>)}
        </tbody></table></div> : <p className="muted">Queue is empty.</p>}
      </section>

      <section aria-labelledby="runs-heading">
        <header className="section-header"><h2 id="runs-heading">Runs</h2>
          <label className="repo-filter"><span>Repository</span><select aria-label="Filter runs by repository" value={repoFilter} onChange={(event) => setRepoFilter(event.target.value)}><option value="">All repositories</option>{repos.map((repo) => <option key={repo.repo} value={repo.repo} disabled={repo.status !== "ready"}>{repo.repo}{repo.status === "error" ? " — unavailable" : ""}</option>)}</select></label>
        </header>
        {runs === null && !error && <p className="muted">Loading runs…</p>}
        {runs !== null && runs.length === 0 && !error && <p className="empty">No runs yet. <Link to="/runs/new">Create a run</Link> to get started.</p>}
        {runs !== null && runs.length > 0 && <div className="table-wrap"><table className="runs-table"><thead><tr><th>ID</th><th>Repo</th><th>Template</th><th>Status</th><th>Stage</th><th>Agent</th><th>Issue</th><th>Updated</th></tr></thead><tbody>
          {runs.map((run) => <tr key={`${run.repo}/${run.id}`}><td><Link to={`/runs/${run.id}`}>{shortId(run.id)}</Link></td><td>{run.repo}</td><td>{run.template_id}</td><td><span className={`status status-${run.status}`}>{run.status}</span></td><td>{run.current_stage}</td><td>{[run.agent, run.model].filter(Boolean).join(" / ") || "—"}</td><td className="issue">{run.issue_ref || "—"}</td><td>{formatTime(run.updated_at)}</td></tr>)}
        </tbody></table></div>}
      </section>
    </main>
  );
}

function shortId(id: string): string { return id.length > 8 ? id.slice(0, 8) : id; }
function formatTime(iso: string): string { const d = new Date(iso); return Number.isNaN(d.getTime()) ? iso : d.toLocaleString(); }
