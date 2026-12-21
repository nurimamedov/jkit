# Job administration

Use `jkit admin jobs ACTION --json` with one JSON object on stdin. Write actions return a plan first. Submit the same input with the returned approval hash to apply. In ALPHA/BETA use `jx --json admin jobs ACTION` and its approval and idempotency options.

| Action | Input fields | Operation |
|---|---|---|
| create-folder | job | New ordinary folder beneath an existing folder |
| create-freestyle | job | New empty, disabled freestyle job |
| create-multibranch | job, branch, script | New Git-based multibranch pipeline using the repository and credential ID for this folder in `JKIT_SCM_ROOTS`. Jenkins may index and build immediately. |
| copy | job, destination | Copy standalone job configuration across folders. Automatic triggers and managed branch jobs are rejected, and build history is excluded. |
| rename | job, destination | Change the name in the same folder |
| move | job, destination | Move to another folder, preserving the name |
| delete | job | Delete job and its history |
| patch | job, intent, value, name (parameter intents) | Edit a supported XML field or add a supported configuration element |
| history | job | Read the current semantic configuration fingerprint and visible retained history revisions |
| rollback | job, revision, expected_sha256 | Restore a retained configuration revision; expected_sha256 is the current fingerprint returned by history |
| fingerprint | xml | Compute a normalized configuration SHA-256 from a local XML string without contacting Jenkins. Use this to build a drift manifest from versioned job XML. |
| drift | folder, manifest | Compare visible inventory recursively with a JSON-encoded dictionary of full job paths to semantic configuration SHA-256 fingerprints |

Every job path is canonical and rooted at ALPHA or BETA. Creating, deleting, renaming, and moving these product roots is forbidden. Rename, move and delete require visible idle build state or empty folder/multibranch inventory. Move uses the CloudBees Folder relocation endpoint; rollback requires Job Config History. Access controls can hide jobs, and the absence of a visible job is not proof of global absence.

Patch intents:

- `scm-branch` takes a literal Git branch. Standalone Git SCM is supported, as is the wildcard branch filter on a single GitSCMSource.
- `scm-script` takes a repository-relative SCM script path.
- `inline-script` replaces the script on an existing inline pipeline definition. It does not invoke the Jenkins script console.
- `parameter-default` edits an existing uniquely named string, text or boolean parameter. `parameter-add` adds a new string parameter, with the given value as its default.
- `schedule` edits or creates a TimerTrigger. `parameterized-schedule` edits or creates the Parameterized Scheduler trigger. An empty value clears an existing specification.
- `retention-days` and `retention-builds` set a LogRotator value, from -1 (unlimited) to 1000000.
- `copy-artifact-allow` and `copy-artifact-revoke` add or remove one exact consumer from the [Copy Artifact permission list](https://github.com/jenkinsci/copyartifact-plugin/blob/master/src/main/java/hudson/plugins/copyartifact/CopyArtifactPermissionProperty.java). An explicit nested wildcard such as `ALPHA/test_results/*` grants access to the matching subtree.
- `copy-artifact-project` changes the source project of a single freestyle CopyArtifact builder.

Unsupported or ambiguous structures are rejected. Edits preserve unrelated XML bytes and are checked against read-back configuration fingerprints. Jenkins may normalize XML or rewrite references; a response with `verified: false` requires manual investigation. Schedule and repository changes may trigger builds, while retention changes can remove older history.

Drift compares regular folders and job containers up to 1000 visible entries; computed multibranch children are excluded. A missing manifest path is reported as missing or not visible. No config.xml, scripts, parameter defaults or historical secret fields leave the process through the plan or result. A known masked secret placeholder prevents rewriting a configuration.

Each mutation is submitted once. Jenkins offers no conditional update or transaction across read, write and verification. A concurrent external change can occur in that window, and acknowledgement loss must be reconciled from fresh state before any further approved operation.
