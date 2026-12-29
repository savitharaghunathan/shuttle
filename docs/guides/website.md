# Shuttle project website

The public site introduces Shuttle to software teams evaluating local agent orchestration, explains its issue-to-evidence workflow and local trust boundary, and links to the repository guides. It is hosted at [savitharaghunathan.github.io/shuttle](https://savitharaghunathan.github.io/shuttle/).

## Preview locally

Node 22 or newer is enough; the site has no third-party build dependencies.

```sh
make site-build
make site-preview
```

Open <http://localhost:4173>. The build checks the document shell and local asset references before copying the static site into `site/dist/`.

## Update and publish

Edit `site/index.html`, `site/styles.css`, or `site/favicon.svg`, then run the local preview commands above. A pull request runs the same build as a check. Merging a site change to `main` builds and deploys it through `.github/workflows/pages.yml`; no generated files need to be committed.

The repository uses **GitHub Actions** as its Pages build and deployment source. The workflow deploys only from `main`; pull requests build the artifact but do not publish it. The first deployment can take several minutes to appear.
