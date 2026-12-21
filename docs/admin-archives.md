# Archived build artifacts

Use the archives domain for bounded batches of files from an explicit numbered ALPHA, BETA or GAMMA build. Both actions read Jenkins. Downloads write files to a local directory supplied by the caller.

| Action | Required input | Optional input |
|---|---|---|
| list | job, build | glob |
| download | job, build, out | glob |

Input is a JSON object on stdin. Every value is a JSON string.

```sh
printf '%s\n' '{"job":"ALPHA/Example","build":"42","glob":"reports/*.xml"}' |
  jx --json admin archives list
```

The glob uses Go path matching. A single asterisk matches within a path component. Omitting the glob selects all artifact paths. Listing returns at most 1000 paths. A download selects at most 100 files with a combined byte limit of 512 MiB; a single file also has a 512 MiB limit. Invalid or duplicate paths and entries beyond these bounds are counted as omissions.

For download, provide a new output directory whose existing parent contains no symbolic links. The directory and subdirectories are created with mode 0700, and files with mode 0600. Existing files are never overwritten. A partial download is removed when possible; its status records any cleanup failure. The relative archive directory layout is preserved.

The download result lists file status, byte count and SHA-256 for completed files. Check `complete` and the omission counts. Files after a failed download or an aggregate limit are accounted for in the result.

The transport uses the dedicated Jenkins artifact host redirect policy already used for individual downloads. Authentication is confined to the configured Jenkins origin. Only the recognized static artifact host is allowed as a download redirect target, using an unauthenticated client. Responses and signed redirect destinations are excluded from error output.
