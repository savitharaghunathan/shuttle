import { useCallback, useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { apiGet, apiText } from "../api/client";
import type { Run } from "../api/types";
import type { Artifact, CandidateDiff } from "../api/types";
import ActionBar from "../components/ActionBar";
import LogViewer from "../components/LogViewer";
import StageList from "../components/StageList";

const TERMINAL = new Set(["succeeded", "failed", "cancelled"]);

export default function RunDetail() {
  const { id } = useParams<{ id: string }>();
  const navigate = useNavigate();
  const [run, setRun] = useState<Run | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [actionError, setActionError] = useState("");
  const [busy, setBusy] = useState(false);
  const [selectedStageId, setSelectedStageId] = useState<string | null>(null);
  const [diff, setDiff] = useState<CandidateDiff | null>(null);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [evidenceError, setEvidenceError] = useState("");

  const load = useCallback(async () => {
    if (!id) return;
    try {
      const data = await apiGet<Run>(`/v1/runs/${id}`);
      setRun(data);
      setError(null);
      setSelectedStageId((prev) => {
        if (prev && data.stages.some((s) => s.id === prev)) return prev;
        if (data.current_stage) {
          const match = data.stages.find((s) => s.id === data.current_stage);
          if (match) return match.id;
        }
        return data.stages[0]?.id ?? null;
      });
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [id]);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    if (!run) return;
    let cancelled = false;
    async function loadEvidence() {
      try {
        const [files, candidateDiff] = await Promise.all([
          apiGet<{ artifacts: Artifact[] }>(`/v1/runs/${run!.id}/artifacts`),
          apiGet<CandidateDiff>(`/v1/runs/${run!.id}/diff`),
        ]);
        if (!cancelled) { setArtifacts(files.artifacts ?? []); setDiff(candidateDiff); setEvidenceError(""); }
      } catch (err) {
        if (!cancelled) setEvidenceError(err instanceof Error ? err.message : String(err));
      }
    }
    void loadEvidence();
    return () => { cancelled = true; };
  }, [run?.id, run?.candidate_sha, run?.updated_at]);

  useEffect(() => {
    if (!run || TERMINAL.has(run.status) || busy) return;
    const timer = setInterval(() => {
      void load();
    }, 2000);
    return () => clearInterval(timer);
  }, [run?.status, run?.id, busy, load]);

  if (!id) {
    return (
      <main>
        <p className="error">Missing run id</p>
        <Link to="/">Back to runs</Link>
      </main>
    );
  }

  return (
    <main>
      <header className="page-header">
        <div>
          <p className="breadcrumb">
            <Link to="/">Runs</Link> / {shortId(id)}
          </p>
          <h1>Run {shortId(id)}</h1>
        </div>
        <Link className="button" to="/runs/new">
          New run
        </Link>
      </header>

      {error && <p className="error">{error}</p>}
      {!run && !error && <p className="muted">Loading…</p>}

      {run && (
        <>
          <dl className="meta">
            <div>
              <dt>Status</dt>
              <dd>
                <span className={`status status-${run.status}`}>
                  {run.status}
                </span>
              </dd>
            </div>
            <div>
              <dt>Repository</dt>
              <dd>{run.repo}</dd>
            </div>
            <div>
              <dt>Template</dt>
              <dd>{run.template_id}</dd>
            </div>
            <div>
              <dt>Current stage</dt>
              <dd>{run.current_stage || "—"}</dd>
            </div>
            <div>
              <dt>Agent</dt>
              <dd>
                {[run.agent, run.model].filter(Boolean).join(" / ") || "—"}
              </dd>
            </div>
            <div>
              <dt>Issue</dt>
              <dd>{run.issue_ref || "—"}</dd>
            </div>
            <div>
              <dt>Created</dt>
              <dd>{formatTime(run.created_at)}</dd>
            </div>
            <div>
              <dt>Updated</dt>
              <dd>{formatTime(run.updated_at)}</dd>
            </div>
            {run.parent_run_id && (
              <div>
                <dt>Parent</dt>
                <dd>
                  <Link to={`/runs/${run.parent_run_id}`}>
                    {shortId(run.parent_run_id)}
                  </Link>
                </dd>
              </div>
            )}
          </dl>

          {run.warnings && run.warnings.length > 0 && (
            <ul className="warnings">
              {run.warnings.map((w) => (
                <li key={w}>{w}</li>
              ))}
            </ul>
          )}

          <section>
            <h2>Actions</h2>
            <ActionBar
              run={run}
              busy={busy}
              onBusy={setBusy}
              onUpdated={(updated) => {
                setRun(updated);
                setActionError("");
              }}
              onRetryCreated={(newId) => {
                navigate(`/runs/${newId}`);
              }}
              onError={setActionError}
            />
            {approvalUnavailableReason(run) && <p className="notice">{approvalUnavailableReason(run)}</p>}
            {actionError && <p className="error">{actionError}</p>}
            {busy && <p className="muted">Action in progress…</p>}
          </section>

          <section aria-labelledby="delivery-heading">
            <h2 id="delivery-heading">Candidate and delivery</h2>
            <dl className="meta compact-meta">
              <div><dt>Mode</dt><dd>{run.delivery_mode || "pr"}</dd></div>
              <div><dt>Base SHA</dt><dd><code>{run.base_sha || "—"}</code></dd></div>
              <div><dt>Candidate SHA</dt><dd><code>{run.candidate_sha || "—"}</code></dd></div>
              <div><dt>Checked SHA</dt><dd><code>{run.checked_sha || "—"}</code></dd></div>
              <div><dt>Approved SHA</dt><dd><code>{run.approved_sha || "—"}</code></dd></div>
              <div><dt>Delivered SHA</dt><dd><code>{run.delivered_sha || "—"}</code></dd></div>
            </dl>
            {evidenceError && <p className="error">{evidenceError}</p>}
            {diff && <><h3>Candidate diff {diff.complete ? "" : "(incomplete or truncated)"}</h3><pre className="log-body evidence-body">{diff.diff}</pre></>}
            <h3>Verification checks</h3>
            {run.verification_results?.length ? <div className="table-wrap"><table className="runs-table"><thead><tr><th>Check</th><th>Phase</th><th>Outcome</th><th>Classification</th><th>Duration</th><th>SHA</th></tr></thead><tbody>{run.verification_results.map((check,index)=><tr key={`${check.check_name}-${check.phase}-${index}`}><td>{check.check_name}</td><td>{check.phase}</td><td>{check.outcome}</td><td>{check.classification || "—"}</td><td>{formatDuration(check.duration_ms)}</td><td><code>{check.sha}</code></td></tr>)}</tbody></table></div> : <p className="muted">No named check results recorded.</p>}
            <h3>Review</h3>
            {run.review_results?.length ? <ul>{run.review_results.map((review)=><li key={review.cycle}>Cycle {review.cycle}: <strong>{review.verdict}</strong> — {review.summary}{review.human_request ? ` · Human input: ${review.human_request}` : ""}</li>)}</ul> : <p className="muted">No review results recorded.</p>}
          </section>

          <section aria-labelledby="usage-heading">
            <h2 id="usage-heading">Usage and artifacts</h2>
            <p>Active time: {formatDuration(run.budget?.active_ms ?? 0)}; approval wait: {formatDuration(run.budget?.approval_wait_ms ?? 0)}; agent calls: {run.budget?.invocations ?? 0}; repairs: {run.budget?.repairs ?? 0}{run.budget?.max_repairs ? ` / ${run.budget.max_repairs}` : ""}.</p>
            <p>Estimated cost: {run.budget?.cost_known ? `$${((run.budget.cost_micros ?? 0) / 1_000_000).toFixed(4)}` : "unknown"}{run.budget?.stop_reason ? ` · stopped: ${run.budget.stop_reason}` : ""}</p>
            <ul className="artifact-list">{artifacts.map((artifact)=><ArtifactEntry key={artifact.name} runId={run.id} artifact={artifact}/>)}</ul>
          </section>

          <section className="detail-grid">
            <div>
              <h2>Stages</h2>
              <StageList
                stages={run.stages}
                selectedId={selectedStageId}
                onSelect={setSelectedStageId}
              />
            </div>
            <div>
              <h2>Log</h2>
              <LogViewer runId={run.id} stageId={selectedStageId} />
            </div>
          </section>
        </>
      )}
    </main>
  );
}

function shortId(id: string): string {
  return id.length > 8 ? id.slice(0, 8) : id;
}

function formatTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString();
}

