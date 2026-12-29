# GitHub Pages project website

Tracks [issue #58](https://github.com/savitharaghunathan/shuttle/issues/58).

## Audience and content

The site is for software teams and individual engineers evaluating Shuttle. It introduces the issue-to-evidence workflow, local execution and trust boundary, persistent scheduling, verification, review handoff, and a short start path. Each section points to the relevant repository guide or source.

## Visual direction

Use a warm technical field-guide feel: cream paper, deep green ink, lime wayfinding marks, and restrained coral accents. Pair editorial serif headlines with compact sans-serif labels, a route diagram, and an uncluttered command panel. Avoid remote fonts and image dependencies so the page stays quick, portable, and easy to maintain.

## Build and deploy

- Keep the site as static HTML, CSS, and SVG under `site/`.
- `node site/build.mjs` validates required files and local references, then writes `site/dist/`.
- Build and upload the Pages artifact for pull requests; deploy only pushes to `main` or a manual run on `main`.
- Keep `site/dist/` generated and ignored. Preview instructions live in `docs/guides/website.md`.
