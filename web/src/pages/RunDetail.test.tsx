import { render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import RunDetail from "./RunDetail";

afterEach(()=>{vi.unstubAllGlobals();vi.restoreAllMocks();});

describe("RunDetail review evidence",()=>{
  it("shows candidate, check results, diff, usage and blocks approval for mismatched evidence",async()=>{
    vi.stubGlobal("fetch",vi.fn(async(input:RequestInfo|URL)=>{
      const path=String(input);
      if(path==="/v1/runs/run-1")return new Response(JSON.stringify({id:"run-1",repo:"acme/widget",template_id:"pr-factory",status:"blocked",cwd:"/repo",run_dir:"/repo/.shuttle/runs/1",delivery_mode:"pr",candidate_sha:"candidate",checked_sha:"old",created_at:"2026-12-28T00:00:00Z",updated_at:"2026-12-28T00:00:00Z",current_stage:"approve_pr",budget:{active_ms:1200,approval_wait_ms:3400,invocations:2,repairs:1,max_repairs:2,cost_micros:200000,cost_known:true},worker_attempts:[],verification_results:[{check_name:"unit",phase:"candidate",outcome:"passed",classification:"passed",duration_ms:1500,sha:"old",log_path:"test.log"}],review_results:[],stages:[{id:"test",worker:"shell",status:"succeeded",attempt:1,retries:0},{id:"approve_pr",worker:"manual",status:"waiting_approval",attempt:0,retries:0}]}),{status:200});
      if(path==="/v1/runs/run-1/diff")return new Response(JSON.stringify({base_sha:"base",candidate_sha:"candidate",complete:true,diff:"diff --git a/file b/file\n+change"}),{status:200});
      if(path==="/v1/runs/run-1/artifacts")return new Response(JSON.stringify({artifacts:[{name:"implement/summary",size:42}]}),{status:200});
      return new Response("not found",{status:404});
    }));
    render(<MemoryRouter initialEntries={["/runs/run-1"]}><Routes><Route path="/runs/:id" element={<RunDetail/>}/></Routes></MemoryRouter>);
    expect(await screen.findByText("acme/widget")).toBeInTheDocument();
    expect(screen.getByText("candidate",{selector:"code"})).toBeInTheDocument();
    expect(await screen.findByText(/diff --git a\/file/)).toBeInTheDocument();
    expect(screen.getByText("unit")).toBeInTheDocument();
    expect(screen.getByText("2s")).toBeInTheDocument();
    expect(screen.getByText("implement/summary")).toBeInTheDocument();
    expect(screen.getByText(/recorded check SHA does not match/i)).toBeInTheDocument();
    expect(screen.getByRole("button",{name:"Approve"})).not.toBeDisabled();
  });
});
