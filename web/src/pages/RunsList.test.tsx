import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import RunsList from "./RunsList";

afterEach(()=>{vi.unstubAllGlobals();vi.restoreAllMocks();});

describe("RunsList",()=>{
  it("filters runs by repo and exposes attention and queue controls",async()=>{
    const requests:string[]=[];
    const fetchMock=vi.fn(async(input:RequestInfo|URL,init?:RequestInit)=>{
      const path=String(input);requests.push(`${init?.method??"GET"} ${path}`);
      if(path.startsWith("/v1/runs"))return new Response(JSON.stringify([{id:"run-a",repo:"acme/one",template_id:"demo",status:"blocked",current_stage:"approve",created_at:"2026-12-28T00:00:00Z",updated_at:"2026-12-28T00:00:00Z"}]),{status:200});
      if(path==="/v1/repos")return new Response(JSON.stringify({repos:[{repo:"acme/one",status:"ready"},{repo:"acme/two",status:"error"}]}),{status:200});
      if(path==="/v1/attention")return new Response(JSON.stringify({items:[{run_id:"run-a",repo:"acme/one",status:"blocked",current_stage:"approve",updated_at:"2026-12-28T00:00:00Z",reasons:["approval required"]}]}),{status:200});
      if(path==="/v1/queue")return new Response(JSON.stringify({paused:false,entries:[{id:1,repo:"acme/one",run_id:"run-a",priority:0,state:"queued",position:1,created_at:"2026-12-28T00:00:00Z",updated_at:"2026-12-28T00:00:00Z"}]}),{status:200});
      return new Response("",{status:200});
    });
    vi.stubGlobal("fetch",fetchMock);
    render(<MemoryRouter><RunsList/></MemoryRouter>);
    expect(await screen.findByText("approval required")).toBeInTheDocument();
    expect((await screen.findAllByRole("link",{name:"run-a"})).length).toBeGreaterThan(0);
    fireEvent.change(screen.getByRole("combobox",{name:"Filter runs by repository"}),{target:{value:"acme/one"}});
    await waitFor(()=>expect(requests).toContain("GET /v1/runs?repo=acme%2Fone"));
    fireEvent.click(screen.getByRole("button",{name:"Pause"}));
    await waitFor(()=>expect(requests).toContain("POST /v1/queue/pause"));
  });
});
