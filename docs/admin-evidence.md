# Build evidence

Use `jkit admin evidence ACTION --json`, or `jx --json admin evidence ACTION`
in an ALPHA/BETA workspace. Pass one JSON object on stdin. Every action requires
`job`, a canonical ALPHA/BETA job path, and `build`, a positive build number as a
string.

| Action | Additional fields |
|---|---|
| `downstream` | `depth` (default 3, max 5), `limit` (default 30, max 100 builds including the root) |
| `wait-stage` | `stage` or `stageId`, `timeout` (default 60, max 120 seconds), `interval` (default 2, max 10 seconds) |
| `export` | `out` (existing local directory) |

```sh
printf '%s\n' '{"job":"ALPHA/example","build":"42","depth":"3"}' \
  | jkit admin evidence downstream --json
printf '%s\n' '{"job":"ALPHA/example","build":"42","stage":"Build","timeout":"90"}' \
  | jkit admin evidence wait-stage --json
printf '%s\n' '{"job":"ALPHA/example","build":"42","out":"./reports"}' \
  | jkit admin evidence export --json
```

## Downstream builds

The command reads Blue Ocean's `NodeDownstreamBuildAction` references, resolves
only same-controller ALPHA/BETA build paths, and validates the exact numbered build
metadata before inspecting its descendants. It lists build results, edges and
terminal failures. Cycles do not expand the traversal. The request has a 60-second
deadline and caps each stage response at 1000 requested nodes and the graph at
1000 edges. Unsupported references, unavailable reads and caps appear in `gaps`.

The source covers downstream builds recorded by the Pipeline build step and
exposed by Blue Ocean. Older plugin versions, asynchronous queue items, access
restrictions or a missing graph may hide downstream builds. `complete` is always
false. A missing downstream record does not establish absence of triggered jobs.
See [NodeDownstreamBuildAction](https://github.com/jenkinsci/blueocean-plugin/blob/master/blueocean-pipeline-api-impl/src/main/java/io/jenkins/blueocean/listeners/NodeDownstreamBuildAction.java).

## Stage wait

The stage selector accepts a unique stage name, qualified path or exact ID. A
stage with a terminal result of SUCCESS, FAILURE, UNSTABLE or ABORTED returns
`state=terminal`, `finished=true` and `stage.result`. A completed build without
a terminal selected stage returns `state=build_finished_without_terminal_stage`.
An ambiguous name fails and requires `stageId`. A deadline returns
`state=timeout` and `finished=false`. The command reads PGV and falls back to
Blue Ocean on a PGV HTTP 404. Blue Ocean's bounded graph reports
`graphComplete=false`.

## Export

Creates a new HTML file with mode `0600` inside `out` and returns its absolute
path. The report contains the build identity and state, stage names, results
and durations, available SCM revision hashes and test counters. It omits raw
logs, build parameters, remote URLs, test error details and workspace paths.
Stage names are Jenkins metadata and HTTP URL userinfo is masked. Missing
information appears in `gaps`. Every report has `complete=false` because it
contains selected build evidence. The export has no external assets or scripts.
