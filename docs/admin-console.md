# Bounded console streaming

`jkit console JOB BUILD --json` returns newline-delimited JSON as a build's
console arrives. Use an explicit positive build number and canonical ALPHA/BETA
job path. HTTPS or loopback and an already configured Jenkins account are
required. HTTP redirects are rejected to preserve the selected build endpoint.

```sh
jkit console ALPHA/tools/example 42 --json --regex 'ERROR|Exception' --follow --tail 100 --timeout 60s
```

- `--regex` accepts Go RE2 expressions (up to 512 bytes). An empty expression
  matches all projected lines. Filtering happens after masking.
- `--tail` selects the initial last N physical LF-terminated lines before
  filtering, default 80 and maximum 1000. A value of zero starts at the first
  observed line. The initial capture scans progressively within the same
  byte/deadline budget as follow.
- `--follow` continues reading new complete lines after the initial snapshot.
  The command reuses the existing progressiveText offset and replay handling.
- `--timeout` bounds the entire console streaming session to 1–120 seconds,
  default 30. The command stops after 64 MiB of received projected text or
  5000 emitted matching records. Overlong physical lines (above 8192 bytes)
  are dropped whole. An unfinished final line is emitted only once Jenkins
  reports the console complete.
- Masking covers the configured token, URL userinfo, common credential
  assignments and authorization headers, recognized token formats, and
  private-key blocks. A dropped overlong line can hide the start of a private
  key block, so further text is conservatively masked until an end marker.
  Arbitrary secrets embedded without context cannot be detected reliably.
  Do not use secret values as filter expressions.

Each output record is JSON, for example:

```json
{"type":"line","sequence":23,"text":"ERROR Build failed"}
{"type":"summary","state":"completed","lines":23,"matched":1,"omittedLines":3}
```

Sequence is the ordinal of an observed physical line in this session.
`matched` counts emitted matching records, and `omittedLines` counts completed
lines dropped for the initial tail or overlong-line bound. Unmatched lines and
unfinished partial lines do not contribute to that omission counter.

The final summary has one of these states:

| State | Meaning |
| --- | --- |
| `completed` | The console provider reported completion |
| `snapshot` | Initial snapshot delivered, log could still grow |
| `timeout` | The session deadline/cancellation ended the read |
| `limit` | A byte or record bound ended the read |
| `unavailable` | The log was unavailable, could not advance, or could not be read safely |

An unavailable read returns a nonzero exit and generic error text. The other
states return successful transport status, including partial samples on timeout
or limit. Inspect the summary state every time. Console completion does not
establish the build result.
