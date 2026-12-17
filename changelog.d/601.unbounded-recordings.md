### Changed
- Recordings are no longer capped: every start request is admitted and records
  at once, instead of answering 503 "max record workers exceeded" while another
  recording runs.

### Removed
- The `CASSINI_MAX_RECORD_WORKERS` / `MAX_RECORD_WORKERS` environment variables
  and the `--max-record-workers` flag. If set, they are now ignored and can be
  dropped from deployments.
