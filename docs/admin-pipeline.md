# Pipeline actions

Use `jkit admin pipeline ACTION --json` with JSON on stdin. Use string values
even for numbers. Job names start with ALPHA or BETA. All actions except lint
require `job`. Actions on an existing build also require `build`.

| Action | Additional fields and behavior |
|---|---|
| list | Direct children of a folder |
| search | Literal case-insensitive `query`, up to 64 folders and 1000 results. Inspect remainingFolders and truncated. |
| params | Parameter definitions and permitted defaults |
| lint | `script` only. Sends source to Jenkins Declarative Pipeline validation. Inspect valid. Compiler text is withheld. |
| scan | Best-effort parsed branch source scan |
| index | Request indexing. Jenkins may start builds. |
| enable, disable | Change job state and read it back |
| cancel | `id` of a queued item belonging to the named job |
| changes | Build commit IDs and timestamps |
| input | Pending input IDs and parameter names for the build |
| approve, deny | Build and input `id`. For approval with fields supply `params` as a JSON-encoded string map. Secret inputs are rejected. |
| rebuild | Submit the build's recorded parameters after checking current definitions. Reject missing, masked or sensitive values. |
| replay | Replay a build with its original script or a replacement `script` using Workflow CPS |
| restart | `stage` of a Declarative Pipeline build to restart |

Rebuild, replay, restart, input decisions, indexing, cancellation and enablement
changes require a reviewed plan. Replay and restart acknowledge scheduling.
Check the resulting build separately. Plugin support and Jenkins permissions
apply to each action.
