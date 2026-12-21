# Credentials administration

Use `jkit admin credentials ACTION --json` with a single JSON object on stdin.
In the ALPHA/BETA workspace use `jx --json admin credentials ACTION` and the
wrapper's approval and idempotency controls. Reads require Jenkins
`Credentials/View`. Mutations require the corresponding `Credentials/Create`,
`Credentials/Update` or `Credentials/Delete` permission.

| Action | JSON fields in addition to the store selector |
|---|---|
| `domains` | None |
| `list` | `domain` |
| `metadata` | `domain`, `id` |
| `usage` | `domain`, `id` |
| `create` | `domain`, `id`, `kind`, `scope`, `description`, `username`, `secret` |
| `rotate` | `domain`, `id`, `secret` |
| `delete` | `domain`, `id` |

All fields are strings. Set `store` to `system` for the controller store or
`folder` with `folder` set to a canonical ALPHA/BETA folder path. `domain` defaults
to `_`, the global domain within that store. Domains must already exist. Domain
names and IDs may contain ASCII letters, digits, `.`, `@`, `_` and `-`.

For creation, `kind` accepts `secret-text` or `username-password`. The default
`scope` is `GLOBAL`. `SYSTEM` is available in the system store. Set `username`
for `username-password` credentials with a public username. `description` is
optional. Supply the secret in the `secret` field via stdin to plan and apply.
Keep the JSON input in a protected stream from the secret source. Avoid putting
secret values in command arguments, shell history or an output file.

```sh
printf '%s\n' '{"store":"folder","folder":"ALPHA/example"}' \
  | jkit admin credentials domains --json
printf '%s\n' '{"store":"system","domain":"_","id":"example"}' \
  | jkit admin credentials usage --json
```

Mutation commands return an approval plan before submission. Submit the same
request via stdin with the approved hash. Rotation preserves the existing class,
scope, description and public username. It requires the plugin's redacted XML
response, and rejects unknown credential classes, additional XML fields and
secret usernames. A rotate request contains the replacement secret only.

`metadata` returns the ID, type name and description. `usage` lists job names
reported by the Jenkins Credentials Plugin fingerprint API. Consumer plugins
must participate in tracking, permissions may filter records, and administrators may
disable tracking. `complete` is always false. Review usage before deletion.

Creation and rotation submit the standard Credentials Plugin XML API and read
back the redacted configuration. `state=accepted` and `metadataVerified=true`
confirm agreement of the public configuration fields. Secret contents are
unobservable (`secretVerified=false`). Older credentials with a missing username
secrecy field or missing scope are refused for rotation. The API has no atomic
compare-and-set of credential secrets. Avoid concurrent edits to the same ID.
Successful deletion returns `state=verified` after the selected domain list
confirms absence. A lost response or mismatched readback returns
`state=needs_reconciliation`. Inspect the domain and reconcile the operation
before attempting another mutation.

The routes follow the [Credentials Plugin REST API](https://github.com/jenkinsci/credentials-plugin/blob/master/docs/user.adoc#rest-api).