function formatDuration(ms:number):string { const seconds=Math.max(0,Math.round(ms/1000));if(seconds<60)return `${seconds}s`;const minutes=Math.floor(seconds/60);return `${minutes}m ${seconds%60}s`; }

function approvalUnavailableReason(run:Run):string {
  if(!run.candidate_sha)return "";
  const test=run.stages.find((stage)=>stage.id==="test");
  if(test&&test.status!=="skipped"&&run.checked_sha!==run.candidate_sha)return "The recorded check SHA does not match the candidate. Shuttle will reject approval and mark the run failed so you can resume and rerun verification.";
  if(run.approved_sha&&run.approved_sha!==run.candidate_sha)return "Approval is stale because the candidate SHA changed. Resume the run to reverify and request approval again.";
  return "";
}

function ArtifactEntry({runId,artifact}:{runId:string;artifact:Artifact}){
  const [open,setOpen]=useState(false);const [body,setBody]=useState("");const [error,setError]=useState("");
  async function toggle(){if(open){setOpen(false);return}setOpen(true);if(body||error)return;try{const path=artifact.name.split("/").map(encodeURIComponent).join("/");setBody(await apiText(`/v1/runs/${runId}/artifacts/${path}`));}catch(err){setError(err instanceof Error?err.message:String(err));}}
  return <li><button type="button" onClick={()=>void toggle()}>{open?"Hide":"View"} <code>{artifact.name}</code></button> <span className="muted">({artifact.size} bytes)</span>{open&&(error?<p className="error">{error}</p>:<pre className="log-body evidence-body">{body||"Loading artifact…"}</pre>)}</li>;
}
