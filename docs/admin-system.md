# Jenkins system administration

Pass the JSON object on stdin. Read operations return projected data. Changes
produce a plan by default and require the exact approval hash to submit.
In an ALPHA/BETA workspace use the journaled `jx --json admin system ACTION`
interface. A submitted asynchronous action may need a later read to verify
its outcome.

| Action | Input fields | Result |
| --- | --- | --- |
| `nodes` | None | Visible computers, regular and one-off executor states with visible ALPHA/BETA build identities, assigned labels, known numeric monitors and executor totals |
| `node` | `node` | State of a single computer, including temporary-offline and manual launch flags |
| `node-offline` | `node` | Mark a computer temporarily offline with a maintenance reason |
| `node-online` | `node` | Clear the temporary-offline flag |
| `node-connect` | `node` | Request the launcher of an offline, manually launchable computer |
| `queue` | None | Queue item IDs, visible ALPHA/BETA job identities, blocked/buildable/stuck flags, enqueue timestamp and scheduling reason category |
| `health` | None | Controller quiet-down state and visible node/executor and queue snapshots |
| `quiet-down` | None | Request quiet-down without blocking or restarting Jenkins |
| `cancel-quiet-down` | None | Cancel quiet-down |
| `plugins` | None | Installed plugin versions, enabled/active state, dependencies and required core versions |
| `plugin-updates` | None | Configured update-site cache timestamps, advertised updates, compatibility and required dependencies |
| `plugin-install` | `plugin`, `site` | Submit the configured site's compatible advertised release for installation on the next restart |
| `permissions` | Optional `job`, `node` | Current authenticated identity, exported authorities and scoped read checks |
| `roles` | Optional `type` (defaults to `globalRoles`), optional `role` | Role Strategy plugin assignments; a named role also returns its permission IDs |
| `libraries` | `folder` | Libraries declared directly in a standard ALPHA/BETA Jenkins folder |
| `library-default-version` | `folder`, `library`, `version` | Change an existing folder library's default version |
| `script-approvals` | None | Pending scripts and signatures counted from the Script Security admin page |

Read example:

```sh
printf '%s\n' '{"node":"linux-agent"}' | jx --json admin system node
```

Preview example:

```sh
printf '%s\n' '{"plugin":"example-plugin","site":"default"}' | jx --json admin system plugin-install
```

## Scope and verification

- Agent state comes from the core computer API. The endpoint for clearing
  temporary-offline is a toggle, with state checked immediately before POST.
  Jenkins provides no conditional compare-and-set on this endpoint. A concurrent
  administrator can still change the same state between the check and the POST.
  Readback distinguishes clearing that flag from establishing a connection.
  Controller node changes are excluded.
- Node monitor data depends on permissions and installed monitors. Missing
  values can be unknown. Queue reasons are classified from server text to avoid
  exposing values from arbitrary plugin-generated messages.
- Health is a core scheduler snapshot. JVM, disk, and CPU telemetry may require
  site-specific metrics configuration. There is no implicit metrics credential.
- Plugin installation uses the configured update site cache and the standard
  Jenkins plugin manager form. Explicit site IDs and single plugin names are
  required. The plan rejects missing/ambiguous compatibility evidence and
  releases requiring additional dependency installs or updates. The standard
  install API selects the current release from that site, so concurrent catalog
  changes cannot be atomically prevented. A new update-center job is a submission
  observation; installation and activation will require subsequent verification.
  No dynamic loading, restart, URL downloads, or uploads are requested.
- Role inventory requires the Role Strategy plugin and its configured permissions.
  Role types are `globalRoles`, `projectRoles` and `slaveRoles`. Authorities and
  role definitions alone cannot establish the effective ACL of every job or agent.
- Folder library inventory uses the standard FolderLibraries configuration
  property. The change requires an existing single identifiable library and
  an existing plain-text defaultVersion. Other XML is preserved byte-for-byte
  in the request. The saved folder is read before and after submission, with
  a SHA-256 precondition on the complete prior configuration. Jenkins does not
  expose an atomic conditional config.xml update. Global Library descriptors
  have no exported JSON inventory or standard narrowly scoped management API.
- Script Security does not export pending requests through its JSON API. The
  read-only action counts known request markers on its privileged administrative
  page and fails on an unrecognized layout. It does not emit script bodies,
  signatures, or URLs. Classpath requests are loaded separately by the page's
  JavaScript and their availability is reported explicitly.
- Permission denial and unavailable endpoints should be investigated through
  the Jenkins administrator. The client does not substitute raw script console,
  generic configuration access, or an unrestricted API request.

Implementation references:

- [Jenkins Computer](https://javadoc.jenkins.io/hudson/model/Computer.html)
- [Jenkins ComputerSet](https://javadoc.jenkins.io/hudson/model/ComputerSet.html)
- [Jenkins Queue](https://javadoc.jenkins.io/hudson/model/Queue.html)
- [Jenkins controller](https://javadoc.jenkins.io/jenkins/model/Jenkins.html)
- [Plugin Manager](https://javadoc.jenkins.io/hudson/PluginManager.html)
- [Update Center](https://javadoc.jenkins.io/hudson/model/UpdateCenter.html)
- [Role Strategy plugin API](https://github.com/jenkinsci/role-strategy-plugin/blob/master/src/main/java/com/michelin/cio/hudson/plugins/rolestrategy/RoleBasedAuthorizationStrategy.java)
- [Folder Libraries](https://github.com/jenkinsci/pipeline-groovy-lib-plugin/blob/master/src/main/java/org/jenkinsci/plugins/workflow/libs/FolderLibraries.java)
- [Script Approval page](https://github.com/jenkinsci/script-security-plugin/blob/master/src/main/resources/org/jenkinsci/plugins/scriptsecurity/scripts/ScriptApproval/index.jelly)
