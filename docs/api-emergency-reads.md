# Emergency-stop reads

While a project's emergency stop is engaged, these outbound operations return
`409 project_stopped` before any connection or repository inventory work:

- `POST /servers/{id}/test`
- `POST /servers/{id}/facts`
- `POST /inventory-sources/{id}/read`

Authentication, authorization, cached GET reads, and other projects remain
unchanged. The check reads only the project's persisted stop state. Unreadable
state fails closed. `TestLater` also checks the state through `Retest`, so
queued background connection tests stay blocked until release.
