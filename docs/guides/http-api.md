# HTTP API (`shuttle serve`)

`shuttle serve` binds an unauthenticated API to `127.0.0.1:8080` (localhost only). The dashboard is at `http://127.0.0.1:8080/`; building the binary embeds it and needs **Node 22+**. The full contract is [`api/openapi.yaml`](../../api/openapi.yaml), also served at `/openapi.yaml`.

- **Repos:** one server serves every repo in the registry (`$SHUTTLE_HOME`), each with its own store and work root. `GET /v1/repos` lists each as `ready` or `error`. An errored repo (missing path, store failure, or shared store) returns 503 on create; the others keep working. Repos added or removed with `shuttle import` take effect after a restart.
- **Target repo:** create takes `"repo": "owner/name"` (case-insensitive). It can be omitted when one repo is loaded, and an issue URL picks its own repo. Run ids work across repos, so `GET /v1/runs/{id}` needs no repo.
- **Create:** `template_id` is required; `"headless": true` swaps in the headless template. `pr-factory` and `sdlc` need exactly one of `spec_path` (absolute) or `issue_url`. The issue's repo must be registered, or the create returns 400 with an import hint. Fetch failures return 502. The dashboard sends `issue_url` when it can.
- **Errors:** `cwd` and `auto_import: true` return 400. A `spec_path` run with several repos loaded needs `repo` (400). An unknown `repo` returns 404. A run id prefix under 8 characters returns 400; a prefix matching runs in more than one repo returns 409.
- **Async:** create, retry, resume, and approve return promptly. Poll `GET /v1/runs/{id}`, or add `?wait=1` to block until a gate or terminal status. Resume and approve return 202 async and 200 with wait; create and retry return 201.
- **Artifacts:** `GET /v1/runs/<run-id>/artifacts` and `.../artifacts/<stage>/summary`, with the same names as `shuttle artifacts`.

Run JSON includes `outputs_mode` (`strict` or `bridge`) when the template declares stage outputs.
